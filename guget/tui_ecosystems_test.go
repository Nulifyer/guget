package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/ui"
	style "github.com/nulifyer/guget/internal/ui/style"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// newMixedEcosystemApp is the action test app (one NuGet project) plus an
// npm front end and a LibMan web project with a vendored library, loaded by
// the real adapters and given fixed assessments instead of registry data.
func newMixedEcosystemApp(t *testing.T) (*App, string) {
	t.Helper()
	m, _, project := newActionTestApp(t, "")
	root := filepath.Dir(project)
	mustWriteFile(t, filepath.Join(root, "ClientApp", "package.json"), `{
  "name": "clientapp",
  "dependencies": { "react": "^18.2.0" },
  "devDependencies": { "vite": "^5.0.0" }
}
`)
	mustWriteFile(t, filepath.Join(root, "Web", "Web.csproj"), `<Project Sdk="Microsoft.NET.Sdk.Web"/>`)
	mustWriteFile(t, filepath.Join(root, "Web", "libman.json"), `{"defaultProvider":"cdnjs","libraries":[{"library":"jquery@3.5.1","destination":"wwwroot/lib/jquery"}]}`)
	mustWriteFile(t, filepath.Join(root, "Web", "wwwroot", "lib", "bootstrap", "dist", "js", "bootstrap.js"), "/*!\n  * Bootstrap v5.3.3 (https://getbootstrap.com/)\n  */\n")

	assessments := map[string]ecosystem.Assessment{
		"react":     {Versions: npmVersions("19.0.0", "18.3.1", "18.2.0")},
		"vite":      {Versions: npmVersions("5.4.21", "5.0.0"), Advisories: []ecosystem.Advisory{{Title: "fs.deny bypass", Severity: "moderate", URL: "https://github.com/advisories/GHSA-test"}}},
		"jquery":    {Versions: npmVersions("3.7.1", "3.5.1")},
		"bootstrap": {Versions: npmVersions("5.3.8", "5.3.3")},
	}
	load := loadEcosystemProjects(root, newEcosystemAdapters(),
		[]string{filepath.Join(root, "ClientApp", "package.json"), filepath.Join(root, "Web", "libman.json")},
		[]string{filepath.Join(root, "Web", "Web.csproj")}, false)
	if len(load.warnings) > 0 {
		t.Fatalf("load warnings: %v", load.warnings)
	}
	var loaded []*ecoProject
	for i, adapter := range load.adapters {
		for _, project := range load.projects[i] {
			p := &ecoProject{adapter: adapter, project: project}
			for _, dep := range project.Dependencies {
				p.assessments = append(p.assessments, assessments[dep.Name])
			}
			loaded = append(loaded, p)
		}
	}
	offline(loaded)
	// The NuGet project the app loaded stays, as a reload would keep it.
	m.eco.projects = arrangeEcoProjects(append(m.nugetProjects(), loaded...))
	m.projects.cursor = 0
	m.refreshProjectItems()
	m.rebuildPackageRows()
	m.refreshDetail()
	return m, root
}

func rowNamed(t *testing.T, m *App, name string) int {
	t.Helper()
	for i, row := range m.packages.rows {
		if row.rule == nil && row.name == name {
			return i
		}
	}
	t.Fatalf("no row %q in %v", name, rowNames(m))
	return -1
}

func rowNames(m *App) []string {
	var names []string
	for _, row := range m.packages.rows {
		if row.rule != nil {
			names = append(names, "── "+string(row.rule.ecosystem))
		} else {
			names = append(names, row.name)
		}
	}
	return names
}

