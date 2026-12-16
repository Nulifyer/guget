package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// newManagedEcosystemApp is the mixed app with its npm projects answering
// through a fakeManager instead of a registry.
func newManagedEcosystemApp(t *testing.T) (*App, string, *fakeManager) {
	t.Helper()
	m, root := newMixedEcosystemApp(t)
	m.ctx.Width, m.ctx.Height = 160, 48
	// No background fetches for the detail panel unless a test asks: they
	// would read the fake while the test changes it.
	m.send = nil
	fake := &fakeManager{
		search: map[string][]ecosystem.SearchResult{
			"left": {
				{Name: "left-pad", Description: "pads strings", Latest: "1.3.0", Source: "https://registry.npmjs.org/"},
				{Name: "leftist", Latest: "0.1.0", Source: "https://registry.npmjs.org/"},
			},
		},
		packages: map[string]ecosystem.PackageInfo{
			"left-pad": {Name: "left-pad", Versions: []ecosystem.PublishedVersion{
				{Version: "2.0.0-beta.1", Prerelease: true},
				{Version: "1.3.0", Published: time.Now().Add(-48 * time.Hour)},
				{Version: "1.2.0", Deprecated: "use 1.3.0"},
			}},
			"react": {Name: "react", Description: "A library for user interfaces.", Authors: []string{"Meta"}, License: "MIT",
				Repository: "https://gitlab.example/react/react", Versions: []ecosystem.PublishedVersion{
					{Version: "19.0.0"}, {Version: "19.0.0-rc.1", Prerelease: true}, {Version: "18.3.1"}, {Version: "18.2.0"},
				}},
		},
		deps: map[string][]ecosystem.DeclaredDependency{
			"react@18.2.0": {{Name: "loose-envify", Spec: "^1.1.0"}, {Name: "fsevents", Spec: "~2.3.0", Kind: "optionalDependencies", Condition: "darwin"}},
		},
		graph: &ecosystem.Graph{From: "package-lock.json", Nodes: []ecosystem.GraphNode{
			{Name: "react", Version: "18.2.0", Direct: true, Requires: []ecosystem.Edge{{Node: 1}}},
			{Name: "loose-envify", Version: "1.4.0", Requires: []ecosystem.Edge{{Node: 2}}},
			{Name: "js-tokens", Version: "4.0.0", Requires: []ecosystem.Edge{{Node: 1}}}, // a cycle
			{Name: "vite", Version: "5.0.0", Direct: true},
		}},
		registries: []ecosystem.Registry{
			{URL: "https://registry.npmjs.org/", Public: true},
			{Name: "@corp", URL: "https://user:hunter2@npm.corp.example/", Scope: "@corp/*", Authenticated: true, ConfiguredIn: filepath.Join(root, "ClientApp", ".npmrc")},
		},
	}
	for _, p := range m.eco.projects {
		if p.project.Ecosystem == ecosystem.NPM {
			if fake.Adapter == nil {
				fake.Adapter = p.adapter
			}
			p.adapter = fake
		}
	}
	m.rebuildPackageRows()
	return m, root, fake
}

func selectEcoProject(t *testing.T, m *App, id ecosystem.ID) {
	t.Helper()
	for i, item := range m.projects.items {
		if item.eco != nil && item.eco.project.Ecosystem == id {
			m.selectProjectIndex(i)
			return
		}
	}
	t.Fatalf("no %s project", id)
}

func press(m *App, key rune) ui.Effect { return m.HandleEvent(ui.KeyPress(ui.Key{Code: key})) }

// follow runs effect and hands its events back to the app until one is
// a write, which it returns; reloading after a write needs a real session.
func follow(t *testing.T, m *App, effect ui.Effect) (writeResultMsg, bool) {
	t.Helper()
	for range 10 {
		if effect == nil {
			return writeResultMsg{}, false
		}
		event := effect()
		if write, ok := event.(writeResultMsg); ok {
			return write, true
		}
		effect = m.HandleEvent(event)
	}
	t.Fatal("effects did not settle")
	return writeResultMsg{}, false
}

