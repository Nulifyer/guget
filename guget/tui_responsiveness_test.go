package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	"github.com/nulifyer/guget/internal/releasenotes"
	ui "github.com/nulifyer/guget/internal/ui"
	style "github.com/nulifyer/guget/internal/ui/style"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// newHangingActionApp is newActionTestApp for App.csproj referencing A, B,
// and C, whose feed holds C's answer until the test ends. It returns once
// every package but C has been assessed.
func newHangingActionApp(t *testing.T) (*goldenApp, string) {
	t.Helper()
	isolateNuGetUser(t)
	packages := actionTestPackages()
	packages[2].fail = "hang"
	feed := newGoldenFeed(t, packages, true)
	root := t.TempDir()
	path := filepath.Join(root, "App.csproj")
	mustWriteFile(t, path, `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0"/><PackageReference Include="B" Version="1.0.0"/><PackageReference Include="C" Version="1.0.0"/></ItemGroup></Project>`)
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+feed.indexURL()+`"/></packageSources></configuration>`)
	g := newGoldenAppWith(t, root, 140, 40, onlyCPending, BuiltFlags{SortBy: "name:asc", NoUpdateCheck: true})
	g.m.focus = focusPackages
	g.m.projects.cursor = 1
	g.m.rebuildPackageRows()
	g.m.refreshDetail()
	return g, path
}

// onlyCPending reports whether every package but C has been assessed.
func onlyCPending(m *App) bool {
	return !m.ctx.Reloading && !m.ctx.Saving && !m.eco.loading && len(m.projects.items) > 0 &&
		m.ctx.PendingPackages.Len() == 1 && m.ctx.PendingPackages.Contains("C") &&
		m.ctx.LoadingDone == m.ctx.LoadingTotal-1
}

func TestHeldUpdatesDoNotWaitForUnrelatedMetadata(t *testing.T) {
	g, path := newHangingActionApp(t)
	m := g.m
	for _, name := range []string{"A", "B"} {
		g.selectPackage(name)
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		effect := afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u", IsRepeat: true})))
		if effect == nil || !m.ctx.Saving {
			t.Fatalf("%s: a ready package was blocked by C's pending assessment", name)
		}
		after, err := os.ReadFile(path)
		if err != nil || string(after) != string(before) {
			t.Fatal("the key handler wrote files on the event loop")
		}
		g.run(effect)
		g.settle()
		if !m.canMutate() || !m.ctx.PendingPackages.Contains("C") {
			t.Fatal("the reload did not release mutations while C stayed pending")
		}
	}
	project, err := msbuild.ParseCsproj(path)
	if err != nil {
		t.Fatal(err)
	}
	for ref := range project.Packages {
		want := "2.0.0"
		if ref.Name == "C" {
			want = "1.0.0"
		}
		if ref.Version.String() != want {
			t.Fatalf("%s=%s, want %s", ref.Name, ref.Version.String(), want)
		}
	}
}

func TestLoadingKeepsPanelsAndHelpVisible(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	m.ctx.Loading = true
	m.ctx.LoadingDone, m.ctx.LoadingTotal = 0, 2
	m.ctx.StatusLine = ""
	view := m.Render()
	for _, label := range []string{"Projects", "Package", "loading package data 0/2"} {
		if !strings.Contains(view.Content, label) {
			t.Fatalf("loading view omits %q", label)
		}
	}
	cmd := m.HandleEvent(ui.KeyPress(ui.Key{Code: '?'}))
	executeActionCmd(t, m, cmd)
	if !m.help.active || !strings.Contains(m.Render().Content, "Navigation") {
		t.Fatal("help inaccessible during loading")
	}
}

// searchResultC puts C, from the selected project's source, in the open
// search's results.
func searchResultC(m *App) {
	m.search.ecoResults = []ecoSearchResult{{SearchResult: ecosystem.SearchResult{Name: "C"}, project: m.selectedEco()}}
	m.search.cursor = 0
}