func TestAllProjectsShowsOneSectionPerEcosystem(t *testing.T) {
	m, _ := newMixedEcosystemApp(t)

	got := strings.Join(rowNames(m), ",")
	for _, want := range []string{"── nuget", "── npm", "── libman", "react", "vite", "jquery", "bootstrap"} {
		if !strings.Contains(got, want) {
			t.Errorf("rows %s lack %s", got, want)
		}
	}
	if m.packages.rows[m.packages.cursor].rule != nil {
		t.Errorf("cursor starts on a rule")
	}
	frame := text.Strip(m.Render().Content)
	for _, want := range []string{"npm ──", "e/E show  [all]  NuGet  npm"} {
		if !strings.Contains(frame, want) {
			t.Errorf("frame lacks %q:\n%s", want, frame)
		}
	}

	// The cursor walks over rules.
	for range len(m.packages.rows) {
		m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyDown}))
		if m.packages.rows[m.packages.cursor].rule != nil {
			t.Fatalf("cursor stopped on a rule at %d", m.packages.cursor)
		}
	}

	// e shows one ecosystem at a time: no rules, only its projects.
	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'e'}))
	if m.eco.filter != ecosystem.NuGet {
		t.Fatalf("filter = %q after e, want nuget", m.eco.filter)
	}
	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'e'}))
	if got := strings.Join(rowNames(m), ","); got != "react,vite" && got != "vite,react" {
		t.Errorf("npm filter rows = %s", got)
	}
	for _, item := range m.projects.items[1:] {
		if item.ecosystem != ecosystem.NPM {
			t.Errorf("npm filter lists %s project %s", item.ecosystem, item.name)
		}
	}
	frame = text.Strip(m.Render().Content)
	for _, want := range []string{"Projects [npm]", "all  NuGet  [npm]  LibMan"} {
		if !strings.Contains(frame, want) {
			t.Errorf("filtered frame lacks %q:\n%s", want, frame)
		}
	}
	// A long status keeps its room; the strip collapses.
	m.setStatus(strings.Repeat("x", m.layoutWidth()-30), false)
	if frame = text.Strip(m.Render().Content); !strings.Contains(frame, "e/E ‹npm› 3/4") {
		t.Errorf("collapsed strip missing:\n%s", frame)
	}
	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'E'}))
	if m.eco.filter != ecosystem.NuGet {
		t.Errorf("filter = %q after E, want nuget", m.eco.filter)
	}
}

func TestNuGetOnlyWorkspaceHasNoEcosystemChrome(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	m.projects.cursor = 0
	m.rebuildPackageRows()
	frame := text.Strip(m.Render().Content)
	for _, unwanted := range []string{"[all]", "nuget ──", "e/E"} {
		if strings.Contains(frame, unwanted) {
			t.Errorf("NuGet-only frame shows %q:\n%s", unwanted, frame)
		}
	}
	if effect := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'e'})); effect != nil || m.eco.filter != "" {
		t.Errorf("e changed the filter to %q", m.eco.filter)
	}
}

func TestEcosystemUpdateKeepsTheRangeStyle(t *testing.T) {
	for _, tc := range []struct {
		key  rune
		want string
	}{
		{'u', `"react": "^18.3.1"`}, // newest within ^18.2.0
		{'a', `"react": "^19.0.0"`}, // latest, outside the range
	} {
		m, root := newMixedEcosystemApp(t)
		m.packages.cursor = rowNamed(t, m, "react")
		effect := m.HandleEvent(ui.KeyPress(ui.Key{Code: tc.key}))
		if effect == nil {
			t.Fatalf("%c: no write (status %q)", tc.key, m.ctx.StatusLine)
		}
		result, ok := effect().(writeResultMsg)
		if !ok || result.err != nil || result.written != 1 {
			t.Fatalf("%c: result %+v", tc.key, result)
		}
		data, err := os.ReadFile(filepath.Join(root, "ClientApp", "package.json"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), tc.want) || !strings.Contains(string(data), `"vite": "^5.0.0"`) {
			t.Errorf("%c: package.json =\n%s", tc.key, data)
		}
	}
}

