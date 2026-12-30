package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/cargo"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	ui "github.com/nulifyer/guget/internal/ui"
	style "github.com/nulifyer/guget/internal/ui/style"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// shownApp is a workspace of npm, Cargo, and Python projects: on All
// Projects, Ctrl+U finds left-pad and react (npm) and regex (Cargo) behind
// their update target, a Cargo pin behind it too, and lodash, whose only
// newer version needs a newer Node.js, which only the stable policy moves
// to; so does react's next major. Reloads are off (no sender), so each update's write
// is the whole of it.
func shownApp(t *testing.T) (*App, string) {
	t.Helper()
	m, root := newEcoFilesApp(t, map[string]string{
		"web/package.json":    `{"name":"web","dependencies":{"left-pad":"^1.0.0","react":"^18.0.0","lodash":"^4.17.20"}}`,
		"rust/Cargo.toml":     "[package]\nname = \"rust\"\nversion = \"0.1.0\"\n\n[dependencies]\nserde = \"=1.0.0\"\nregex = \"1.0.0\"\n",
		"py/requirements.txt": "requests==2.31.0\n",
	}, map[string][]string{
		"left-pad": {"1.3.0", "1.0.0"},
		"react":    {"19.0.0~x", "18.3.1", "18.0.0"},
		"lodash":   {"5.0.0~x", "4.17.20"},
		"serde":    {"2.0.0", "1.5.0", "1.0.0"},
		"regex":    {"1.5.0", "1.0.0"},
		"requests": {"2.31.0"},
	})
	m.send = nil
	m.ctx.Width, m.ctx.Height = 140, 40
	m.relayout()
	m.selectProjectByKey("")
	m.rebuildPackageRows()
	m.focus = focusPackages
	return m, root
}

func ctrl(r rune) ui.KeyEvent { return ui.KeyPress(ui.Key{Code: r, Mod: ui.ModCtrl}) }

// Ctrl+U asks once, Cancel focused, with the count per ecosystem and what
// it skips; then updates every outdated row shown as u would, as one entry
// of the history, and ends with one summary.
func TestCtrlUUpdatesEveryOutdatedPackageShown(t *testing.T) {
	initTheme("auto-dark", true)
	m, root := shownApp(t)
	// The clock stands still, so the run takes no time even under -race.
	now := time.Now()
	m.clock = func() time.Time { return now }
	if effect := afterSettle(m, m.HandleEvent(ctrl('u'))); effect != nil || !m.confirmShown.active {
		t.Fatalf("ctrl+u did not ask: %q", m.ctx.StatusLine)
	}
	frame := text.Strip(m.confirmShown.Render())
	for _, want := range []string{"Update 3 packages?", "npm 2 · Cargo 1", "Skipped: 1 pinned", "▸ Cancel ◂", "[ Update 3 ]"} {
		if !strings.Contains(frame, want) {
			t.Fatalf("question lacks %q:\n%s", want, frame)
		}
	}
	if strings.Contains(frame, "major") || strings.Contains(frame, "support") {
		t.Fatalf("no move crosses a major or misses a platform, yet:\n%s", frame)
	}
	// Enter on the focused Cancel changes nothing.
	if effect := m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEnter})); effect != nil || m.confirmShown.active || m.shown != nil {
		t.Fatal("enter on Cancel did not cancel")
	}
	before := readFile(t, filepath.Join(root, "web/package.json"))
	if !strings.Contains(before, `"left-pad":"^1.0.0"`) {
		t.Fatalf("cancel wrote:\n%s", before)
	}

	afterSettle(m, m.HandleEvent(ctrl('u')))
	m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyRight}))
	executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEnter})))
	if m.shown != nil || len(m.actionQueue) != 0 || m.ctx.Saving {
		t.Fatalf("the run did not end: queue %d saving %v", len(m.actionQueue), m.ctx.Saving)
	}
	web := readFile(t, filepath.Join(root, "web/package.json"))
	for _, want := range []string{`"left-pad":"^1.3.0"`, `"react":"^18.3.1"`, `"lodash":"^4.17.20"`} {
		if !strings.Contains(web, want) {
			t.Errorf("package.json lacks %s:\n%s", want, web)
		}
	}
	cargo := readFile(t, filepath.Join(root, "rust/Cargo.toml"))
	if !strings.Contains(cargo, `regex = "1.5.0"`) || !strings.Contains(cargo, `serde = "=1.0.0"`) {
		t.Errorf("Cargo.toml:\n%s", cargo)
	}
	status := untimed(m.ctx.StatusLine)
	if !strings.HasPrefix(status, "✓ Updated 3 packages (npm 2 · Cargo 1) · skipped 1 pinned") || strings.Contains(status, " in ") || m.ctx.StatusIsErr {
		t.Fatalf("status %q", status)
	}
	// The reload its own writes cause keeps the summary on the status row.
	if !m.keepWriteNotice(reloadRequestedMsg{reason: "disk changes detected", automatic: true}) {
		t.Fatalf("a reload after the run would replace %q", status)
	}
	// One history entry holds the run.
	var entries []string
	for _, entry := range m.ctx.Log {
		if entry.action != nil {
			entries = append(entries, entry.action.View().Text(m.historyFormat(), 0))
		}
	}
	if len(entries) != 1 || !strings.Contains(entries[0], "ctrl+u") || !strings.Contains(entries[0], "update 3 packages") || len(m.liveActions) != 0 {
		t.Fatalf("history entries %q, live %d", entries, len(m.liveActions))
	}
}

