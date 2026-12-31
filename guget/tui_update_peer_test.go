package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
	ui "github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// peerDocs are packages as the npm registry lists them, each version with
// its peerDependencies; the last version is latest.
type peerDocs map[string][][2]string

// newPeerApp is an app over one package.json whose registry serves docs,
// with every row loaded and All Projects shown. It returns the manifest.
func newPeerApp(t *testing.T, manifestText string, docs peerDocs) (*App, string) {
	t.Helper()
	return newPeerAppWith(t, manifestText, docs, nil)
}

// newPeerAppWith is newPeerApp with more files beside the package.json.
func newPeerAppWith(t *testing.T, manifestText string, docs peerDocs, more map[string]string) (*App, string) {
	t.Helper()
	registry := serveHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			io.WriteString(w, `{}`)
			return
		}
		name := strings.NewReplacer("%2f", "/", "%2F", "/").Replace(strings.TrimPrefix(r.URL.Path, "/"))
		versions, ok := docs[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		var list []string
		for _, v := range versions {
			list = append(list, fmt.Sprintf(`%q:{"peerDependencies":{%s}}`, v[0], v[1]))
		}
		fmt.Fprintf(w, `{"name":%q,"dist-tags":{"latest":%q},"versions":{%s}}`, name, versions[len(versions)-1][0], strings.Join(list, ","))
	}))
	t.Cleanup(registry.Close)

	m, _, project := newActionTestApp(t, "")
	root := filepath.Dir(project)
	manifest := filepath.Join(root, "web", "package.json")
	mustWriteFile(t, manifest, manifestText)
	for name, content := range more {
		mustWriteFile(t, filepath.Join(filepath.Dir(manifest), name), content)
	}
	env := map[string]string{"npm_config_registry": registry.URL}
	adapter := npm.New(npm.Options{Home: t.TempDir(), Env: func(k string) string { return env[k] }, OSV: osv.New(osv.Options{API: "http://127.0.0.1:1"})})
	projects, warnings := adapter.Load(root, []string{manifest})
	if len(projects) != 1 || len(warnings) != 0 {
		t.Fatalf("load: %d projects, %q", len(projects), warnings)
	}
	assessments := ecosystem.AssessAll(context.Background(), adapter, projects)
	m.send = nil
	m.eco.projects = arrangeEcoProjects([]*ecoProject{{adapter: adapter, project: projects[0], assessments: assessments[0]}})
	m.selectProjectByKey("")
	m.rebuildPackageRows()
	m.focus = focusPackages
	return m, manifest
}

// pressUOn presses u on name's row and returns the effect.
func pressUOn(t *testing.T, m *App, name string) ui.Effect {
	t.Helper()
	m.packages.cursor = rowNamed(t, m, name)
	return afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"})))
}

// askedNeeded is what the open question lists besides the package itself,
// as "name from → to", with " pinned" after a pin.
func askedNeeded(m *App) string {
	var out []string
	for _, pin := range m.confirmUpdate.pins {
		if pin.needed == "" {
			continue
		}
		line := pin.needed + " " + pin.spec + " → " + pin.to
		if !pin.loose {
			line += " pinned"
		}
		out = append(out, line)
	}
	return strings.Join(out, ", ")
}