func TestReadOnlyEcosystemRowsRefuseChanges(t *testing.T) {
	m, root := newMixedEcosystemApp(t)
	m.packages.cursor = rowNamed(t, m, "bootstrap")
	if row := m.packages.rows[m.packages.cursor]; !row.eco.readOnly() || row.statusIcon() != "↑" {
		t.Fatalf("vendored bootstrap: read-only %v icon %q", row.eco.readOnly(), row.statusIcon())
	}
	// Changing keys are refused; n and t only read, so they are not.
	for _, key := range []rune{'u', 'a', 'v', 'd'} {
		if effect := m.HandleEvent(ui.KeyPress(ui.Key{Code: key})); effect != nil {
			if _, write := effect().(writeResultMsg); write {
				t.Fatalf("%c wrote a vendored library", key)
			}
		}
		if !strings.Contains(m.ctx.StatusLine, "read-only") {
			t.Errorf("%c: status %q does not say why", key, m.ctx.StatusLine)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "Web", "wwwroot", "lib", "bootstrap", "dist", "js", "bootstrap.js")); err != nil {
		t.Fatal(err)
	}

	// r on an npm project restores that project alone, never every NuGet
	// project, which a nil selected project would mean; with no lockfile
	// yet, npm install creates one. The effect is not run: no npm starts.
	for i, item := range m.projects.items {
		if item.ecosystem == ecosystem.NPM {
			m.selectProjectIndex(i)
		}
	}
	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'r'}))
	if m.ctx.Restoring || m.eco.refreshing != 1 || m.refreshJob == nil || !strings.Contains(m.refreshJob.command, "npm install") {
		t.Errorf("r on an npm project: restoring %v, refreshing %d, job %+v", m.ctx.Restoring, m.eco.refreshing, m.refreshJob)
	}
}

type refreshingAdapter struct {
	ecosystem.Adapter
	dir string
}

func (a refreshingAdapter) Restore(req ecosystem.RestoreRequest) []ecosystem.RestoreStep {
	return ecosystem.RestoreLockfiles(req, a.lock)
}

func (a refreshingAdapter) lock(p ecosystem.Project, changed []int) ([]ecosystem.Command, bool) {
	if p.Lockfile == "" {
		return nil, false
	}
	argv := []string{"tool", "lock"}
	for _, i := range changed {
		argv = append(argv, p.Dependencies[i].Name)
	}
	return []ecosystem.Command{{Dir: a.dir, Argv: argv}}, true
}

func TestLockfileRefreshesRunOncePerWorkspace(t *testing.T) {
	adapter := refreshingAdapter{dir: "/ws"}
	lock := "/ws/tool.lock"
	projects := []*ecoProject{
		{adapter: adapter, project: ecosystem.Project{Name: "root", Lockfile: lock}},
		{adapter: adapter, project: ecosystem.Project{Name: "member", Lockfile: lock}},
		{adapter: adapter, project: ecosystem.Project{Name: "loose"}},
	}
	steps := lockfileRefreshes(projects, nil)
	if len(steps) != 1 || steps[0].lockfile != "tool.lock" || steps[0].String() != "tool lock" || len(steps[0].manifests) != 2 {
		t.Fatalf("steps = %+v", steps)
	}
	if got := ecoRefreshRefusal(projects[2]); !strings.Contains(got, "no lockfile") {
		t.Errorf("refusal = %q", got)
	}
	if got := ecoRefreshRefusal(projects[1]); got != "" {
		t.Errorf("member refusal = %q", got)
	}
	if got, _ := lockfileRefreshSummary(lockfilesRefreshedMsg{runs: 1, only: "tool.lock"}); got != "✓ Updated tool.lock" {
		t.Errorf("summary = %q", got)
	}
}

func TestLockfileRefreshNamesTheChangedDependencies(t *testing.T) {
	adapter := refreshingAdapter{dir: "/ws"}
	p := &ecoProject{adapter: adapter, project: ecosystem.Project{
		Manifest: "/ws/build.gradle", Lockfile: "/ws/gradle.lockfile",
		Dependencies: []ecosystem.Dependency{{Name: "a"}, {Name: "b"}, {Name: "c"}},
	}}
	pending := pendingChanges{}
	pending.add(p, 2)
	pending.add(p, 0)
	steps := lockfileRefreshes([]*ecoProject{p}, pending)
	if len(steps) != 1 || steps[0].String() != "tool lock a c" {
		t.Fatalf("steps = %+v", steps)
	}

	m, _, _ := newActionTestApp(t, "")
	m.eco.edited = pending
	m.handleLockfilesRefreshed(lockfilesRefreshedMsg{runs: 1, only: "gradle.lockfile", updated: []string{p.project.Manifest}})
	if len(m.eco.edited) != 0 {
		t.Errorf("a successful refresh must clear its pending changes: %v", m.eco.edited)
	}
}

// versioningAdapter is an adapter that only knows its version rules.
type versioningAdapter struct {
	ecosystem.Adapter
	v    ecosystem.Versioning
	info ecosystem.Info
}