// Under the stable policy Ctrl+U moves to the versions the projects'
// Node.js cannot run too, lodash's and react's next majors; y confirms from either
// button.
func TestCtrlUUnderTheStablePolicy(t *testing.T) {
	m, root := shownApp(t)
	setRowPolicy(m, UpdateTargetStable)
	afterSettle(m, m.HandleEvent(ctrl('u')))
	if !m.confirmShown.active || len(m.confirmShown.plan.rows) != 4 {
		t.Fatalf("ctrl+u plan %+v", m.confirmShown.plan)
	}
	// The question says what it knows: react and lodash move to their next
	// majors.
	if frame := text.Strip(m.confirmShown.Render()); !strings.Contains(frame, "2 of 4 are major updates") {
		t.Fatalf("question lacks the major move:\n%s", frame)
	}
	executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'})))
	web := readFile(t, filepath.Join(root, "web/package.json"))
	for _, want := range []string{`"left-pad":"^1.3.0"`, `"react":"^19.0.0"`, `"lodash":"^5.0.0"`} {
		if !strings.Contains(web, want) {
			t.Errorf("package.json lacks %s:\n%s", want, web)
		}
	}
	if !strings.HasPrefix(m.ctx.StatusLine, "✓ Updated 4 packages (npm 3 · Cargo 1)") {
		t.Fatalf("status %q", m.ctx.StatusLine)
	}
}

// a, A, and Ctrl+A, once bound to the latest stable version, do nothing.
func TestTheFormerLatestStableKeysDoNothing(t *testing.T) {
	m, _ := shownApp(t)
	for _, focus := range []focusPanel{focusProjects, focusPackages, focusDetail} {
		m.focus, m.ctx.StatusLine = focus, ""
		for _, key := range []ui.KeyEvent{ui.KeyPress(ui.Key{Code: 'a', Text: "a"}), ui.KeyPress(ui.Key{Code: 'A', Text: "A"}), ctrl('a')} {
			if effect := m.HandleEvent(key); effect != nil || m.confirmShown.active || m.confirmUpdate.active || m.ctx.StatusLine != "" {
				t.Errorf("focus %v: %s did something: %q", focus, key.String(), m.ctx.StatusLine)
			}
		}
	}
}

// The e filter chooses the packages: with npm shown, Cargo is left alone.
func TestCtrlUFollowsTheEcosystemFilter(t *testing.T) {
	m, _ := shownApp(t)
	for m.eco.filter != "npm" {
		m.HandleEvent(ui.KeyPress(ui.Key{Code: 'e'}))
		if m.eco.filter == "" {
			t.Fatal("no npm filter")
		}
	}
	afterSettle(m, m.HandleEvent(ctrl('u')))
	if plan := m.confirmShown.plan; len(plan.rows) != 2 || plan.pinned != 0 || m.countsText(plan.counts) != "npm 2" {
		t.Fatalf("plan with npm shown: %d rows, %d pinned, %q", len(plan.rows), plan.pinned, m.countsText(plan.counts))
	}
	if frame := text.Strip(m.confirmShown.Render()); !strings.Contains(frame, "in All Projects, npm shown") {
		t.Fatalf("question:\n%s", frame)
	}
}