// searchFor runs the search overlay's search for query without its
// debounce, until every source answered.
func searchFor(t *testing.T, m *App, query string) {
	t.Helper()
	m.search.lastQuery = query
	followSearch(t, m, m.search.doSearchCmd(query))
}

// followSearch hands the app each report of a search, and returns once the
// last one is in.
func followSearch(t *testing.T, m *App, effect ui.Effect) {
	t.Helper()
	for range 100 {
		if effect == nil {
			return
		}
		event := effect()
		if event == nil {
			return
		}
		msg, ok := event.(searchResultsMsg)
		if !ok {
			t.Fatalf("search reported %T", event)
		}
		m.HandleEvent(msg)
		effect = msg.next
	}
	t.Fatal("search did not end")
}

func TestAddSearchesTheSelectedProjectsRegistriesAndWritesItsManifest(t *testing.T) {
	m, root, fake := newManagedEcosystemApp(t)
	selectEcoProject(t, m, ecosystem.NPM)
	press(m, '/')
	if !m.search.active || m.search.eco != ecosystem.NPM || len(m.search.ecoChoices) != 1 {
		t.Fatalf("search active %v eco %q choices %v", m.search.active, m.search.eco, m.search.ecoChoices)
	}
	frame := text.Strip(m.Render().Content)
	if !strings.Contains(frame, "Type to search npm...") || !strings.Contains(frame, "Add Package  clientapp") {
		t.Fatalf("search frame:\n%s", frame)
	}
	searchFor(t, m, "left")
	if fake.searched != 1 || len(m.search.ecoResults) != 2 {
		t.Fatalf("searched %d, results %+v (err %v)", fake.searched, m.search.ecoResults, m.search.err)
	}
	if frame = text.Strip(m.Render().Content); !strings.Contains(frame, "left-pad") || !strings.Contains(frame, "npmjs") {
		t.Fatalf("results frame:\n%s", frame)
	}

	// Enter fetches the versions, newest first; the cursor starts on the
	// newest that is neither a prerelease nor deprecated.
	follow(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEnter})))
	if m.search.active || !m.ecoPicker.active || !m.ecoPicker.addMode {
		t.Fatalf("search %v picker %v", m.search.active, m.ecoPicker.active)
	}
	if got := m.ecoPicker.info.Versions[m.ecoPicker.cursor].Version; got != "1.3.0" {
		t.Errorf("default version %s", got)
	}
	tagged := m.ecoPicker
	tagged.info = ecosystem.PackageInfo{Recommended: "6.0.2", Versions: []ecosystem.PublishedVersion{{Version: "6.65.7"}, {Version: "6.0.2"}, {Version: "6.0.1"}}}
	if got := tagged.info.Versions[tagged.defaultCursor()].Version; got != "6.0.2" {
		t.Errorf("default version %s with latest on 6.0.2", got)
	}
	frame = text.Strip(m.Render().Content)
	for _, want := range []string{"Select version", "2.0.0-beta.1 pre", "1.2.0 ~", "2 days ago", "[ Add ]"} {
		if !strings.Contains(frame, want) {
			t.Errorf("picker lacks %q:\n%s", want, frame)
		}
	}

	// npm offers two sections, so a choice follows; the selected project
	// is the target, so no project choice does. The places are read off
	// the event loop, with a status saying so.
	effect := press(m, ui.KeyEnter)
	if m.ecoChoice.active || effect == nil || !strings.Contains(m.ctx.StatusLine, "Finding where left-pad can be added") {
		t.Fatalf("places read on the event loop: chooser %v status %q", m.ecoChoice.active, m.ctx.StatusLine)
	}
	follow(t, m, effect)
	if !m.ecoChoice.active || len(m.ecoChoice.items) != 2 || m.ctx.StatusLine != "" {
		t.Fatalf("kind chooser: active %v items %+v", m.ecoChoice.active, m.ecoChoice.items)
	}
	press(m, ui.KeyDown)
	write, ok := follow(t, m, press(m, ui.KeyEnter))
	if !ok || write.err != nil || write.written != 1 || !strings.Contains(write.summary, "Added left-pad 1.3.0") {
		t.Fatalf("write %+v (status %q)", write, m.ctx.StatusLine)
	}
	if data := readFile(t, filepath.Join(root, "ClientApp", "package.json")); !strings.Contains(data, "\"devDependencies\": {\n    \"left-pad\": \"^1.3.0\",") {
		t.Errorf("package.json:\n%s", data)
	}
	if keys := m.eco.edited[filepath.Join(root, "ClientApp", "package.json")]; !keys[pendingKey(ecosystem.Dependency{Name: "left-pad", Kind: "devDependencies"})] {
		t.Errorf("pending %v", m.eco.edited)
	}

	// A package the project declares is refused.
	m.ctx.Saving = false
	press(m, '/')
	m.search.ecoResults = []ecoSearchResult{{SearchResult: ecosystem.SearchResult{Name: "react", Latest: "19.0.0"}, project: m.selectedEco()}}
	press(m, ui.KeyEnter)
	if m.search.active || !strings.Contains(m.ctx.StatusLine, "react is in project") {
		t.Errorf("declared package: status %q", m.ctx.StatusLine)
	}
}