func (a versioningAdapter) Versioning() ecosystem.Versioning { return a.v }
func (a versioningAdapter) Info() ecosystem.Info             { return a.info }

func TestEcoRowVersions(t *testing.T) {
	for _, tc := range []struct {
		name                          string
		dep                           ecosystem.Dependency
		a                             ecosystem.Assessment
		current, update, stable, icon string
	}{
		{"within range", ecosystem.Dependency{Spec: "^18.2.0", EffectiveSpec: "^18.2.0", Resolved: "18.2.0", Source: "r", Edit: ecosystem.EditSupport{Supported: true}},
			ecosystem.Assessment{Versions: npmVersions("18.3.1", "18.2.0")}, "18.2.0", "18.3.1", "", "↑"},
		{"only outside range", ecosystem.Dependency{Spec: "^18.2.0", EffectiveSpec: "^18.2.0", Resolved: "18.3.1", Source: "r", Edit: ecosystem.EditSupport{Supported: true}},
			ecosystem.Assessment{Versions: npmVersions("19.0.0", "18.3.1", "18.2.0")}, "18.3.1", "", "19.0.0", "⇑"},
		// After u rewrites the spec and before an install, the spec is ahead
		// of the lockfile: the row is not offered the same update again.
		{"lockfile behind spec", ecosystem.Dependency{Spec: "^18.3.1", EffectiveSpec: "^18.3.1", Resolved: "18.2.0", Source: "r", Edit: ecosystem.EditSupport{Supported: true}},
			ecosystem.Assessment{Versions: npmVersions("18.3.1", "18.2.0")}, "18.3.1", "", "", "✓"},
		{"exact LibMan version", ecosystem.Dependency{Kind: "library", Spec: "3.5.1", EffectiveSpec: "3.5.1", Resolved: "3.5.1", Source: "cdnjs", Edit: ecosystem.EditSupport{Supported: true}},
			ecosystem.Assessment{Versions: npmVersions("3.7.1", "3.5.1")}, "3.5.1", "3.7.1", "", "↑"},
		{"vendored", ecosystem.Dependency{Kind: "vendored", Resolved: "5.3.3", Source: "vendored"},
			ecosystem.Assessment{Versions: npmVersions("5.3.8", "5.3.3")}, "5.3.3", "5.3.8", "", "↑"},
		{"vendored without a version", ecosystem.Dependency{Kind: "vendored", Source: "vendored"},
			ecosystem.Assessment{Versions: npmVersions("0.9.1")}, "", "", "", "?"},
		{"vendored with no npm package", ecosystem.Dependency{Name: "adminLTE", Kind: "vendored", Resolved: "3.0.4", Source: "vendored"},
			ecosystem.Assessment{Err: "adminLTE: 404 Not Found"}, "3.0.4", "", "", "?"},
		{"workspace link", ecosystem.Dependency{Spec: "workspace:*", EffectiveSpec: "workspace:*"},
			ecosystem.Assessment{}, "", "", "", "-"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.dep.Kind == "vendored" {
				tc.dep.Role = ecosystem.RoleVendored
			}
			// LibMan's specs name one exact version, which an update leaves.
			info := ecosystem.Info{UpdatePastSpec: tc.dep.Kind == "library"}
			p := &ecoProject{adapter: versioningAdapter{v: npm.Versioning{}, info: info}, project: ecosystem.Project{Ecosystem: ecosystem.NPM, Dependencies: []ecosystem.Dependency{tc.dep}}, assessments: []ecosystem.Assessment{tc.a}}
			row := newEcoPackageRow(p, 0)
			e := row.eco
			if e.Current != tc.current || e.Update != tc.update || e.Stable != tc.stable || row.statusIcon() != tc.icon {
				t.Errorf("current %q update %q stable %q icon %q; want %q %q %q %q", e.Current, e.Update, e.Stable, row.statusIcon(), tc.current, tc.update, tc.stable, tc.icon)
			}
		})
	}
}