func TestSearchCancellationAndSessionIsolation(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	m.openSearch()
	searchResultC(m)
	cmd := m.search.HandleKey(ui.KeyPress(ui.Key{Code: ui.KeyEnter}))
	if cmd == nil || !m.search.fetchingVersion {
		t.Fatal("fetch did not start")
	}
	old := cmd()
	m.search.HandleKey(ui.KeyPress(ui.Key{Code: ui.KeyEscape}))
	m.HandleEvent(old)
	if m.ecoPicker.active {
		t.Fatal("canceled search opened a version picker")
	}
	// Forget C's answer, so the reopened search fetches it again.
	m.eco.packages = nil
	m.openSearch()
	searchResultC(m)
	current := m.search.HandleKey(ui.KeyPress(ui.Key{Code: ui.KeyEnter}))
	if current == nil || !m.search.fetchingVersion {
		t.Fatal("reopened search did not fetch")
	}
	m.HandleEvent(old)
	if m.ecoPicker.active || !m.search.active || !m.search.fetchingVersion {
		t.Fatal("old fetch affected reopened search")
	}
	m.HandleEvent(current())
	if !m.ecoPicker.active || m.search.active {
		t.Fatal("current fetch did not open picker")
	}
}

func TestSearchIgnoresStaleResultsAndPendingEnter(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	m.openSearch()
	m.search.input.SetValue("C")
	m.search.lastQuery = "C"
	m.search.debounceID = 3
	m.search.loading = true
	m.search.ecoResults = []ecoSearchResult{{SearchResult: ecosystem.SearchResult{Name: "A"}, project: m.selectedEco()}}
	if cmd := m.search.HandleKey(ui.KeyPress(ui.Key{Code: ui.KeyEnter})); cmd != nil || m.search.fetchingVersion {
		t.Fatal("enter selected hidden stale results")
	}
	m.HandleEvent(searchResultsMsg{requestID: m.search.requestID, id: 1, query: "C", ecoResults: []ecoSearchResult{{SearchResult: ecosystem.SearchResult{Name: "A"}}}})
	if !m.search.loading {
		t.Fatal("earlier identical query replaced current request")
	}
	m.HandleEvent(searchResultsMsg{requestID: m.search.requestID, id: 3, query: "C", ecoResults: []ecoSearchResult{{SearchResult: ecosystem.SearchResult{Name: "C"}}}})
	if m.search.loading || m.search.ecoResults[0].Name != "C" {
		t.Fatal("current results not applied")
	}
	id := m.search.requestID
	m.search.closeOverlay()
	m.openSearch()
	m.search.lastQuery = "C"
	cmd := m.HandleEvent(searchDebounceMsg{requestID: id, id: m.search.debounceID, query: "C"})
	if cmd != nil {
		t.Fatal("closed session started a search")
	}
}

func TestReloadCancelsSearchAndRejectsLateFetch(t *testing.T) {
	m, messages, _ := newActionTestApp(t, "")
	m.openSearch()
	searchResultC(m)
	cmd := m.search.HandleKey(ui.KeyPress(ui.Key{Code: ui.KeyEnter}))
	m.requestReload(reloadRequestedMsg{reason: "test"})
	m.HandleEvent(cmd())
	if m.search.active || m.ecoPicker.active {
		t.Fatal("reload left stale add flow active")
	}
	finishActionReload(t, m, messages)
}

