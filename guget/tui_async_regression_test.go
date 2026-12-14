package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	ui "github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"
)

func TestRegressionSearchPaste(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	m.openSearch()
	m.HandleEvent(ui.PasteEvent{Text: "Newtonsoft.Json"})
	if m.search.input.Value() != "Newtonsoft.Json" {
		t.Fatalf("pasted query was dropped: value=%q", m.search.input.Value())
	}
}

func TestRegressionBackgroundMetadataPreservesDetailScroll(t *testing.T) {
	packages := actionTestPackages()
	packages[0].description = strings.Repeat("long description words ", 200)
	m, messages, _ := newActionTestAppFeed(t, "", packages)
	m.selectPackageByName("A")
	m.HandleEvent(ui.ResizeEvent{Width: 140, Height: 12})
	// A's description arrives in the background once the detail is drawn.
	m.refreshDetail()
	deadline := time.After(5 * time.Second)
	for m.ecoPackageInfo(selectedRow(m)) == nil {
		select {
		case msg := <-messages:
			executeActionCmd(t, m, m.HandleEvent(msg))
		case <-deadline:
			t.Fatal("A's package data never arrived")
		}
	}
	m.refreshDetail()
	m.detail.vp.SetYOffset(3)
	if m.detail.vp.YOffset() != 3 {
		t.Fatal("bad fixture")
	}
	key := ecoPackageKey(m.selectedEco(), m.packages.rows[0].eco.Dep.Source, "B")
	executeActionCmd(t, m, m.HandleEvent(ecoPackageMsg{key: key, info: ecosystem.PackageInfo{Name: "B"}}))
	if m.detail.vp.YOffset() != 3 {
		t.Fatalf("unrelated B metadata reset A detail scroll to %d", m.detail.vp.YOffset())
	}
}

func TestRegressionDependencyOverlayWidthResize(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	m.depTree = newDepTreeOverlay(m, "test", false)
	old := m.depTree.vp.Width()
	m.HandleEvent(ui.KeyPress(ui.Key{Code: '['}))
	w, _ := m.depTreeOverlaySize()
	if m.depTree.vp.Width() != w-6 {
		t.Fatalf("resized overlay width %d but viewport remains %d (old %d)", w, m.depTree.vp.Width(), old)
	}
}

func TestRegressionCanceledMouseRemove(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	m.confirmRemove = newConfirmRemove(m, "A")
	view := m.Render()
	regions := m.confirmRemove.MouseRegions()
	button := regions[2]
	event := ui.MouseClick(ui.Mouse{X: button.rect.x, Y: button.rect.y, Button: ui.MouseLeft})
	m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEscape}))
	if m.confirmRemove.active {
		t.Fatal("cancel did not close overlay")
	}
	cmd := view.OnMouse(event)
	if cmd != nil || m.ctx.Saving {
		t.Fatalf("canceled confirmation accepted delayed mouse input: saving=%v", m.ctx.Saving)
	}
}

func TestRegressionReopenedProjectChooserRejectsOldMouseRow(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	m.ecoChoice = newEcoChooser(m, "Add to projects", "Example 1.0.0", []ecoChoiceItem{{label: "One.csproj"}, {label: "Two.csproj"}}, true, func([]int) ui.Effect { return nil })
	view := m.Render()
	row := m.ecoChoice.MouseRegions()[2]
	event := ui.MouseClick(ui.Mouse{X: row.rect.x, Y: row.rect.y, Button: ui.MouseLeft})
	m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEscape}))
	m.ecoChoice = newEcoChooser(m, "Add to projects", "Example 1.0.0", []ecoChoiceItem{{label: "Other.csproj"}}, true, func([]int) ui.Effect { return nil })
	defer func() {
		if err := recover(); err != nil {
			t.Errorf("old mouse row panicked in reopened chooser: %v", err)
		}
	}()
	view.OnMouse(event)
	if m.ecoChoice.cursor != 0 || m.ecoChoice.items[0].selected {
		t.Error("old mouse row changed reopened chooser")
	}
}

func TestRegressionNuSpecReadsCompleteHTTPBody(t *testing.T) {
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "<package><metadata>")
		w.(http.Flusher).Flush()
		<-release
		fmt.Fprint(w, "<releaseNotes>Actual release notes</releaseNotes></metadata></package>")
	}))
	defer server.Close()
	defer unblock()
	svc := feed.NewServiceWithEndpoints(feed.Endpoints{Client: server.Client(), FlatBase: server.URL})
	done := make(chan string, 1)
	go func() { done <- svc.FetchNuspec("Example", "1.0.0") }()
	select {
	case body := <-done:
		if !strings.Contains(body, "Actual release notes") {
			t.Fatalf("fetch returned before complete body: %q", body)
		}
	case <-time.After(50 * time.Millisecond):
		unblock()
		select {
		case body := <-done:
			if !strings.Contains(body, "Actual release notes") {
				t.Fatalf("incomplete body: %q", body)
			}
		case <-time.After(time.Second):
			t.Fatal("fetch did not complete")
		}
	}
}

