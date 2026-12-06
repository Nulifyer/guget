package main

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"
)

func pressCtrl(m *App, key rune) ui.Effect {
	return m.HandleEvent(ui.KeyPress(ui.Key{Code: key, Mod: ui.ModCtrl}))
}

// newChoosingEcosystemApp is the managed app with its npm project able to
// name a source: npmjs, the default, or unpkg, which alone publishes
// tiny-lib.
func newChoosingEcosystemApp(t *testing.T) (*App, string, *fakeChooser) {
	t.Helper()
	m, root, fake := newManagedEcosystemApp(t)
	fake.search["unpkg:tiny"] = []ecosystem.SearchResult{{Name: "tiny-lib", Latest: "2.0.0", Source: "unpkg"}}
	chooser := &fakeChooser{
		fakeManager: fake,
		sources:     []string{"npmjs", "unpkg"},
		bySource: map[string]map[string]ecosystem.PackageInfo{
			"unpkg": {"tiny-lib": {Name: "tiny-lib", Versions: []ecosystem.PublishedVersion{{Version: "2.0.0"}, {Version: "1.0.0"}}}},
		},
	}
	for _, p := range m.eco.projects {
		if p.adapter == ecosystem.Adapter(fake) {
			p.adapter = chooser
		}
	}
	return m, root, chooser
}

func TestSearchSwitchesSourceAndAddsFromIt(t *testing.T) {
	m, root, chooser := newChoosingEcosystemApp(t)
	selectEcoProject(t, m, ecosystem.NPM)
	// The sources are read off the event loop.
	effect := press(m, '/')
	if m.search.sources != nil || effect == nil {
		t.Fatalf("sources read on the event loop: %v", m.search.sources)
	}
	follow(t, m, effect)
	if !slices.Equal(m.search.sources, []string{"npmjs", "unpkg"}) || m.search.source != "npmjs" {
		t.Fatalf("sources %v, source %q", m.search.sources, m.search.source)
	}
	frame := text.Strip(m.Render().Content)
	if !strings.Contains(frame, "from [npmjs] unpkg") || !strings.Contains(frame, "^s source") {
		t.Fatalf("search frame lacks the source strip or its key:\n%s", frame)
	}
	// The default source searches as an ecosystem without a choice does.
	searchFor(t, m, "left")
	if chooser.searched != 1 || len(chooser.searchedIn) != 0 {
		t.Fatalf("default search: Search %d, SearchSource %v", chooser.searched, chooser.searchedIn)
	}

	pressCtrl(m, 's')
	if m.search.source != "unpkg" || m.search.chosenSource() != "unpkg" {
		t.Fatalf("after ctrl+s: source %q", m.search.source)
	}
	if frame = text.Strip(m.Render().Content); !strings.Contains(frame, "from npmjs [unpkg]") {
		t.Fatalf("title does not mark unpkg:\n%s", frame)
	}
	searchFor(t, m, "tiny")
	if !slices.Equal(chooser.searchedIn, []string{"unpkg"}) || len(m.search.ecoResults) != 1 {
		t.Fatalf("searched in %v, results %+v (err %v)", chooser.searchedIn, m.search.ecoResults, m.search.err)
	}

	// The versions come from unpkg, the only source publishing tiny-lib.
	follow(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEnter})))
	if !m.ecoPicker.active || m.ecoPicker.info.Versions[0].Version != "2.0.0" {
		t.Fatalf("picker active %v, status %q", m.ecoPicker.active, m.ctx.StatusLine)
	}
	if frame = text.Strip(m.Render().Content); !strings.Contains(frame, "tiny-lib · from unpkg") {
		t.Errorf("picker does not name the source:\n%s", frame)
	}
	follow(t, m, press(m, ui.KeyEnter)) // version
	if !m.ecoChoice.active {
		t.Fatalf("kind chooser inactive; status %q", m.ctx.StatusLine)
	}
	write, ok := follow(t, m, press(m, ui.KeyEnter))
	if !ok || write.err != nil || !strings.Contains(write.summary, "Added tiny-lib 2.0.0 from unpkg") {
		t.Fatalf("write %+v (status %q)", write, m.ctx.StatusLine)
	}
	if data := readFile(t, root+"/ClientApp/package.json"); !strings.Contains(data, `"tiny-lib": "^2.0.0+unpkg",`) {
		t.Errorf("package.json does not take tiny-lib from unpkg:\n%s", data)
	}
}

func TestSearchOffersNoSourceWhereTheConfigurationPicksIt(t *testing.T) {
	m, _, _ := newManagedEcosystemApp(t)
	selectEcoProject(t, m, ecosystem.NPM)
	press(m, '/')
	if m.search.sources != nil {
		t.Fatalf("sources %v", m.search.sources)
	}
	pressCtrl(m, 's')
	if frame := text.Strip(m.Render().Content); strings.Contains(frame, "^s") || strings.Contains(frame, " from ") {
		t.Errorf("search offers a source:\n%s", frame)
	}
}