// Esc while the run writes lets the edits finish: they are one
// transaction per project, written in a moment. Nothing runs a tool after
// them: a lockfile move waits for r.
func TestEscStopsCtrlU(t *testing.T) {
	m, root := shownApp(t)
	afterSettle(m, m.HandleEvent(ctrl('u')))
	effect := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'}))
	if !m.ctx.Saving || m.shown == nil || !m.shown.writing {
		t.Fatalf("saving %v shown %v", m.ctx.Saving, m.shown)
	}
	if !strings.Contains(text.Strip(m.renderFooter()), "ctrl+u · 3 packages") {
		t.Fatalf("footer:\n%s", text.Strip(m.renderFooter()))
	}
	m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEscape}))
	executeActionCmd(t, m, effect)
	if !strings.HasPrefix(m.ctx.StatusLine, "✓ Updated 3 packages") {
		t.Fatalf("status %q", m.ctx.StatusLine)
	}
	if web := readFile(t, filepath.Join(root, "web/package.json")); !strings.Contains(web, `"left-pad":"^1.3.0"`) {
		t.Fatalf("package.json:\n%s", web)
	}

	// A lockfile move runs nothing, esc or not: it waits for r.
	cargoRoot, calls := cargoMoveWorkspace(t, "record")
	m, _, _ = newActionTestApp(t, "")
	m.send = nil
	a := cargo.New(cargo.Options{Home: t.TempDir(), Env: func(string) string { return "" }})
	projects, _ := a.Load(cargoRoot, []string{filepath.Join(cargoRoot, "Cargo.toml")})
	p := &ecoProject{adapter: a, project: projects[0],
		assessments: []ecosystem.Assessment{{Versions: serdeMoveVersions(a.Versioning())}}}
	m.eco.projects = []*ecoProject{p}
	m.refreshProjectItems()
	m.selectProjectByKey("")
	m.rebuildPackageRows()
	m.focus = focusPackages
	afterSettle(m, m.HandleEvent(ctrl('u')))
	effect = m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'}))
	m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEscape}))
	executeActionCmd(t, m, effect)
	if got := recordedCalls(t, calls); got != nil {
		t.Errorf("cargo ran %q after esc", got)
	}
	if status := m.ctx.StatusLine; !strings.HasPrefix(status, "✓ Updated 1 package") || !strings.Contains(status, "1 waits for r") {
		t.Fatalf("status %q", status)
	}
	if len(m.eco.moves) != 1 {
		t.Errorf("moves = %+v", m.eco.moves)
	}
}

// A narrow status row keeps what to run next and drops, in turn, the names,
// the counts per ecosystem, the time, the log pointer, and the skips'
// detail, which the log keeps.
func TestCtrlUSummaryFitsAt80Columns(t *testing.T) {
	m, _ := shownApp(t)
	run := &shownUpdate{
		since:   m.timeNow().Add(-15 * time.Second),
		total:   24,
		updated: map[ecosystem.ID]int{ecosystem.NuGet: 6, ecosystem.NPM: 11, ecosystem.Go: 3, ecosystem.Cargo: 3, ecosystem.PyPI: 1},
		skipped: skippedCounts{pinned: 3},
		touched: m.eco.projects,
	}
	for _, width := range []int{140, 80} {
		m.HandleEvent(ui.ResizeEvent{Width: width, Height: 30})
		got, full, _ := m.shownSummary(run)
		if !strings.Contains(full, "(NuGet 6 · npm 11 · Go 3 · Cargo 3 · Python 1) in 15s · skipped 3 pinned") {
			t.Errorf("%d columns: the log gets %q", width, full)
		}
		room := m.layoutWidth() - 6
		if m.multiEcosystem() {
			room -= 16
		}
		if style.Width(got) > room {
			t.Errorf("%d columns: %q is %d cells, room %d", width, got, style.Width(got), room)
		}
		if !strings.HasPrefix(got, "✓ Updated 24 packages") {
			t.Errorf("%d columns: %q", width, got)
		}
		// A success keeps what it skipped over the pointer to the log.
		if !strings.Contains(got, "skipped ") {
			t.Errorf("%d columns: %q drops the skips", width, got)
		}
	}
	// Packages still loading when the run began are skipped too.
	run.skipped = skippedCounts{loading: 5}
	m.HandleEvent(ui.ResizeEvent{Width: 80, Height: 30})
	if got, full, _ := m.shownSummary(run); !strings.Contains(got, "skipped") || !strings.Contains(full, "skipped 5 still loading") {
		t.Errorf("80 columns: %q, the log %q", got, full)
	}
}