func TestOverlayRepliesCannotCrossOpenings(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	m.releaseNotes = newReleaseNotesOverlay(m, "A")
	oldID := m.releaseNotes.requestID
	m.releaseNotes = newReleaseNotesOverlay(m, "B")
	m.releaseNotes.nsVersions = []string{"1.0.0"}
	m.releaseNotes.ghReleases = []releasenotes.GitHubRelease{{TagName: "v1"}}
	m.releaseNotes.nsLoading, m.releaseNotes.ghLoading = true, true
	for _, msg := range []ui.Event{
		releaseListReadyMsg{requestID: oldID, owner: "wrong", releases: []releasenotes.GitHubRelease{{TagName: "old"}}},
		releaseNotesReadyMsg{requestID: oldID, tag: "v1", body: "wrong"},
		nuspecVersionNotesReadyMsg{requestID: oldID, version: "1.0.0", notes: "wrong"},
	} {
		m.HandleEvent(msg)
	}
	if m.releaseNotes.ghOwner != "" || m.releaseNotes.ghNotes != "" || len(m.releaseNotes.nsNotesCache) != 0 || !m.releaseNotes.nsLoading || !m.releaseNotes.ghLoading {
		t.Fatal("old release reply changed new package")
	}
	m.depTree = newDepTreeOverlay(m, "A", true)
	oldID = m.depTree.requestID
	m.depTree = newDepTreeOverlay(m, "B", true)
	m.HandleEvent(ecoTreeReadyMsg{requestID: oldID, err: errors.New("old failure")})
	if !m.depTree.loading || m.depTree.err != nil {
		t.Fatal("old tree reply changed new overlay")
	}
}

func TestCachedNuSpecNotesStopLoading(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	m.releaseNotes = newReleaseNotesOverlay(m, "A")
	m.releaseNotes.activeTab = tabNuSpec
	m.releaseNotes.nsVersions = []string{"2.0.0", "1.0.0"}
	m.releaseNotes.nsNotesCache = map[string]string{"1.0.0": "cached"}
	m.releaseNotes.nsLoading = true
	if cmd := m.releaseNotes.selectCursor(1); cmd != nil || m.releaseNotes.nsLoading || m.releaseNotes.nsNotes != "cached" {
		t.Fatal("cached notes remained behind spinner")
	}
}

func TestLogUpdatesAreBoundedBatchedAndPreserveScroll(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	lines := make([]string, maxLogLines+100)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %d", i)
	}
	cmd := m.HandleEvent(logBatchMsg{lines: lines})
	if cmd != nil || m.log.vp.GetContent() != "" {
		t.Fatal("hidden logs rebuilt viewport")
	}
	if len(m.ctx.Log) != maxLogLines || m.ctx.Log[0].line != "line 100" {
		t.Fatal("log retention is unbounded or dropped wrong lines")
	}
	m.handleKey(ui.KeyPress(ui.Key{Code: 'l'}))
	if !m.log.vp.AtBottom() {
		t.Fatal("opening log did not follow tail")
	}
	m.log.vp.SetYOffset(10)
	cmd = m.HandleEvent(logBatchMsg{lines: []string{"new line"}})
	if cmd == nil {
		t.Fatal("visible logs did not schedule refresh")
	}
	next := m.HandleEvent(logBatchMsg{lines: []string{"another line"}})
	if next != nil {
		t.Fatal("log burst scheduled duplicate refresh")
	}
	executeActionCmd(t, m, cmd)
	if m.log.vp.YOffset() != 10 || m.log.vp.AtBottom() {
		t.Fatal("live logs yanked reader to bottom")
	}
}

func TestLogForwarderDoesNotBlockWriters(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	messages := make(chan logBatchMsg, 2)
	b := &logBuffer{send: func(msg ui.Event) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		messages <- msg.(logBatchMsg)
	}}
	b.Write([]byte("first\n"))
	select {
	case <-entered:
	case <-time.After(hangLimit):
		t.Fatal("forwarder did not start")
	}
	for i := range 100 {
		b.Write([]byte(fmt.Sprintf("line %d\n", i)))
	}
	close(release)
	var got []string
	for len(got) < 101 {
		select {
		case msg := <-messages:
			got = append(got, msg.lines...)
		case <-time.After(hangLimit):
			t.Fatal("forwarder did not drain")
		}
	}
	if got[0] != "first" || got[100] != "line 99" {
		t.Fatalf("log order changed: %v", got)
	}
}