func TestAddFromAllProjectsPicksTheEcosystem(t *testing.T) {
	m, root, _ := newManagedEcosystemApp(t)
	m.selectProjectIndex(0)
	press(m, '/')
	if m.search.eco != ecosystem.NuGet || len(m.search.ecoChoices) != 3 {
		t.Fatalf("eco %q choices %v", m.search.eco, m.search.ecoChoices)
	}
	press(m, ui.KeyTab)
	if m.search.eco != ecosystem.NPM || len(m.search.ecoProjects) != 1 {
		t.Fatalf("after tab: eco %q projects %d", m.search.eco, len(m.search.ecoProjects))
	}
	if frame := text.Strip(m.Render().Content); !strings.Contains(frame, "NuGet [npm] LibMan") {
		t.Fatalf("title lacks the ecosystem strip:\n%s", frame)
	}
	searchFor(t, m, "left")
	follow(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEnter})))
	follow(t, m, press(m, ui.KeyEnter)) // version
	// One npm project: the default section, then straight to the write.
	write, ok := follow(t, m, press(m, ui.KeyEnter))
	if !ok || write.err != nil || write.written != 1 {
		t.Fatalf("write %+v ok %v status %q", write, ok, m.ctx.StatusLine)
	}
	if data := readFile(t, filepath.Join(root, "ClientApp", "package.json")); !strings.Contains(data, "\"dependencies\": {\n    \"left-pad\": \"^1.3.0\",") {
		t.Errorf("package.json:\n%s", data)
	}
}

func TestNuGetOnlySearchHasNoEcosystemChoice(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	press(m, '/')
	if !m.search.active || len(m.search.ecoChoices) > 1 {
		t.Fatalf("NuGet-only search: active %v choices %v", m.search.active, m.search.ecoChoices)
	}
	if keys := m.search.FooterKeys(); len(keys) != 3 {
		t.Errorf("footer keys %v", keys)
	}
}