func TestEcosystemLoadWatchesEveryInput(t *testing.T) {
	m, _ := newMixedEcosystemApp(t)
	m.watchInputs = &workspaceWatchInputs{}
	m.eco.generation = 7
	lock := filepath.Join(t.TempDir(), "pnpm-lock.yaml")
	m.handleEcosystemsLoaded(ecosystemsLoadedMsg{generation: 7, projects: m.eco.projects, inputs: []string{lock}})
	if !slices.Contains(m.watchInputs.inputPaths(), lock) {
		t.Fatalf("watcher paths %v lack %s", m.watchInputs.inputPaths(), lock)
	}
	// A NuGet rescan keeps them until the next ecosystem load.
	m.applyWorkspaceSnapshot(&workspaceSnapshot{ProjectDir: m.projectDir})
	if !slices.Contains(m.watchInputs.inputPaths(), lock) {
		t.Errorf("a NuGet snapshot dropped the ecosystem inputs: %v", m.watchInputs.inputPaths())
	}
}

func TestReloadKeepsAssessmentsOfUnchangedDependencies(t *testing.T) {
	adapter := versioningAdapter{v: npm.Versioning{}}
	deps := func(bSpec string) []ecosystem.Dependency {
		return []ecosystem.Dependency{
			{Name: "a", Spec: "^1.0.0", EffectiveSpec: "^1.0.0", Resolved: "1.0.0", Source: "r", Edit: ecosystem.EditSupport{Supported: true}},
			{Name: "b", Spec: bSpec, EffectiveSpec: bSpec, Resolved: "1.0.0", Source: "r", Edit: ecosystem.EditSupport{Supported: true}},
		}
	}
	old := &ecoProject{adapter: adapter, project: ecosystem.Project{Dependencies: deps("^1.0.0")},
		assessments: []ecosystem.Assessment{{Versions: npmVersions("1.2.0")}, {Versions: npmVersions("1.3.0")}}}
	next := &ecoProject{adapter: adapter, project: ecosystem.Project{Dependencies: deps("^2.0.0")}}
	next.assessments, next.stale = carryAssessments(old, next)
	if row := newEcoPackageRow(next, 0); row.loading || row.eco.Assessment == nil || row.eco.Assessment.Versions[0].Version != "1.2.0" {
		t.Errorf("unchanged a lost its assessment: loading %v", row.loading)
	}
	if row := newEcoPackageRow(next, 1); !row.loading {
		t.Errorf("edited b kept its old assessment")
	}
}

// An updated dependency waits for its new assessment as a loading row. It
// must wait where it was: dropping to the end of the status-sorted list and
// returning a moment later reads as the list jumping.
func TestEditedDependencyKeepsItsPlaceWhileItLoads(t *testing.T) {
	m, _ := newMixedEcosystemApp(t)
	if vite, react := rowNamed(t, m, "vite"), rowNamed(t, m, "react"); vite > react {
		t.Fatalf("vulnerable vite (row %d) should sort before react (row %d)", vite, react)
	}
	var reloaded []*ecoProject
	for _, p := range m.eco.projects {
		next := &ecoProject{adapter: p.adapter, project: p.project, updateTarget: p.updateTarget}
		next.project.Dependencies = slices.Clone(p.project.Dependencies)
		for i := range next.project.Dependencies {
			if dep := &next.project.Dependencies[i]; dep.Name == "vite" {
				dep.Spec, dep.EffectiveSpec = "^5.4.21", "^5.4.21"
			}
		}
		reloaded = append(reloaded, next)
	}
	m.handleEcosystemsLoaded(ecosystemsLoadedMsg{generation: m.eco.generation, projects: reloaded})

	vite, react := rowNamed(t, m, "vite"), rowNamed(t, m, "react")
	if !m.packages.rows[vite].loading {
		t.Fatalf("edited vite should be loading")
	}
	if vite > react {
		t.Errorf("loading vite moved to row %d, after react at row %d", vite, react)
	}

	// The new assessment decides the row's place again.
	var assessments [][]ecosystem.Assessment
	for _, p := range reloaded {
		list := make([]ecosystem.Assessment, len(p.project.Dependencies))
		for i, dep := range p.project.Dependencies {
			if dep.Name == "react" {
				list[i] = ecosystem.Assessment{Versions: npmVersions("19.0.0", "18.3.1", "18.2.0")}
			}
		}
		assessments = append(assessments, list)
	}
	m.handleEcosystemAssessed(ecosystemAssessedMsg{generation: m.eco.generation, projects: reloaded, assessments: assessments})
	if vite, react := rowNamed(t, m, "vite"), rowNamed(t, m, "react"); vite < react {
		t.Errorf("assessed vite kept its held place at row %d, before react at row %d", vite, react)
	}
}