func TestTinyTerminalDoesNotPanicOrApplyHiddenActions(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	for _, size := range [][2]int{{1, 1}, {20, 2}, {69, 24}, {79, 11}, {70, 12}, {77, 24}, {80, 12}} {
		m.HandleEvent(ui.ResizeEvent{Width: size[0], Height: size[1]})
		for _, overlay := range []string{"main", "search", "help", "notes", "tree"} {
			switch overlay {
			case "search":
				m.openSearch()
			case "help":
				m.help.active = true
			case "notes":
				m.releaseNotes = newReleaseNotesOverlay(m, "A")
			case "tree":
				m.depTree = newDepTreeOverlay(m, "A", true)
			}
			view := m.Render()
			if style.Height(view.Content) > size[1] {
				t.Fatalf("%s height=%d, terminal=%v", overlay, style.Height(view.Content), size)
			}
		}
		if size[0] < minTerminalWidth || size[1] < minTerminalHeight {
			cmd := afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'})))
			if cmd != nil || m.ctx.Saving {
				t.Fatal("small terminal applied hidden action")
			}
		}
	}
}

func TestStatusTruncationPreservesUnicode(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	m.setStatus(strings.Repeat("界", 100), false)
	if !utf8.ValidString(m.ctx.StatusLine) || style.Width(m.ctx.StatusLine) > m.layoutWidth()-6 {
		t.Fatal("status truncation damaged UTF-8 or exceeded width")
	}
}

func TestCanceledSearchStopsNetworkWork(t *testing.T) {
	started, canceled := make(chan struct{}), make(chan struct{})
	var blocking *httptest.Server
	blocking = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v3/index.json":
			fmt.Fprintf(w, `{"version":"3.0.0","resources":[{"@id":"%[1]s/search","@type":"SearchQueryService/3.5.0"},{"@id":"%[1]s/registration/","@type":"RegistrationsBaseUrl/3.6.0"}]}`, blocking.URL)
		case "/search":
			close(started)
			<-r.Context().Done()
			close(canceled)
		default:
			http.NotFound(w, r)
		}
	}))
	defer blocking.Close()
	isolateNuGetUser(t)
	feed := newGoldenFeed(t, actionTestPackages(), false)
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "App.csproj"), `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0"/></ItemGroup></Project>`)
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+feed.indexURL()+`"/><add key="blocking" value="`+blocking.URL+`/v3/index.json"/></packageSources></configuration>`)
	m := loadTestApp(t, root, BuiltFlags{SortBy: "name:asc", NoUpdateCheck: true})
	m.projects.cursor = 1
	m.rebuildPackageRows()
	m.openSearch()
	m.search.ecoProjects = []*ecoProject{m.selectedEco()}
	m.search.eco = ecosystem.NuGet
	cmd := m.search.doSearchCmd("C")
	done := make(chan ui.Event, 1)
	go func() { done <- cmd() }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("search did not start")
	}
	m.search.closeOverlay()
	select {
	case <-canceled:
	case <-time.After(hangLimit):
		t.Fatal("closed search did not cancel HTTP request")
	}
	select {
	case <-done:
	case <-time.After(hangLimit):
		t.Fatal("search command did not exit")
	}
}

func TestSearchExactContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	svc := feed.NewServiceWithEndpoints(feed.Endpoints{Client: &http.Client{}, RegBase: "http://127.0.0.1:1/"})
	_, err := svc.SearchExactContext(ctx, "A")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error=%v, want context cancellation", err)
	}
}

func TestFailedReloadKeepsPendingAssessment(t *testing.T) {
	g, _ := newHangingActionApp(t)
	m := g.m
	// A reload whose scan fails: the projects loaded before stay, and so
	// does the assessment still waiting for C.
	m.ctx.Reloading = true
	m.workspaceGeneration++
	g.run(m.HandleEvent(workspaceReloadedMsg{generation: m.workspaceGeneration, err: errors.New("injected scan failure")}))
	if m.ctx.Reloading || !m.ctx.StatusIsErr {
		t.Fatal("failed reload left the reload running")
	}
	g.settledWhen = func(m *App) bool { return !m.ctx.Reloading }
	g.settle()
	if !m.ctx.PendingPackages.Contains("C") || len(m.eco.projects) == 0 || m.eco.cancel == nil {
		t.Fatal("failed reload dropped the loaded projects or C's assessment")
	}
}