func TestRegressionClosedNuSpecOverlayCancelsHTTP(t *testing.T) {
	started, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-r.Context().Done():
			close(canceled)
		case <-release:
		}
	}))
	defer server.Close()
	defer close(release)
	m, _, _ := newActionTestApp(t, "")
	m.releaseNotes = newReleaseNotesOverlay(m, "Example")
	m.releaseNotes.activeTab = tabNuSpec
	m.releaseNotes.notes = nuget.FeedNotes([]*feed.NugetService{feed.NewServiceWithEndpoints(feed.Endpoints{Client: server.Client(), FlatBase: server.URL})})
	m.releaseNotes.nsPkgID = "Example"
	m.releaseNotes.nsVersions = []string{"2.0.0", "1.0.0"}
	cmd := m.releaseNotes.selectCursor(1)
	done := make(chan ui.Event, 1)
	go func() { done <- cmd() }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("fetch did not start")
	}
	m.releaseNotes.HandleKey(ui.KeyPress(ui.Key{Code: ui.KeyEscape}))
	select {
	case <-canceled:
	case <-time.After(100 * time.Millisecond):
		t.Fatal("closed overlay left HTTP request running")
	}
}

// twoFrameworkApp is App.csproj on net9.0 and Older.csproj on net8.0, both
// referencing A 1.0.0, where A 2.0.0 supports net8.0 and 3.0.0 only net9.0.
// All Projects is selected.
func twoFrameworkApp(t *testing.T) (*App, chan ui.Event, string, string) {
	t.Helper()
	files := map[string]string{
		"App.csproj":   `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net9.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0"/></ItemGroup></Project>`,
		"Older.csproj": `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0"/></ItemGroup></Project>`,
	}
	m, messages, root := newActionTestAppFiles(t, files, actionTestPackages())
	m.projects.cursor = 0
	m.rebuildPackageRows()
	return m, messages, filepath.Join(root, "App.csproj"), filepath.Join(root, "Older.csproj")
}

func TestRegressionAllProjectsCompatibleUpdateRespectsEveryFramework(t *testing.T) {
	for _, key := range []rune{'u', 'U'} {
		t.Run(string(key), func(t *testing.T) {
			m, messages, first, second := twoFrameworkApp(t)
			m.selectPackageByName("A")
			executeActionCmd(t, m, m.handleKey(ui.KeyPress(ui.Key{Code: key, Text: string(key)})))
			finishActionReload(t, m, messages)
			// Each project moves to the newest version it can use: never
			// 3.0.0 for the net8.0 project.
			want := map[string]string{first: "3.0.0", second: "2.0.0"}
			for path, version := range want {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(string(data), `Include="A" Version="`+version+`"`) {
					t.Fatalf("compatible update wrote %s:\n%s", path, data)
				}
			}
		})
	}
}

func TestRegressionAllProjectsShowsVulnerableMiddleVersion(t *testing.T) {
	packages := actionTestPackages()
	packages[0].versions[1].vulnerable = 2
	files := map[string]string{}
	for _, version := range []string{"1.0.0", "2.0.0", "3.0.0"} {
		files["P"+version+".csproj"] = `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net9.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="` + version + `"/></ItemGroup></Project>`
	}
	m, _, _ := newActionTestAppFiles(t, files, packages)
	m.projects.cursor = 0
	m.rebuildPackageRows()
	if len(m.packages.rows) != 1 || !m.packages.rows[0].eco.Vulnerable() {
		t.Fatal("A 2.0.0 is vulnerable in a project but aggregate warning is missing")
	}
	m.packages.cursor = 0
	detail := text.Strip(m.renderDetail(m.packages.rows[0]))
	if !strings.Contains(detail, "2.0.0") || !strings.Contains(detail, "P2.0.0.csproj") {
		t.Fatalf("intermediate installed advisory missing from detail: %q", detail)
	}
}