// u on a package that others must move with asks once, naming every one of
// them, whichever of them it is pressed on and however long the chain, and
// writes them all in one save.
func TestUpdateAsksOnceForEveryPackageItNeeds(t *testing.T) {
	exact := func(pkg string) [][2]string {
		return [][2]string{{"3.2.4", `"` + pkg + `":"3.2.4"`}, {"4.0.18", `"` + pkg + `":"4.0.18"`}}
	}
	docs := func() peerDocs {
		return peerDocs{
			"vitest":                  {{"3.2.4", ""}, {"4.0.18", ""}},
			"@vitest/coverage-v8":     exact("vitest"),
			"@vitest/ui":              exact("vitest"),
			"@vitest/browser":         exact("vitest"),
			"@vitest/browser-preview": exact("@vitest/browser"), // needed only through browser
			"left-pad":                {{"1.0.0", ""}, {"1.3.0", ""}},
		}
	}
	const four = `{"name":"web","devDependencies":{"@vitest/browser":"^3.2.4","@vitest/browser-preview":"^3.2.4","@vitest/coverage-v8":"^3.2.4","@vitest/ui":"^3.2.4","left-pad":"^1.0.0","vitest":"^3.2.4"}}`
	moved := strings.ReplaceAll(four, "^3.2.4", "^4.0.18")
	for _, tc := range []struct {
		name, press, manifest string
		change                func(peerDocs)
		// asks is what the question lists; status is the refusal when u
		// asks nothing.
		asks, status, want string
	}{
		{name: "from vitest", press: "vitest", manifest: four,
			asks: "@vitest/browser 3.2.4 → 4.0.18, @vitest/coverage-v8 3.2.4 → 4.0.18, @vitest/ui 3.2.4 → 4.0.18, @vitest/browser-preview 3.2.4 → 4.0.18", want: moved},
		{name: "from the end of the chain", press: "@vitest/browser-preview", manifest: four,
			asks: "@vitest/browser 3.2.4 → 4.0.18, vitest 3.2.4 → 4.0.18, @vitest/coverage-v8 3.2.4 → 4.0.18, @vitest/ui 3.2.4 → 4.0.18", want: moved},
		{name: "one is pinned", press: "vitest", manifest: strings.Replace(four, `"@vitest/ui":"^3.2.4"`, `"@vitest/ui":"~3.2.4"`, 1),
			asks: "@vitest/browser 3.2.4 → 4.0.18, @vitest/coverage-v8 3.2.4 → 4.0.18, @vitest/ui ~3.2.4 → ~4.0.18 pinned, @vitest/browser-preview 3.2.4 → 4.0.18",
			want: strings.Replace(moved, `"@vitest/ui":"^4.0.18"`, `"@vitest/ui":"~4.0.18"`, 1)},
		// Its newest version needs a vitest that is not out: the one before.
		{name: "the newest does not fit", press: "vitest", manifest: `{"name":"web","devDependencies":{"@vitest/ui":"^3.2.4","vitest":"^3.2.4"}}`,
			change: func(d peerDocs) { d["@vitest/ui"] = append(d["@vitest/ui"], [2]string{"4.0.19", `"vitest":"4.0.19"`}) },
			asks:   "@vitest/ui 3.2.4 → 4.0.18", want: `{"name":"web","devDependencies":{"@vitest/ui":"^4.0.18","vitest":"^4.0.18"}}`},
		{name: "one has no version that fits", press: "vitest", manifest: four,
			change: func(d peerDocs) { d["@vitest/ui"] = d["@vitest/ui"][:1] },
			status: "@vitest/ui ^3.2.4 allows vitest 3.2.4 only (package.json)", want: four},
		{name: "the end of the chain has none", press: "vitest", manifest: four,
			change: func(d peerDocs) { d["@vitest/browser-preview"] = d["@vitest/browser-preview"][:1] },
			status: "@vitest/browser-preview ^3.2.4 allows @vitest/browser 3.2.4 only (package.json)", want: four},
		// Its range takes the version vitest needs: only a lockfile moves.
		{name: "one fits in its range", press: "vitest", manifest: `{"name":"web","devDependencies":{"@vitest/ui":">=3.0.0","vitest":"^3.2.4"}}`,
			want: `{"name":"web","devDependencies":{"@vitest/ui":">=3.0.0","vitest":"^4.0.18"}}`},
		{name: "nothing needed", press: "left-pad", manifest: four, want: strings.Replace(four, "^1.0.0", "^1.3.0", 1)},
	} {
		t.Run(tc.name, bubble(func(t *testing.T) {
			d := docs()
			if tc.change != nil {
				tc.change(d)
			}
			m, manifest := newPeerApp(t, tc.manifest, d)
			effect := pressUOn(t, m, tc.press)
			if got := askedNeeded(m); got != tc.asks || m.confirmUpdate.active != (tc.asks != "") {
				t.Fatalf("asks %q, want %q; status %q", got, tc.asks, m.ctx.StatusLine)
			}
			if tc.status != "" {
				if effect != nil || !m.ctx.StatusIsErr || !strings.Contains(m.ctx.StatusLine, tc.status) {
					t.Fatalf("status %q, want %q", m.ctx.StatusLine, tc.status)
				}
			}
			if tc.asks != "" {
				frame := text.Strip(m.Render().Content)
				for _, name := range strings.Split(tc.asks, ", ") {
					if name, _, _ = strings.Cut(name, " "); !strings.Contains(frame, name) {
						t.Errorf("the question lacks %s:\n%s", name, frame)
					}
				}
				// Enter alone is Cancel, and changes nothing.
				if m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEnter})) != nil || m.confirmUpdate.active || readFile(t, manifest) != tc.manifest {
					t.Fatal("Cancel changed something")
				}
				pressUOn(t, m, tc.press)
				effect = m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y', Text: "y"}))
				if m.confirmUpdate.active {
					t.Fatal("a second question followed")
				}
			}
			executeActionCmd(t, m, effect)
			if got := readFile(t, manifest); got != tc.want {
				t.Fatalf("package.json:\n%s\nwant:\n%s", got, tc.want)
			}
			if tc.asks != "" && (!strings.HasPrefix(m.ctx.StatusLine, "✓ Updated "+tc.press+" to 4.0.18") || !strings.Contains(m.ctx.StatusLine, "with @vitest/")) {
				t.Fatalf("status %q", m.ctx.StatusLine)
			}
		}))
	}
}