func TestVersionPickerRewritesTheRangeInItsStyle(t *testing.T) {
	m, root, _ := newManagedEcosystemApp(t)
	selectEcoProject(t, m, ecosystem.NPM)
	m.focus = focusPackages
	m.packages.cursor = rowNamed(t, m, "react")
	follow(t, m, press(m, 'v'))
	if !m.ecoPicker.active || m.ecoPicker.addMode {
		t.Fatalf("picker active %v add %v status %q", m.ecoPicker.active, m.ecoPicker.addMode, m.ctx.StatusLine)
	}
	if got := m.ecoPicker.info.Versions[m.ecoPicker.cursor].Version; got != "19.0.0" {
		t.Errorf("cursor on %s, want u's target 19.0.0", got)
	}
	if frame := text.Strip(m.Render().Content); !strings.Contains(frame, "18.2.0 current") {
		t.Errorf("picker lacks the current version:\n%s", frame)
	}
	press(m, ui.KeyDown)
	press(m, ui.KeyDown) // 18.3.1
	write, ok := follow(t, m, press(m, ui.KeyEnter))
	if !ok || write.err != nil || !strings.Contains(write.summary, "Updated react to 18.3.1") {
		t.Fatalf("write %+v status %q", write, m.ctx.StatusLine)
	}
	if data := readFile(t, filepath.Join(root, "ClientApp", "package.json")); !strings.Contains(data, `"react": "^18.3.1"`) {
		t.Errorf("package.json:\n%s", data)
	}
}

func TestRemoveConfirmsAndDeletesTheDeclaration(t *testing.T) {
	m, root, _ := newManagedEcosystemApp(t)
	selectEcoProject(t, m, ecosystem.NPM)
	m.focus = focusPackages
	m.packages.cursor = rowNamed(t, m, "vite")
	press(m, 'd')
	if !m.confirmRemove.active || len(m.confirmRemove.ecoRefs) != 1 {
		t.Fatalf("confirm %v refs %d status %q", m.confirmRemove.active, len(m.confirmRemove.ecoRefs), m.ctx.StatusLine)
	}
	// Cancel is focused, as in the pin and Ctrl+U questions: enter alone
	// removes nothing, the arrows move the focus, and y removes.
	if frame := text.Strip(m.confirmRemove.Render()); !strings.Contains(frame, "▸ Cancel ◂") || !strings.Contains(frame, "[ Remove ]") {
		t.Fatalf("question:\n%s", frame)
	}
	press(m, ui.KeyRight)
	if frame := text.Strip(m.confirmRemove.Render()); !strings.Contains(frame, "▸ Remove ◂") {
		t.Fatalf("right did not focus Remove:\n%s", frame)
	}
	press(m, ui.KeyLeft)
	if effect := press(m, ui.KeyEnter); effect != nil || m.confirmRemove.active {
		t.Fatalf("enter on the focused Cancel: effect %v, open %v", effect != nil, m.confirmRemove.active)
	}
	press(m, 'd')
	write, ok := follow(t, m, press(m, 'y'))
	if !ok || write.err != nil || !strings.Contains(write.summary, "Removed vite") {
		t.Fatalf("write %+v", write)
	}
	data := readFile(t, filepath.Join(root, "ClientApp", "package.json"))
	if strings.Contains(data, "vite") || !strings.Contains(data, "react") {
		t.Errorf("package.json:\n%s", data)
	}
}

func TestDependencyTreesAskTheAdapter(t *testing.T) {
	m, _, _ := newManagedEcosystemApp(t)
	selectEcoProject(t, m, ecosystem.NPM)
	m.focus = focusPackages
	m.packages.cursor = rowNamed(t, m, "react")
	follow(t, m, press(m, 't'))
	if !m.depTree.active || m.depTree.err != nil || m.depTree.title != "react 18.2.0" {
		t.Fatalf("t: active %v err %v title %q status %q", m.depTree.active, m.depTree.err, m.depTree.title, m.ctx.StatusLine)
	}
	for _, want := range []string{"[dependencies]", "loose-envify", "^1.1.0", "[optionalDependencies]", "darwin"} {
		if !strings.Contains(text.Strip(m.depTree.content), want) {
			t.Errorf("t content lacks %q:\n%s", want, text.Strip(m.depTree.content))
		}
	}
	press(m, ui.KeyEscape)

	follow(t, m, press(m, 'T'))
	if !m.depTree.active || m.depTree.title != "clientapp (resolved packages, from package-lock.json)" {
		t.Fatalf("T: title %q err %v", m.depTree.title, m.depTree.err)
	}
	content := text.Strip(m.depTree.content)
	for _, want := range []string{"4 packages, 2 direct", "react 18.2.0", "└─ loose-envify 1.4.0", "js-tokens 4.0.0", "vite 5.0.0"} {
		if !strings.Contains(content, want) {
			t.Errorf("T content lacks %q:\n%s", want, content)
		}
	}
	if strings.Count(content, "loose-envify") != 2 || !strings.Contains(content, "(above)") {
		t.Errorf("the cycle is not cut:\n%s", content)
	}
}