func TestPackageSavesReuseFeedDiscovery(t *testing.T) {
	isolateNuGetUser(t)
	feed := newGoldenFeed(t, actionTestPackages(), false)
	var hits atomic.Int32
	counting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v3/index.json" {
			hits.Add(1)
		}
		feed.serve(w, r)
	}))
	defer counting.Close()
	// The index names the feed's own resources, so only discovery goes
	// through the counting server.
	root := t.TempDir()
	path := filepath.Join(root, "App.csproj")
	config := filepath.Join(root, "NuGet.Config")
	mustWriteFile(t, path, `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0"/><PackageReference Include="B" Version="1.0.0"/></ItemGroup></Project>`)
	mustWriteFile(t, config, `<configuration><packageSources><clear/><add key="test" value="`+counting.URL+`/v3/index.json"/></packageSources></configuration>`)
	m := loadTestApp(t, root, BuiltFlags{SortBy: "name:asc", NoUpdateCheck: true})
	m.focus = focusPackages
	m.projects.cursor = 1
	m.rebuildPackageRows()
	messages := make(chan ui.Event, 30)
	m.SetSender(func(msg ui.Event) { messages <- msg })
	initial := hits.Load()
	if initial == 0 {
		t.Fatal("the load did not discover the feed")
	}
	m.selectPackageByName("A")
	executeActionCmd(t, m, m.updatePackage(scopeSelected))
	finishActionReload(t, m, messages)
	if hits.Load() != initial {
		t.Fatalf("package save repeated feed discovery: %d requests, want %d", hits.Load(), initial)
	}
	m.requestReload(reloadRequestedMsg{automatic: true, paths: []string{path}})
	finishActionReload(t, m, messages)
	if hits.Load() != initial {
		t.Fatal("project watcher repeated feed discovery")
	}
	m.requestReload(reloadRequestedMsg{reason: "manual reload"})
	finishActionReload(t, m, messages)
	// Discovery can start just after the reload settles.
	awaitEvents(t, m, messages, func() bool { return hits.Load() > initial }, "manual reload did not refresh the feed")
	manual := hits.Load()
	// A source configuration change drops cached services and credentials.
	mustWriteFile(t, config, `<configuration><packageSources><clear/><add key="renamed" value="`+counting.URL+`/v3/index.json"/></packageSources></configuration>`)
	m.requestReload(reloadRequestedMsg{automatic: true, paths: []string{config}})
	finishActionReload(t, m, messages)
	awaitEvents(t, m, messages, func() bool { return hits.Load() > manual }, "NuGet.Config change kept the old feed")
}

// awaitEvents handles the app's events until done reports true, failing
// with why after five seconds.
func awaitEvents(t *testing.T, m *App, messages <-chan ui.Event, done func() bool, why string) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for !done() {
		select {
		case msg := <-messages:
			executeActionCmd(t, m, m.HandleEvent(msg))
		case <-time.After(20 * time.Millisecond):
		case <-deadline.C:
			t.Fatal(why)
		}
	}
}

func TestSourcesOverlayScrollsLongLists(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	m.ctx.Height = 20
	m.sources.eco = nil
	for i := range 20 {
		m.sources.eco = append(m.sources.eco, ecoRegistry{Registry: ecosystem.Registry{Name: fmt.Sprintf("source-%d", i), URL: "https://example.invalid/feed"}, ecosystem: ecosystem.NuGet})
	}
	m.sources.active = true
	m.sources.Render()
	if m.sources.vp.TotalLineCount() <= m.sources.vp.Height() {
		t.Fatal("fixture does not require scrolling")
	}
	for range 100 {
		m.sources.HandleKey(ui.KeyPress(ui.Key{Code: ui.KeyDown}))
	}
	if !m.sources.vp.AtBottom() || !strings.Contains(m.sources.Render(), "source-19") {
		t.Fatal("last source is inaccessible")
	}
}