// A reload keeps the registry data it can trust, as it keeps NuGet's
// package metadata: failed lookups are made again, and every lookup is once
// the registries change.
func TestReloadRefetchesFailedAndChangedRegistryData(t *testing.T) {
	m, _, fake := newManagedEcosystemApp(t)
	// The registries are read off the event loop; their answer comes back
	// as an event.
	reload := func() {
		if effect := m.handleEcosystemsLoaded(ecosystemsLoadedMsg{generation: m.eco.generation, projects: m.eco.projects}); effect != nil {
			m.HandleEvent(effect())
		}
	}
	reload()
	var npm *ecoProject
	for _, p := range m.eco.projects {
		if p.project.Ecosystem == ecosystem.NPM {
			npm = p
		}
	}
	good, bad := ecoPackageKey(npm, "npmjs", "react"), ecoPackageKey(npm, "npmjs", "left-pad")
	m.eco.packages = map[string]*ecoPackageEntry{
		good: {info: &ecosystem.PackageInfo{Name: "react"}},
		bad:  {err: errors.New("registry timed out")},
	}
	reload()
	if m.eco.packages[good] == nil || m.eco.packages[bad] != nil {
		t.Fatalf("after reload: %v", m.eco.packages)
	}
	fake.registries = append(fake.registries[:1:1], ecosystem.Registry{URL: "https://mirror.example/", Public: true})
	reload()
	if len(m.eco.packages) != 0 {
		t.Fatalf("registries changed, cache kept: %v", m.eco.packages)
	}
}

func selectLibManProject(t *testing.T, m *App, tool string) *ecoProject {
	t.Helper()
	for i, item := range m.projects.items {
		if item.eco != nil && item.eco.project.Ecosystem == ecosystem.LibMan && item.eco.project.Tool == tool {
			m.selectProjectIndex(i)
			return item.eco
		}
	}
	t.Fatalf("no LibMan project of %s", tool)
	return nil
}

func TestLibManRestoreReadsAsARestore(t *testing.T) {
	m, _ := newMixedEcosystemApp(t)
	m.ctx.Width, m.ctx.Height = 160, 48
	for _, p := range m.eco.projects {
		if p.project.Ecosystem == ecosystem.LibMan {
			p.adapter = libmanRestorer{p.adapter}
			p.refresh = nil // planned with the adapter it replaces
		}
	}
	web := selectLibManProject(t, m, "libman")
	m.focus = focusProjects
	if frame := text.Strip(m.Render().Content); !strings.Contains(frame, "restore/all") || strings.Contains(frame, "lockfile/all") {
		t.Errorf("LibMan footer:\n%s", frame)
	}
	if got := ecoLockfileHint([]*ecoProject{web}); got != "; r restores" {
		t.Errorf("hint = %q", got)
	}
	selectEcoProject(t, m, ecosystem.NPM)
	if frame := text.Strip(m.Render().Content); !strings.Contains(frame, "restore/all") {
		t.Errorf("npm footer:\n%s", frame)
	}

	// A LibMan project of vendored copies alone has nothing to restore.
	web.project.Tool = "none"
	web.refresh = nil
	selectLibManProject(t, m, "none")
	press(m, 'r')
	if !strings.Contains(m.ctx.StatusLine, "Not restored") || !strings.Contains(m.ctx.StatusLine, "has no libman.json libraries to restore") {
		t.Errorf("r on vendored copies: %q", m.ctx.StatusLine)
	}

	m.eco.refreshing, m.eco.restoring = 1, true
	if got := m.refreshWait(); got != "the restore" {
		t.Errorf("wait = %q", got)
	}
	if got := refreshingStatus(1, true); got != " restoring..." {
		t.Errorf("status = %q", got)
	}
	if got := refreshingStatus(1, false); got != " updating lockfile..." {
		t.Errorf("lockfile status = %q", got)
	}

	for msg, want := range map[*lockfilesRefreshedMsg]string{
		{runs: 1, restores: 1, only: "Web's LibMan libraries"}:                                                                       "✓ Restored Web's LibMan libraries",
		{runs: 1, restores: 1, failed: 1, only: "Web's LibMan libraries", err: errors.New("x")}:                                      "✗ Restoring Web's LibMan libraries failed; l for logs",
		{runs: 1, restores: 1, failed: 1, only: "Web's LibMan libraries", err: errors.New("libman is not installed or not on PATH")}: "✗ Could not restore Web's LibMan libraries: libman is not installed or not on PATH",
		{runs: 2, restores: 2}: "✓ Restored 2 projects",
		{runs: 3, restores: 1}: "✓ Updated 2 lockfiles and restored 1 project",
		{runs: 3, restores: 1, failed: 1, err: errors.New("x")}: "✗ 1 of 3 lockfile updates and restores failed; l for logs",
		{runs: 1, failed: 1, subject: "axios", saved: true, failedCommand: "npm install --package-lock-only --ignore-scripts --no-audit --no-fund", err: errors.New("x")}: "✗ axios saved, lockfile not updated: npm install failed; l for logs",
		{runs: 2, failed: 1, err: errors.New("x")}: "✗ 1 of 2 lockfiles failed to update; l for logs",
		{runs: 1, only: "package-lock.json"}:       "✓ Updated package-lock.json",
	} {
		if got, _ := lockfileRefreshSummary(*msg); got != want {
			t.Errorf("summary(%+v) = %q, want %q", *msg, got, want)
		}
	}
}