// The question's risk line counts the moves across a major version and the
// targets a project's platforms cannot use, naming the platforms when few.
func TestShownUpdateRiskText(t *testing.T) {
	cases := []struct {
		plan shownUpdatePlan
		want string
	}{
		{shownUpdatePlan{}, ""},
		{shownUpdatePlan{rows: make([]packageRow, 25), majors: 12, unusable: 2, platforms: []string{"net8.0"}}, "12 of 25 are major updates · 2 do not support net8.0"},
		{shownUpdatePlan{rows: make([]packageRow, 3), majors: 1}, "1 of 3 is a major update"},
		{shownUpdatePlan{unusable: 1, platforms: []string{"net8.0", "net9.0"}}, "1 does not support net8.0, net9.0"},
		{shownUpdatePlan{unusable: 3, platforms: []string{"a", "b", "c"}}, "3 do not support what their projects declare"},
	}
	for _, tc := range cases {
		if got := tc.plan.riskText(); got != tc.want {
			t.Errorf("%+v: %q, want %q", tc.plan, got, tc.want)
		}
	}
}

// With .NET and npm projects both to restore, the 80-column summary keeps
// what it skipped beside the one key that restores them.
func TestCtrlUSummaryKeepsSkipsBesideALongHint(t *testing.T) {
	m, _ := newMixedEcosystemApp(t)
	m.selectProjectByKey("")
	run := &shownUpdate{
		since:   m.timeNow().Add(-11 * time.Second),
		total:   24,
		updated: map[ecosystem.ID]int{ecosystem.NuGet: 6, ecosystem.NPM: 18},
		skipped: skippedCounts{pinned: 3},
		touched: m.eco.projects,
	}
	if hint := m.shownHint(run); hint != "; r restores" {
		t.Fatalf("hint %q", hint)
	}
	m.HandleEvent(ui.ResizeEvent{Width: 80, Height: 24})
	got, full, _ := m.shownSummary(run)
	if got != "✓ Updated 24 packages · skipped 3 pinned; r restores" {
		t.Errorf("80 columns: %q", got)
	}
	if !strings.Contains(full, "skipped 3 pinned; r restores") {
		t.Errorf("the log gets %q", full)
	}
	// Narrower, what was skipped is only counted.
	m.HandleEvent(ui.ResizeEvent{Width: 50, Height: 24})
	if got, _, _ := m.shownSummary(run); got != "✓ Updated 24 packages · skipped 3; r restores" {
		t.Errorf("50 columns: %q", got)
	}
}

// A Blocker's Minimum is a NuGet ">=" bound or an npm peer range; a run
// that moves the package to a version meeting it clears the Blocker.
func TestBlockerMet(t *testing.T) {
	for _, tc := range []struct {
		v                ecosystem.Versioning
		minimum, version string
		want             bool
	}{
		{nugetversion.Versioning{}, ">=8.0.0", "8.0.0", true},
		{nugetversion.Versioning{}, ">=8.0.0", "7.0.1", false},
		{nugetversion.Versioning{}, ">8.0.0", "8.0.0", false},
		{npm.Versioning{}, "4.0.18", "4.0.18", true},
		{npm.Versioning{}, "4.0.18", "4.0.19", false},
		{npm.Versioning{}, "^4.0.0", "4.1.0", true},
		{npm.Versioning{}, "^3.2.0 || ^4.0.0", "3.2.4", true},
		{npm.Versioning{}, ">=3 <5", "5.0.0", false},
		{npm.Versioning{}, ">=3 <5", "4.2.0", true},
		{npm.Versioning{}, ">=4.0.0", "4.0.0", true},
	} {
		if got := blockerMet(tc.v, tc.minimum, tc.version); got != tc.want {
			t.Errorf("blockerMet(%q, %q) = %v, want %v", tc.minimum, tc.version, got, tc.want)
		}
	}
}