func TestReleaseNotesNeedAGitHubRepository(t *testing.T) {
	m, _, fake := newManagedEcosystemApp(t)
	selectEcoProject(t, m, ecosystem.NPM)
	m.focus = focusPackages
	m.packages.cursor = rowNamed(t, m, "react")
	follow(t, m, press(m, 'n'))
	if m.releaseNotes.active || !strings.Contains(m.ctx.StatusLine, "gitlab.example/react/react") || !strings.Contains(m.ctx.StatusLine, "GitHub releases") {
		t.Fatalf("non-GitHub repository: active %v status %q", m.releaseNotes.active, m.ctx.StatusLine)
	}

	info := fake.packages["react"]
	info.Repository = "git+https://github.com/facebook/react.git"
	fake.packages["react"] = info
	m.eco.packages = nil
	effect := follow2(t, m, press(m, 'n'))
	if !m.releaseNotes.active || m.releaseNotes.notes != nil || m.releaseNotes.ghOwner != "facebook" || effect == nil {
		t.Fatalf("GitHub: active %v owner %q status %q", m.releaseNotes.active, m.releaseNotes.ghOwner, m.ctx.StatusLine)
	}
	if frame := text.Strip(m.Render().Content); strings.Contains(frame, "NuSpec") || !strings.Contains(frame, "react — Release Notes") {
		t.Errorf("release notes frame:\n%s", frame)
	}
}

// follow2 hands the package fetch's answer to the app and returns the
// effect that answer starts, without running it (a GitHub request).
func follow2(t *testing.T, m *App, effect ui.Effect) ui.Effect {
	t.Helper()
	if effect == nil {
		t.Fatal("no fetch")
	}
	return m.HandleEvent(effect())
}

func TestSourcesListEveryEcosystemWithoutCredentials(t *testing.T) {
	m, _, _ := newManagedEcosystemApp(t)
	effect := press(m, 's')
	// The registries come from the adapters, which read configuration
	// files, so they load off the event loop.
	if !m.sources.active || !m.sources.loading || effect == nil {
		t.Fatalf("s: active %v loading %v effect %v", m.sources.active, m.sources.loading, effect != nil)
	}
	if frame := text.Strip(m.Render().Content); !strings.Contains(frame, "Loading sources...") {
		t.Errorf("no loading state:\n%s", frame)
	}
	follow(t, m, effect)
	if !m.sources.active || m.sources.loading || len(m.sources.eco) != 3 {
		t.Fatalf("sources %v eco %+v", m.sources.active, m.sources.eco)
	}
	frame := text.Strip(m.Render().Content)
	for _, want := range []string{"Sources", "NuGet", "npm", "registry.npmjs.org  public", "@corp  [auth]", "for @corp/* · from ClientApp/.npmrc"} {
		if !strings.Contains(frame, want) {
			t.Errorf("sources lack %q:\n%s", want, frame)
		}
	}
	if strings.Contains(frame, "hunter2") {
		t.Errorf("sources show a password:\n%s", frame)
	}
}

func TestDetailShowsWhatTheRegistrySaysOnce(t *testing.T) {
	m, _, _ := newManagedEcosystemApp(t)
	sent := make(chan ui.Event, 8)
	m.send = func(event ui.Event) { sent <- event }
	selectEcoProject(t, m, ecosystem.NPM)
	// Selecting the project showed its first row; then react.
	m.packages.cursor = rowNamed(t, m, "react")
	m.refreshDetail()
	m.refreshDetail() // loading: no second fetch
	for range 2 {
		select {
		case event := <-sent:
			m.HandleEvent(event)
		case <-time.After(5 * time.Second):
			t.Fatal("no package fetch")
		}
	}
	m.refreshDetail() // cached
	select {
	case event := <-sent:
		t.Fatalf("fetched again: %#v", event)
	case <-time.After(50 * time.Millisecond):
	}
	frame := text.Strip(m.Render().Content)
	for _, want := range []string{"A library for user interfaces.", "MIT · Meta", "gitlab.example"} {
		if !strings.Contains(frame, want) {
			t.Errorf("detail lacks %q:\n%s", want, frame)
		}
	}
}