func TestSourcesOverlayLinksOnlyWebAddresses(t *testing.T) {
	old := hyperlinkEnabled
	hyperlinkEnabled = true
	t.Cleanup(func() { hyperlinkEnabled = old })
	m, _, _ := newActionTestApp(t, "")
	for url, linked := range map[string]bool{
		"https://proxy.golang.org": true, "http://localhost:3000/v3": true, "direct": false, "/srv/packages": false, `C:\packages`: false,
	} {
		m.sources.eco = []ecoRegistry{{Registry: ecosystem.Registry{Name: "source", URL: url}, ecosystem: ecosystem.Go}}
		if got := strings.Contains(strings.Join(m.sources.ecoSourceLines(60), "\n"), "\x1b]8;;"); got != linked {
			t.Errorf("%s: linked = %v, want %v", url, got, linked)
		}
	}
}

func TestShortPickerKeepsSelectedRowVisible(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	m.ctx.Height = 16
	info := ecosystem.PackageInfo{Name: "A"}
	for i := range 30 {
		info.Versions = append(info.Versions, ecosystem.PublishedVersion{Version: fmt.Sprintf("9.9.%d", 29-i)})
	}
	m.ecoPicker = newEcoVersionPicker(m, info, m.selectedEco())
	m.ecoPicker.cursor = 29
	picker := m.ecoPicker.Render()
	if !strings.Contains(picker, "9.9.0") || !strings.Contains(m.Render().Content, "9.9.0") {
		t.Fatal("short picker hides the selected version")
	}
	if h := style.Height(picker); h > m.overlayHeight() {
		t.Fatalf("picker height=%d, overlay=%d", h, m.overlayHeight())
	}
}

func TestNarrowLayoutKeepsPackageNamesReadable(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	for _, width := range []int{120, 140, 160, 200} {
		m.ctx.Width = width
		left, mid, right := m.panelWidths()
		if mid < 40 || left < 10 || right < 10 || left+mid+right != width {
			t.Fatalf("terminal=%d, panels=%d/%d/%d", width, left, mid, right)
		}
	}
	// Below 120 columns two panels show: Projects and the list, or with
	// the detail focused, the list and the detail.
	for _, width := range []int{80, 99, 100, 119} {
		m.ctx.Width = width
		m.focus = focusPackages
		left, mid, right := m.panelWidths()
		if mid < 56 || left < 14 || right != 0 || left+mid != width {
			t.Fatalf("terminal=%d, panels=%d/%d/%d", width, left, mid, right)
		}
		m.focus = focusDetail
		left, mid, right = m.panelWidths()
		if mid < 40 || left != 0 || right < 30 || mid+right != width {
			t.Fatalf("terminal=%d with the detail focused, panels=%d/%d/%d", width, left, mid, right)
		}
	}
}

func TestHelpDescriptionsWrapInsideViewport(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	m.ctx.Width = 80
	m.help.active = true
	m.help.refreshView()
	for _, line := range strings.Split(m.help.vp.GetContent(), "\n") {
		if style.Width(line) > m.help.vp.Width() {
			t.Fatalf("help line is clipped: %q", line)
		}
	}
}

// A window snapped to half a 1280-pixel screen is 77 columns: the panels
// shrink to fit rather than ask for a larger terminal, and every line fits.
// Below 120 columns the detail shows on demand.
func TestNarrowTerminalShowsThePanels(t *testing.T) {
	m, _ := newMixedEcosystemApp(t)
	for _, width := range []int{70, 77} {
		m.HandleEvent(ui.ResizeEvent{Width: width, Height: 24})
		m.HandleEvent(resizeDebounceMsg{id: m.resizeDebounceID})
		frame := text.Strip(m.Render().Content)
		if strings.Contains(frame, "Resize terminal") || !strings.Contains(frame, "Available") || !strings.Contains(frame, "react") {
			t.Fatalf("%d columns:\n%s", width, frame)
		}
		for i, line := range strings.Split(frame, "\n") {
			if w := style.Width(line); w > width {
				t.Errorf("%d columns: line %d is %d wide: %q", width, i, w, line)
			}
		}
	}
	m.HandleEvent(ui.ResizeEvent{Width: minTerminalWidth - 1, Height: 24})
	if frame := text.Strip(m.Render().Content); !strings.Contains(frame, "Resize terminal to at least 70 x 12.") || !strings.Contains(frame, "q / ctrl+c quit") {
		t.Fatalf("69 columns:\n%s", frame)
	}
	// The screen's own hint holds: esc does not quit, q does.
	if effect := m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEscape})); effect != nil {
		t.Fatal("esc quit the too-small screen")
	}
	if effect := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'q'})); effect == nil {
		t.Fatal("q did not quit the too-small screen")
	} else if _, ok := effect().(ui.QuitEvent); !ok {
		t.Fatal("q did not quit the too-small screen")
	}
}