// An npm version whose exact peer the project's range cannot reach needs
// that package too (vue #14430: @vitest/coverage-v8 4.0.18 asks for vitest
// 4.0.18): the row is [deps], the detail names the package, and Ctrl+U
// moves vitest first and then coverage-v8.
func TestNpmPeerWaitsForItsPackage(t *testing.T) {
	m, manifest := newPeerApp(t, `{"name":"web","devDependencies":{"@vitest/coverage-v8":"^3.2.4","vitest":"^3.2.4"}}`, peerDocs{
		"vitest":              {{"3.2.4", ""}, {"4.0.18", ""}},
		"@vitest/coverage-v8": {{"3.2.4", `"vitest":"3.2.4"`}, {"4.0.18", `"vitest":"4.0.18"`}},
	})

	row := rowNamed(t, m, "@vitest/coverage-v8")
	blockers := m.packages.rows[row].eco.Blockers
	if len(blockers) != 1 || blockers[0].Name != "vitest" || blockers[0].Minimum != "4.0.18" || blockers[0].Requested != "^3.2.4" {
		t.Fatalf("blockers %+v", blockers)
	}
	if detail := text.Strip(m.renderEcoDetail(m.packages.rows[row])); !strings.Contains(detail, "! also updates") || !strings.Contains(detail, "vitest  3.2.4 → 4.0.18") {
		t.Fatalf("detail lacks what u updates too:\n%s", detail)
	}

	afterSettle(m, m.HandleEvent(ctrl('u')))
	if !m.confirmShown.active || len(m.confirmShown.plan.rows) != 2 {
		t.Fatalf("ctrl+u plan: %q", m.ctx.StatusLine)
	}
	executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'})))
	web := readFile(t, manifest)
	for _, want := range []string{`"@vitest/coverage-v8":"^4.0.18"`, `"vitest":"^4.0.18"`} {
		if !strings.Contains(web, want) {
			t.Errorf("package.json lacks %s:\n%s", want, web)
		}
	}
	if !strings.HasPrefix(m.ctx.StatusLine, "✓ Updated 2 packages") {
		t.Fatalf("status %q", m.ctx.StatusLine)
	}
	var history string
	for _, entry := range m.ctx.Log {
		if entry.action != nil {
			history += entry.action.View().Text(m.historyFormat(), 0)
		}
	}
	if !strings.Contains(history, "Saved web/package.json: @vitest/coverage-v8, vitest") {
		t.Fatalf("the two did not move in one save:\n%s", history)
	}
}

// The newest version of a package can need one its partner cannot take:
// @vitest/ui 5 asks for vitest 5, which needs a newer Node.js than the
// project declares, while @vitest/ui says nothing about Node.js. Every row
// then stops at the newest versions that work together, one press moves
// them all, and nothing is left on offer.
func TestUpdateStopsWhereAPartnerMust(t *testing.T) {
	const node22 = `},"engines":{"node":">=22"`
	exact := func(v string) [2]string { return [2]string{v, `"vitest":"` + v + `"`} }
	docs := peerDocs{
		"vitest":              {{"1.6.1", ""}, {"3.2.7", ""}, {"4.0.18", node22}, {"5.1.2", node22}},
		"@vitest/coverage-v8": {exact("1.6.1"), exact("3.2.7"), exact("4.0.18"), exact("5.1.2")},
		"@vitest/ui":          {exact("1.6.1"), exact("3.2.7"), exact("4.0.18"), exact("5.1.2")},
	}
	const before = `{"name":"web","engines":{"node":">=18"},"devDependencies":{"@vitest/coverage-v8":"^1.0.0","@vitest/ui":"^1.0.0","vitest":"^1.0.0"}}`
	after := strings.ReplaceAll(before, "^1.0.0", "^3.2.7")
	updates := func(m *App) string {
		var out []string
		for _, row := range m.packages.rows {
			if row.eco != nil {
				out = append(out, row.eco.Name+" "+row.eco.Update)
			}
		}
		slices.Sort(out)
		return strings.Join(out, ", ")
	}
	for _, press := range []string{"vitest", "@vitest/ui", "ctrl+u"} {
		t.Run(press, bubble(func(t *testing.T) {
			m, manifest := newPeerApp(t, before, docs)
			if got, want := updates(m), "@vitest/coverage-v8 3.2.7, @vitest/ui 3.2.7, vitest 3.2.7"; got != want {
				t.Fatalf("offers %q, want %q", got, want)
			}
			if press == "ctrl+u" {
				afterSettle(m, m.HandleEvent(ctrl('u')))
			} else if pressUOn(t, m, press); strings.Count(askedNeeded(m), "→ 3.2.7") != 2 {
				t.Fatalf("asks %q; status %q", askedNeeded(m), m.ctx.StatusLine)
			}
			executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y', Text: "y"})))
			if got := readFile(t, manifest); got != after {
				t.Fatalf("package.json:\n%s\nwant:\n%s\nstatus %q", got, after, m.ctx.StatusLine)
			}
			m, _ = newPeerApp(t, after, docs)
			if got, want := updates(m), "@vitest/coverage-v8 , @vitest/ui , vitest "; got != want {
				t.Fatalf("still offers %q, want %q", got, want)
			}
		}))
	}
}