func TestAdapterRefusalsShowTheirReason(t *testing.T) {
	m, _, fake := newManagedEcosystemApp(t)
	fake.packageErr = errString("registry.example: 503 Service Unavailable")
	selectEcoProject(t, m, ecosystem.NPM)
	m.focus = focusPackages
	m.packages.cursor = rowNamed(t, m, "react")
	follow(t, m, press(m, 'v'))
	if m.ecoPicker.active || !strings.Contains(m.ctx.StatusLine, "503 Service Unavailable") {
		t.Errorf("v status %q", m.ctx.StatusLine)
	}
}

type errString string

func (e errString) Error() string { return string(e) }

// notesManager is a fakeManager whose registry publishes release notes
// with each version, as NuGet's .nuspec does.
type notesManager struct {
	*fakeManager
	notes map[string]ecosystem.ReleaseNotes // by name@version
	asked []string                          // manifest name@version, in order
}

func (n *notesManager) NotesLabel() string { return "Changelog" }

func (n *notesManager) VersionNotes(_ context.Context, project ecosystem.Project, name, version string) (ecosystem.ReleaseNotes, error) {
	n.asked = append(n.asked, filepath.Base(project.Manifest)+" "+name+"@"+version)
	found, ok := n.notes[name+"@"+version]
	if !ok {
		return ecosystem.ReleaseNotes{}, errors.New(name + "@" + version + ": the registry timed out")
	}
	return found, nil
}

// An adapter that is a NotesSource gets the registry-notes tab under its own
// label, even without a GitHub repository, and its notes are read for the
// row's own project; a version whose notes fail says why.
func TestReleaseNotesReadAnAdaptersOwnNotes(t *testing.T) {
	m, _, fake := newManagedEcosystemApp(t)
	notes := &notesManager{fakeManager: fake, notes: map[string]ecosystem.ReleaseNotes{
		"react@19.0.0": {Text: "Actions and the use hook."},
	}}
	for _, p := range m.eco.projects {
		if p.adapter == ecosystem.Adapter(fake) {
			p.adapter = notes
		}
	}
	selectEcoProject(t, m, ecosystem.NPM)
	m.focus = focusPackages
	m.packages.cursor = rowNamed(t, m, "react")
	follow(t, m, press(m, 'n'))
	if !m.releaseNotes.active || m.releaseNotes.notes == nil || m.releaseNotes.activeTab != tabNuSpec {
		t.Fatalf("n: active %v notes %v tab %v status %q", m.releaseNotes.active, m.releaseNotes.notes != nil, m.releaseNotes.activeTab, m.ctx.StatusLine)
	}
	if len(notes.asked) != 1 || !strings.HasSuffix(notes.asked[0], " react@19.0.0") {
		t.Fatalf("asked %q, want the newest version once", notes.asked)
	}
	frame := text.Strip(m.Render().Content)
	for _, want := range []string{"react — Release Notes", "[2] Changelog", "Actions and the use hook.", "18.2.0"} {
		if !strings.Contains(frame, want) {
			t.Errorf("frame lacks %q:\n%s", want, frame)
		}
	}
	if strings.Contains(frame, "NuSpec") {
		t.Errorf("frame names NuGet's notes:\n%s", frame)
	}

	follow(t, m, m.releaseNotes.selectCursor(2))
	frame = text.Strip(m.Render().Content)
	if !strings.Contains(frame, "Error: react@18.3.1: the registry timed out") {
		t.Errorf("failed notes do not say why:\n%s", frame)
	}
}

