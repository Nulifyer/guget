package main

import (
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	ui "github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// Help lists each main key once, whatever ecosystems the workspace has,
// and describes r and R as what they run.
func TestHelpHasOneEntryPerKey(t *testing.T) {
	for _, others := range []bool{false, true} {
		seen := map[string]string{}
		for _, section := range mainKeyHelpSections(others, UpdateTargetCompatibleStable) {
			for _, row := range section.rows {
				for _, key := range strings.Split(row.key, " / ") {
					if prev, ok := seen[key]; ok {
						t.Errorf("others=%v: %q listed in %q and %q", others, key, prev, section.title)
					}
					seen[key] = section.title
				}
			}
		}
		for _, key := range []string{"r", "R", "u", "U", "a", "A", "esc", "q", "pgup"} {
			if _, ok := seen[key]; !ok {
				t.Errorf("others=%v: help lacks %q", others, key)
			}
		}
		if _, ok := seen["e"]; ok != others {
			t.Errorf("others=%v: e listed %v", others, ok)
		}
	}
	m, _ := newEcoFilesApp(t, map[string]string{"web/package.json": `{"name":"web","dependencies":{"left-pad":"^1.0.0"}}`}, nil)
	m.ctx.Width, m.ctx.Height = 140, 40
	m.HandleEvent(ui.KeyPress(ui.Key{Code: '?'}))
	content := strings.Join(strings.Fields(text.Strip(m.help.vp.GetContent())), " ")
	if strings.Contains(content, "Other ecosystems") || strings.Count(content, " R restore every project ") != 1 {
		t.Fatalf("help repeats keys:\n%s", content)
	}
	if !strings.Contains(content, "libman restore") || !strings.Contains(content, "Tags") {
		t.Fatalf("help lacks the ecosystem wording or the tags:\n%s", content)
	}
	// ⇑ is explained for npm too, not in NuGet terms only (Windows review
	// polish 2).
	if _, beyond, _ := strings.Cut(content, "beyond the update target"); !strings.Contains(beyond, "engines.node") || !strings.Contains(beyond, "requires-python") {
		t.Fatalf("help explains ⇑ in NuGet terms only:\n%s", content)
	}
}

// r and R restore in every ecosystem (dotnet restore, npm install), so
// their label is the same whatever is selected.
func TestRestoreKeysLabelSaysWhatRuns(t *testing.T) {
	m, root := newEcoFilesApp(t, map[string]string{"web/package.json": `{"name":"web","dependencies":{"left-pad":"^1.0.0"}}`}, nil)
	npm := ecoProjectAt(t, m, root, "web/package.json")
	npm.project.Lockfile = root + "/web/package-lock.json"
	dotnet := &ecoProject{project: ecosystem.Project{Ecosystem: ecosystem.NuGet, Manifest: root + "/api/Api.csproj"}}
	m.eco.projects = append(m.eco.projects, dotnet)
	m.projects.items = append(m.projects.items, projectItem{name: "Api.csproj", eco: dotnet})
	for _, item := range []*ecoProject{nil, npm, dotnet} {
		m.selectProjectByKey("")
		if item != nil {
			m.selectProjectByKey(ecoProjectKey(item))
		}
		if got := m.ecoRefreshKeys(); got.v != "restore/all" {
			t.Errorf("selected %v: r/R = %q, want restore/all", item != nil, got.v)
		}
	}
}

// PgUp, PgDn, Home, End, g, and G move in the package list.
func TestPageKeysMoveInThePackageList(t *testing.T) {
	deps := []string{}
	for _, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l", "m", "n", "o", "p", "q", "r", "s", "t", "u", "v", "w", "x", "y", "z"} {
		deps = append(deps, `"pkg-`+name+`":"^1.0.0"`)
	}
	m, root := newEcoFilesApp(t, map[string]string{"web/package.json": `{"name":"web","dependencies":{` + strings.Join(deps, ",") + `}}`}, nil)
	m.ctx.Width, m.ctx.Height = 120, 24
	m.relayout()
	m.selectProjectByKey(ecoProjectKey(ecoProjectAt(t, m, root, "web/package.json")))
	m.rebuildPackageRows()
	m.focus = focusPackages
	press := func(key ui.Key) int {
		m.HandleEvent(ui.KeyPress(key))
		return m.packages.cursor
	}
	last := len(m.packages.rows) - 1
	if got := press(ui.Key{Code: ui.KeyEnd}); got != last {
		t.Fatalf("end: cursor %d, want %d", got, last)
	}
	if got := press(ui.Key{Code: ui.KeyHome}); got != 0 {
		t.Fatalf("home: cursor %d", got)
	}
	if got := press(ui.Key{Code: 'G'}); got != last {
		t.Fatalf("G: cursor %d", got)
	}
	if got := press(ui.Key{Code: 'g'}); got != 0 {
		t.Fatalf("g: cursor %d", got)
	}
	page := m.packageListHeight()
	if got := press(ui.Key{Code: ui.KeyPgDown}); got != page {
		t.Fatalf("pgdn: cursor %d, want %d", got, page)
	}
	if got := press(ui.Key{Code: ui.KeyPgUp}); got != 0 {
		t.Fatalf("pgup: cursor %d", got)
	}
}

// Help answers in one line: at the overlay's default width on a
// 130-column terminal, no key's answer wraps, whatever the ecosystems and
// the update target.
func TestHelpAnswersFitOneLine(t *testing.T) {
	const room = 55 // 78 columns less the frame, indent, key column, and gap
	for _, others := range []bool{false, true} {
		for _, policy := range []UpdateTarget{UpdateTargetCompatibleStable, UpdateTargetCompatible, UpdateTargetStable} {
			for _, section := range mainKeyHelpSections(others, policy) {
				for _, row := range section.rows {
					if n := len([]rune(row.text)); n > room && !(row.key == "u" && policy == UpdateTargetStable) {
						t.Errorf("others=%v %s: %q answers in %d columns, over %d: %q", others, policy, row.key, n, room, row.text)
					}
				}
			}
		}
	}
}

// The layout tells headings, answers, and notes apart by position, so it
// reads the same with --no-color: headings at the edge, keys two columns
// in, answers in one column, notes two columns further, and a note's
// wrapped lines two more.
func TestHelpLayoutReadsByPosition(t *testing.T) {
	sections := []keyHelpSection{{title: "Keys", rows: []keyHelpRow{
		{key: "u", text: "update", detail: []string{"one two three four five six seven", "short"}},
		{key: "ctrl+u", text: "update all of them"},
	}}, {title: "More", rows: []keyHelpRow{{key: "x", text: "an answer too long for one line"}}}}
	var got []string
	for _, line := range helpLines(sections, 30) {
		got = append(got, text.Strip(line))
	}
	want := []string{
		"Keys",
		"  u       update",
		"            one two three four",
		"              five six seven",
		"            short",
		"  ctrl+u  update all of them",
		"",
		"More",
		"  x       an answer too long",
		"          for one line",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("layout:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