// Ctrl+U holds back a package that would leave the range a version moving
// with it states for it, where the installed version states none.
func TestUpdateShownMindsTheVersionsItWrites(t *testing.T) {
	m, manifest := newPeerApp(t, `{"name":"web","devDependencies":{"typescript":"^5.3.0","typescript-eslint":"^7.0.0"}}`, peerDocs{
		"typescript":        {{"5.3.0", ""}, {"7.1.0", ""}},
		"typescript-eslint": {{"7.0.0", ""}, {"8.7.0", `"typescript":">=4.8.4 <6.1.0"`}},
	})
	afterSettle(m, m.HandleEvent(ctrl('u')))
	if !m.confirmShown.active || len(m.confirmShown.plan.rows) != 1 || m.confirmShown.plan.limited != 1 {
		t.Fatalf("plan %+v, status %q", m.confirmShown.plan, m.ctx.StatusLine)
	}
	executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y', Text: "y"})))
	if got, want := readFile(t, manifest), `{"name":"web","devDependencies":{"typescript":"^5.3.0","typescript-eslint":"^8.7.0"}}`; got != want {
		t.Fatalf("package.json:\n%s\nwant:\n%s", got, want)
	}
}

// A package another one needs moves to its own update target, the newest
// version that works, not to the lowest one that would do: it is what u on
// its own row writes, so nothing is left outdated afterwards.
func TestNeededPackageMovesToItsUpdateTarget(t *testing.T) {
	m, manifest := newPeerApp(t, `{"name":"web","dependencies":{"a":"^1.0.0","b":"^1.0.0"}}`, peerDocs{
		"a": {{"1.0.0", ""}, {"1.1.0", `"b":">=1.1.0"`}, {"2.0.0", `"b":">=2.0.0"`}},
		"b": {{"1.0.0", ""}, {"2.0.0", ""}, {"2.5.0", ""}, {"3.0.0", ""}},
	})
	pressUOn(t, m, "a")
	if got := askedNeeded(m); got != "b 1.0.0 → 3.0.0" {
		t.Fatalf("asks %q; status %q", got, m.ctx.StatusLine)
	}
	executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y', Text: "y"})))
	if got, want := readFile(t, manifest), `{"name":"web","dependencies":{"a":"^2.0.0","b":"^3.0.0"}}`; got != want {
		t.Fatalf("package.json:\n%s\nwant:\n%s", got, want)
	}
}

// Moving the cursor stays quick on a project whose packages are peers of
// one another. Every move once parsed each published version again, for
// every package and every set of versions weighed: 10 to 30 s for a React
// app. The test counts allocations, which are the same on a slow machine: a
// move here makes about 23,000, and parsing the versions again makes
// millions.
func TestCursorMovesOverCoupledPackagesQuickly(t *testing.T) {
	docs, deps := peerDocs{}, []string{}
	const packages, majors, minors = 24, 8, 60
	for p := range packages {
		var versions [][2]string
		for major := 1; major <= majors; major++ {
			// Each asks for its neighbours at its own major, and nothing
			// lets the first past major 6.
			peers := fmt.Sprintf(`"p%d":"^%d.0.0","p%d":"^%d.0.0"`, (p+1)%packages, major, (p+5)%packages, major)
			if p == 0 && major > 6 {
				peers += `,"gone":"1.0.0"},"engines":{"node":">=99"`
			}
			for minor := range minors {
				versions = append(versions, [2]string{fmt.Sprintf("%d.%d.0", major, minor), peers})
			}
		}
		docs[fmt.Sprintf("p%d", p)] = versions
		deps = append(deps, fmt.Sprintf(`"p%d":"^1.0.0"`, p))
	}
	m, _ := newPeerApp(t, `{"name":"web","engines":{"node":">=18"},"dependencies":{`+strings.Join(deps, ",")+`}}`, docs)
	const limit = 200_000
	var before, after runtime.MemStats
	for range 2 * packages {
		runtime.ReadMemStats(&before)
		m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyDown}))
		runtime.ReadMemStats(&after)
		if made := after.Mallocs - before.Mallocs; made > limit {
			t.Fatalf("moving to %s made %d allocations, want less than %d", m.packageSelection().name, made, limit)
		}
	}
}