// T on a package that another package requires too shows the paths to it,
// from remediation.Why, above the tree.
func TestGraphShowsWhyTheSelectedPackageIsInstalled(t *testing.T) {
	m, _, fake := newManagedEcosystemApp(t)
	fake.graph.Nodes[3].Requires = []ecosystem.Edge{{Node: 0}} // vite requires react
	selectEcoProject(t, m, ecosystem.NPM)
	m.focus = focusPackages
	m.packages.cursor = rowNamed(t, m, "react")
	follow(t, m, press(m, 'T'))
	content := text.Strip(m.depTree.content)
	for _, want := range []string{"Why react is installed\n  react 18.2.0\n  vite 5.0.0 → react 18.2.0\n", "4 packages, 2 direct"} {
		if !strings.Contains(content, want) {
			t.Errorf("T content lacks %q:\n%s", want, content)
		}
	}
	press(m, ui.KeyEscape)

	// A package only the project declares gets the tree alone.
	m.packages.cursor = rowNamed(t, m, "vite")
	follow(t, m, press(m, 'T'))
	if content := text.Strip(m.depTree.content); strings.Contains(content, "Why vite") {
		t.Errorf("a path of one package is shown:\n%s", content)
	}
}

// The place chooser names a place's file when it is not the manifest, and
// its description, from the adapter's AddPlaces.
func TestAddPlacesNameTheirFileAndDescription(t *testing.T) {
	m, root, fake := newManagedEcosystemApp(t)
	selectEcoProject(t, m, ecosystem.NPM)
	manifest := m.selectedEco().project.Manifest
	fake.places = []ecosystem.AddPlace{
		{File: manifest, Kind: "dependencies"},
		{File: filepath.Join(root, "ClientApp", "requirements-dev.txt"), Kind: "dev", Description: "development tools"},
	}
	follow(t, m, m.chooseEcoKind("left-pad", "1.3.0", m.selectedEco(), nil))
	if !m.ecoChoice.active || len(m.ecoChoice.items) != 2 {
		t.Fatalf("chooser active %v items %+v status %q", m.ecoChoice.active, m.ecoChoice.items, m.ctx.StatusLine)
	}
	if got := m.ecoChoice.items[0]; got.label != "dependencies" || got.note != "default" {
		t.Errorf("first place %+v", got)
	}
	// relativePath shows slashes on every platform.
	want := "ClientApp/requirements-dev.txt · development tools"
	if got := m.ecoChoice.items[1]; got.label != "dev" || !strings.HasSuffix(got.note, want) {
		t.Errorf("second place %+v, want note ending %q", got, want)
	}
}

// A failed lookup's log line names the package once, then where it looked.
func TestEcoPackageWarningNamesThePackageOnce(t *testing.T) {
	for _, test := range []struct{ key, problem, want string }{
		{"npm\x00http://10.255.255.1:4873/\x00vite\x00/work/manifest", "vite: 10.255.255.1:4873: no response for 20s", "package data for vite (npm, http://10.255.255.1:4873/): 10.255.255.1:4873: no response for 20s"},
		{"nuget\x00\x00newtonsoft.json\x00/work/manifest", "Newtonsoft.Json: not found", "package data for Newtonsoft.Json (nuget): not found"},
		{"cargo\x00\x00serde\x00/work/manifest", "crates.io: timed out", "package data for serde (cargo): crates.io: timed out"},
	} {
		if got := ecoPackageWarning(test.key, test.problem); got != test.want {
			t.Errorf("%q: %q, want %q", test.key, got, test.want)
		}
	}
}