func TestMouseCommandFromBeforeResizeIsIgnored(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	m.confirmRemove = newConfirmRemove(m, "A")
	view := m.Render()
	button := m.confirmRemove.MouseRegions()[2]
	event := ui.MouseClick(ui.Mouse{X: button.rect.x, Y: button.rect.y, Button: ui.MouseLeft})
	m.HandleEvent(ui.ResizeEvent{Width: 100, Height: 20})
	cmd := view.OnMouse(event)
	if cmd != nil || m.ctx.Saving || !m.confirmRemove.active {
		t.Fatal("pre-resize click accepted")
	}
}

func TestCompatibleUpdateScopeIncludesEveryAffectedFramework(t *testing.T) {
	// A version both projects take from one Directory.Packages.props must
	// suit both projects' frameworks, even with only one project selected.
	files := map[string]string{
		"Directory.Packages.props": `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup><PackageVersion Include="A" Version="1.0.0"/></ItemGroup></Project>`,
		"App.csproj":               `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net9.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A"/></ItemGroup></Project>`,
		"Older.csproj":             `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A"/></ItemGroup></Project>`,
	}
	m, messages, root := newActionTestAppFiles(t, files, actionTestPackages())
	selectProjectFile(t, m, filepath.Join(root, "App.csproj"))
	m.selectPackageByName("A")
	row := selectedRow(m)
	if row.eco.Update != "2.0.0" {
		t.Fatalf("selected view omitted another shared owner's framework: update %q", row.eco.Update)
	}
	executeActionCmd(t, m, m.handleKey(ui.KeyPress(ui.Key{Code: 'u', Text: "u"})))
	finishActionReload(t, m, messages)
	data, err := os.ReadFile(filepath.Join(root, "Directory.Packages.props"))
	if err != nil || !strings.Contains(string(data), `Include="A" Version="2.0.0"`) {
		t.Fatalf("shared owner update: %s, %v", data, err)
	}
}

func TestDelayedSearchMouseRowKeepsResultIdentity(t *testing.T) {
	for _, test := range []struct {
		name         string
		results      func(first, second ecoSearchResult) []ecoSearchResult
		changeQuery  bool
		wantSelected bool
	}{
		{name: "shorter results", results: func(first, _ ecoSearchResult) []ecoSearchResult { return []ecoSearchResult{first} }},
		{name: "changed query", results: func(_, second ecoSearchResult) []ecoSearchResult { return []ecoSearchResult{second} }, changeQuery: true},
		{name: "reordered results", results: func(first, second ecoSearchResult) []ecoSearchResult { return []ecoSearchResult{second, first} }, wantSelected: true},
		{name: "changed source", results: func(first, second ecoSearchResult) []ecoSearchResult {
			second.Source = "https://other.example.test/v3/index.json"
			return []ecoSearchResult{first, second}
		}},
		{name: "changed version", results: func(first, second ecoSearchResult) []ecoSearchResult {
			second.Latest = "4.0.0"
			return []ecoSearchResult{first, second}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			m, _, _ := newActionTestApp(t, "")
			source := m.packages.rows[0].eco.Dep.Source
			first := ecoSearchResult{SearchResult: ecosystem.SearchResult{Name: "B", Latest: "3.0.0", Source: source}, project: m.selectedEco()}
			second := ecoSearchResult{SearchResult: ecosystem.SearchResult{Name: "C", Latest: "3.0.0", Source: source}, project: m.selectedEco()}
			m.openSearch()
			m.search.input.SetValue("Candidate")
			m.search.lastQuery = "Candidate"
			m.search.loading = false
			m.search.ecoResults = []ecoSearchResult{first, second}

			view := m.Render()
			row := m.search.MouseRegions()[3] // Close, input, first result, second result.
			event := ui.MouseClick(ui.Mouse{X: row.rect.x, Y: row.rect.y, Button: ui.MouseLeft})
			if test.changeQuery {
				m.HandleEvent(ui.PasteEvent{Text: "Extra"})
			}
			m.HandleEvent(searchResultsMsg{
				requestID: m.search.requestID, id: m.search.debounceID,
				query: m.search.lastQuery, ecoResults: test.results(first, second),
			})
			cmd := view.OnMouse(event)
			if !test.wantSelected {
				if cmd != nil || m.search.fetchingVersion {
					t.Fatal("delayed mouse row selected a removed or changed search result")
				}
				return
			}
			if cmd == nil || !m.search.fetchingVersion {
				t.Fatal("reordered result lost its captured package identity")
			}
			msg, ok := cmd().(ecoPackageMsg)
			if !ok || msg.err != nil || msg.info.Name != "C" {
				t.Fatalf("delayed row fetched %#v; expected C", msg)
			}
		})
	}
}