// At 80 columns the list keeps its Available column; enter on a package
// shows its detail in place of the Projects panel, and tab moves on.
func TestNarrowTerminalShowsAvailableAndDetailOnDemand(t *testing.T) {
	initTheme("auto-dark", true)
	m, _, _ := newActionTestApp(t, "")
	m.HandleEvent(ui.ResizeEvent{Width: 80, Height: 24})
	m.focus = focusPackages
	m.relayout()
	frame := text.Strip(m.Render().Content)
	if !strings.Contains(frame, "Available") || strings.Contains(frame, "App.csproj  1.0.0 → 2.0.0") || !strings.Contains(frame, "Projects") {
		t.Fatalf("packages focused:\n%s", frame)
	}
	m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEnter}))
	frame = text.Strip(m.Render().Content)
	if m.focus != focusDetail || !strings.Contains(frame, "App.csproj  1.0.0 → 2.0.0") || strings.Contains(frame, "Projects") || !strings.Contains(frame, "Available") {
		t.Fatalf("enter did not show the detail:\n%s", frame)
	}
	m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyTab}))
	frame = text.Strip(m.Render().Content)
	if !strings.Contains(frame, "Projects") || strings.Contains(frame, "App.csproj  1.0.0 → 2.0.0") {
		t.Fatalf("tab from the detail:\n%s", frame)
	}
	// Esc leaves the detail for the package list, as it closes the other
	// views enter opens.
	m.focus = focusPackages
	m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEnter}))
	m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEscape}))
	frame = text.Strip(m.Render().Content)
	if m.focus != focusPackages || !strings.Contains(frame, "Projects") || strings.Contains(frame, "App.csproj  1.0.0 → 2.0.0") {
		t.Fatalf("esc from the detail: focus %v\n%s", m.focus, frame)
	}
}

// Esc leaves the full-screen log for its panel, or hides it when the
// terminal is too short for the panel; it never quits.
func TestEscLeavesTheFullScreenLog(t *testing.T) {
	initTheme("auto-dark", true)
	m, _, _ := newActionTestApp(t, "")
	m.HandleEvent(ui.ResizeEvent{Width: 140, Height: 40})
	m.focus = focusPackages
	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'l', Text: "l"}))
	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'l', Text: "l"}))
	if !m.ctx.LogFull {
		t.Fatal("l l did not show the log full screen")
	}
	if effect := m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEscape})); effect != nil {
		t.Fatal("esc in the full-screen log returned an effect")
	}
	if m.ctx.LogFull || !m.ctx.ShowLogs {
		t.Fatalf("esc: full %v shown %v, want the log panel", m.ctx.LogFull, m.ctx.ShowLogs)
	}
	if frame := text.Strip(m.Render().Content); !strings.Contains(frame, "App.csproj  1.0.0 → 2.0.0") {
		t.Fatalf("the panels did not come back:\n%s", frame)
	}

	// Too short for the panel: the log shows full screen at once, and esc
	// hides it.
	m.HandleEvent(ui.ResizeEvent{Width: 80, Height: 16})
	if !m.compactLogs() {
		t.Fatal("the log is not full screen at 80x16")
	}
	m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEscape}))
	if m.ctx.ShowLogs || m.focus != focusPackages {
		t.Fatalf("esc at 80x16: shown %v focus %v, want the log hidden", m.ctx.ShowLogs, m.focus)
	}
}