// T on a project that was never restored says which key restores it, and
// keeps dotnet's words for the cause.
func TestTreeOfAnUnrestoredProjectNamesR(t *testing.T) {
	m, _, _ := newManagedEcosystemApp(t)
	m.depTree = newDepTreeOverlay(m, "Api (resolved packages)", true)
	m.depTree.target = filepath.Join("api", "Api.csproj")
	problem := "Api.csproj is not restored: obj/project.assets.json does not exist"
	m.handleEcoTreeReady(ecoTreeReadyMsg{requestID: m.depTree.requestID, err: &nuget.NotRestoredError{Problems: problem}})
	if m.depTree.err == nil || m.depTree.err.Error() != problem+". Press r to restore it, then T again." {
		t.Fatalf("err = %v", m.depTree.err)
	}
	// An expected state is not shown as an error.
	if content := text.Strip(m.depTree.buildContent()); strings.Contains(content, "Error:") {
		t.Errorf("not restored reads as an error:\n%s", content)
	}
	// Any other failure is shown as the tool said it.
	m.depTree = newDepTreeOverlay(m, "Api (resolved packages)", true)
	m.handleEcoTreeReady(ecoTreeReadyMsg{requestID: m.depTree.requestID, err: errors.New("dotnet: not installed")})
	if m.depTree.err == nil || m.depTree.err.Error() != "dotnet: not installed" {
		t.Fatalf("err = %v", m.depTree.err)
	}
	if content := text.Strip(m.depTree.buildContent()); !strings.Contains(content, "Error: dotnet: not installed") {
		t.Errorf("a failure:\n%s", content)
	}
}

// A NuGet graph whose target frameworks reach a package along different
// paths lists the paths under each framework; one whose frameworks agree
// names none.
func TestEcoGraphWhyGroupsPathsByFramework(t *testing.T) {
	both := []string{"net8.0", "net9.0"}
	g := ecosystem.Graph{Nodes: []ecosystem.GraphNode{
		{Name: "Top", Version: "1.0.0", Direct: true, Frameworks: both, Requires: []ecosystem.Edge{{Node: 1, Frameworks: []string{"net8.0"}}, {Node: 2, Frameworks: []string{"net9.0"}}}},
		{Name: "Leaf", Version: "1.0.0", Frameworks: []string{"net8.0"}},
		{Name: "Leaf", Version: "2.0.0", Frameworks: []string{"net9.0"}},
		{Name: "Other", Version: "1.0.0", Direct: true, Frameworks: both, Requires: []ecosystem.Edge{{Node: 4}}},
		{Name: "Same", Version: "1.0.0", Frameworks: both},
	}}
	why := ecoGraphWhy(g, ecosystem.NuGet, "Leaf")
	if why == nil {
		t.Fatal("no paths")
	}
	want := "Why Leaf is installed\n  [net8.0]\n    Top 1.0.0 → Leaf 1.0.0\n  [net9.0]\n    Top 1.0.0 → Leaf 2.0.0\n"
	if got := text.Strip(renderEcoWhy("Leaf", why, 80)); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	why = ecoGraphWhy(g, ecosystem.NuGet, "Same")
	if why == nil || len(why.groups) != 1 || why.groups[0].frameworks != nil {
		t.Fatalf("Same: %+v", why)
	}
	if got := text.Strip(renderEcoWhy("Same", why, 80)); got != "Why Same is installed\n  Other 1.0.0 → Same 1.0.0\n" {
		t.Fatalf("Same:\n%s", got)
	}
}

// A tree guget estimated says so in its title and above the tree.
func TestApproximateTreeSaysSo(t *testing.T) {
	m, _, fake := newManagedEcosystemApp(t)
	fake.graph.From, fake.graph.Approximate = "build.gradle and POM files", true
	selectEcoProject(t, m, ecosystem.NPM)
	m.focus = focusPackages
	follow(t, m, press(m, 'T'))
	if !m.depTree.active || m.depTree.title != "clientapp (resolved packages, from build.gradle and POM files, approximate)" {
		t.Fatalf("T: title %q err %v", m.depTree.title, m.depTree.err)
	}
	content := text.Strip(m.depTree.content)
	if !strings.Contains(content, "Approximate: guget estimated this tree") || !strings.Contains(content, "react 18.2.0") {
		t.Errorf("T content:\n%s", content)
	}
}