// Moving the focus between panels must not change the footer's height:
// the panels above would resize.
func TestFooterHeightIgnoresFocus(t *testing.T) {
	initTheme("auto-dark", false) // the footer bar's border is part of its height
	mixed, _ := newMixedEcosystemApp(t)
	nuget, _, _ := newActionTestApp(t, "")
	for name, m := range map[string]*App{"mixed": mixed, "NuGet only": nuget} {
		for _, width := range []int{80, 120, 156, 200} {
			m.ctx.Width, m.ctx.Height = width, 40
			heights := map[int]bool{}
			for _, focus := range []focusPanel{focusProjects, focusPackages, focusDetail} {
				m.focus = focus
				heights[m.footerLines()] = true
				if got := style.Height(m.renderFooter()); got != m.footerLines()+1 {
					t.Errorf("%s width %d focus %v: rendered %d lines, calculated %d", name, width, focus, got, m.footerLines()+1)
				}
			}
			if len(heights) != 1 {
				t.Errorf("%s width %d: footer height changes with focus: %v", name, width, heights)
			}
		}
	}
}

// reloadWithEdit delivers a new load in which dependency name asks for spec,
// as after an update, and returns the loaded projects.
func reloadWithEdit(m *App, name, spec string) []*ecoProject {
	var reloaded []*ecoProject
	for _, p := range m.eco.projects {
		next := &ecoProject{adapter: p.adapter, project: p.project, updateTarget: p.updateTarget}
		next.project.Dependencies = slices.Clone(p.project.Dependencies)
		for i := range next.project.Dependencies {
			if dep := &next.project.Dependencies[i]; dep.Name == name {
				dep.Spec, dep.EffectiveSpec = spec, spec
			}
		}
		reloaded = append(reloaded, next)
	}
	m.handleEcosystemsLoaded(ecosystemsLoadedMsg{generation: m.eco.generation, projects: reloaded})
	return reloaded
}

// assessAllCurrent delivers assessments that find every dependency of
// projects current except react, which keeps its update.
func assessAllCurrent(m *App, projects []*ecoProject) {
	var assessments [][]ecosystem.Assessment
	for _, p := range projects {
		list := make([]ecosystem.Assessment, len(p.project.Dependencies))
		for i, dep := range p.project.Dependencies {
			if dep.Name == "react" {
				list[i] = ecosystem.Assessment{Versions: npmVersions("19.0.0", "18.3.1", "18.2.0")}
			}
		}
		assessments = append(assessments, list)
	}
	m.handleEcosystemAssessed(ecosystemAssessedMsg{generation: m.eco.generation, projects: projects, assessments: assessments})
}

// After an update the cursor keeps its row, as it does for a NuGet package:
// the updated package moves on and the next one comes under the cursor. A
// cursor the user moved meanwhile follows its package instead.
func TestCursorKeepsItsRowAfterAnEcosystemUpdate(t *testing.T) {
	for _, moved := range []bool{false, true} {
		m, _ := newMixedEcosystemApp(t)
		m.focus = focusPackages
		m.packages.atTop = false
		m.packages.cursor = rowNamed(t, m, "vite")
		at := m.packages.cursor
		// What applying the update's reload does.
		m.eco.keepRow, m.eco.keepRowAt = true, at
		reloaded := reloadWithEdit(m, "vite", "^5.4.21")
		if m.packages.cursor != at || m.packageSelection().name != "vite" {
			t.Fatalf("moved=%v: cursor left loading vite: row %d %q", moved, m.packages.cursor, m.packageSelection().name)
		}
		if moved {
			m.packages.cursor = rowNamed(t, m, "react")
		}
		assessAllCurrent(m, reloaded)
		if moved {
			if got := m.packageSelection().name; got != "react" {
				t.Errorf("a cursor the user moved to react is on %q", got)
			}
			continue
		}
		if m.packages.cursor != at {
			t.Errorf("cursor moved from row %d to %d", at, m.packages.cursor)
		}
		if got := m.packageSelection().name; got != "react" {
			t.Errorf("cursor is on %q, want react, the row that moved up", got)
		}
		if m.eco.keepRow {
			t.Errorf("the cursor is still held after every assessment arrived")
		}
	}
}

// While rows load, the version columns only grow and the Source column
// stays as it was, so the columns do not move with each registry answer.
func TestPackageColumnsHoldWhileRowsLoad(t *testing.T) {
	m, _ := newMixedEcosystemApp(t)
	const width = 100
	settled := m.packageColumns(width)
	if !settled.showSource {
		t.Fatalf("the test needs a width that shows Source: %+v", settled)
	}
	for _, p := range m.eco.projects {
		p.assessments = nil // every row outside NuGet loads again
	}
	m.rebuildPackageRows()
	loading := m.packageColumns(width)
	if loading.availableW < settled.availableW || loading.currentW < settled.currentW {
		t.Errorf("version columns shrank while loading: %+v, were %+v", loading, settled)
	}
	if loading.showSource != settled.showSource || loading.nameW != settled.nameW {
		t.Errorf("columns moved while loading: %+v, were %+v", loading, settled)
	}
	// A view opened while its rows load has no Source column yet.
	if first := m.packageColumns(width + 2); first.showSource {
		t.Errorf("Source is shown before the first load of a view finished: %+v", first)
	}
	// Nor after a frame drawn before the view had rows, as at startup.
	rows := m.packages.rows
	m.packages.rows = nil
	m.packageColumns(width + 4)
	m.packages.rows = rows
	if first := m.packageColumns(width + 4); first.showSource {
		t.Errorf("an empty frame decided the Source column: %+v", first)
	}
}

// Until the first scan returns nothing says the workspace is empty or
// which keys apply.
func TestStartupFrameIsNeutralUntilTheFirstScan(t *testing.T) {
	initTheme("auto-dark", false)
	m := NewApp(t.TempDir(), &workspaceSnapshot{}, nil, BuiltFlags{})
	m.ctx.Width, m.ctx.Height = 140, 40
	m.firstScan, m.ctx.Reloading = true, true
	frame := text.Strip(m.Render().Content)
	for _, unwanted := range []string{"No packages found", "search NuGet", "restore", "add"} {
		if strings.Contains(frame, unwanted) {
			t.Errorf("startup frame shows %q:\n%s", unwanted, frame)
		}
	}
	height := m.footerLines()
	m.firstScan, m.ctx.Reloading = false, false
	frame = text.Strip(m.Render().Content)
	if !strings.Contains(frame, "No packages found") {
		t.Errorf("an empty workspace no longer says so:\n%s", frame)
	}
	if m.footerLines() != height {
		t.Errorf("footer height changed from %d to %d when the scan returned", height, m.footerLines())
	}
}

// / is refused for a project outside NuGet, so its empty list must not
// offer it.
func TestEmptyEcosystemProjectDoesNotOfferNuGetSearch(t *testing.T) {
	initTheme("auto-dark", false)
	m, _ := newMixedEcosystemApp(t)
	m.ctx.Width, m.ctx.Height = 140, 40
	for i, item := range m.projects.items {
		if item.eco != nil && item.eco.project.Ecosystem == ecosystem.NPM {
			m.projects.cursor = i
			item.eco.project.Dependencies = nil
		}
	}
	m.rebuildPackageRows()
	frame := text.Strip(m.Render().Content)
	if !strings.Contains(frame, "No packages found") || strings.Contains(frame, "search NuGet") || !strings.Contains(frame, "Press / to search npm") {
		t.Errorf("empty npm project:\n%s", frame)
	}
}

// The watcher's log line writes workspace paths as relativePath does.
func TestReloadPathsAreWorkspaceRelativeWithSlashes(t *testing.T) {
	root := t.TempDir()
	got := formatReloadPaths(root, []string{filepath.Join(root, "web", "package-lock.json"), filepath.Join(filepath.Dir(root), "outside.props")})
	want := "web/package-lock.json, " + filepath.Join(filepath.Dir(root), "outside.props")
	if got != want {
		t.Fatalf("%q, want %q", got, want)
	}
}
