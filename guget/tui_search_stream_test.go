package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	ui "github.com/nulifyer/guget/internal/ui"
	"github.com/nulifyer/guget/internal/ui/text"
)

// searchSource is a NuGet source whose search answers ids. A slow one
// waits for release before it answers, tells asked when a search reaches
// it, and canceled when its caller gave up first.
type searchSource struct {
	ids             []string
	release         chan struct{}
	asked, canceled chan string
	server          *httptest.Server
}

func newSearchSource(t *testing.T, slow bool, ids ...string) *searchSource {
	t.Helper()
	s := &searchSource{ids: ids}
	if slow {
		s.release = make(chan struct{})
		s.asked, s.canceled = make(chan string, 8), make(chan string, 8)
	}
	s.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.json":
			_ = json.NewEncoder(w).Encode(map[string]any{"version": "3.0.0", "resources": []map[string]string{
				{"@id": s.server.URL + "/query", "@type": "SearchQueryService/3.5.0"},
				{"@id": s.server.URL + "/registration/", "@type": "RegistrationsBaseUrl/3.6.0"},
			}})
		case "/query":
			query := r.URL.Query().Get("q")
			if s.release != nil {
				s.asked <- query
				select {
				case <-s.release:
				case <-r.Context().Done():
					s.canceled <- query
					return
				}
			}
			var data []string
			for _, id := range s.ids {
				data = append(data, `{"id":"`+id+`","version":"1.0.0"}`)
			}
			io.WriteString(w, `{"data":[`+strings.Join(data, ",")+`]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(func() {
		if s.release != nil {
			select {
			case <-s.release:
			default:
				close(s.release)
			}
		}
		s.server.Close()
	})
	return s
}

func (s *searchSource) indexURL() string { return s.server.URL + "/index.json" }

// nextSearchReport hands the app the search's next report.
func nextSearchReport(t *testing.T, m *App, effect ui.Effect) searchResultsMsg {
	t.Helper()
	if effect == nil {
		t.Fatal("the search ended early")
	}
	done := make(chan ui.Event, 1)
	go func() { done <- effect() }()
	select {
	case event := <-done:
		msg, ok := event.(searchResultsMsg)
		if !ok {
			t.Fatalf("search reported %T", event)
		}
		m.HandleEvent(msg)
		return msg
	case <-time.After(5 * time.Second):
		t.Fatal("no search report")
	}
	return searchResultsMsg{}
}

func searchNames(m *App) []string {
	var names []string
	for _, r := range m.search.ecoResults {
		names = append(names, r.Name)
	}
	return names
}

// A slow private feed does not hold back nuget.org's results: they show as
// soon as nuget.org answers, the row names the source still searching, and
// the feed's results join the list without moving the selection. Mapping
// filters each source's results as it does when searching all at once, and
// a new query cancels the old one's pending sources.
func TestSearchShowsEachSourceAsItAnswers(t *testing.T) {
	isolateNuGetUser(t)
	// corp is listed first and answers last; nuget.org may not supply
	// Corp.* and corp only Corp.*, so Corp.Fake and Json.Stray are dropped.
	corp := newSearchSource(t, true, "Corp.Json", "Json.Stray")
	public := newSearchSource(t, false, "Json.A", "Corp.Fake", "Json.B")
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/>`+
		`<add key="corp" value="`+corp.indexURL()+`"/><add key="nuget.org" value="`+public.indexURL()+`"/></packageSources>`+
		`<packageSourceMapping><packageSource key="corp"><package pattern="Corp.*"/></packageSource>`+
		`<packageSource key="nuget.org"><package pattern="*"/></packageSource></packageSourceMapping></configuration>`)
	writeCLIProject(t, root, "App", `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`)
	m := loadTestApp(t, root, BuiltFlags{SortBy: "name:asc", NoUpdateCheck: true})
	m.openSearch()
	m.search.ecoProjects, m.search.eco = m.eco.projects, ecosystem.NuGet
	m.search.lastQuery = "Json"

	// First every source is pending, by name.
	msg := nextSearchReport(t, m, m.search.doSearchCmd("Json"))
	if !m.search.loading || !slices.Equal(m.search.pending, []string{"corp", "nuget.org"}) {
		t.Fatalf("first report: loading %v pending %q results %q", m.search.loading, m.search.pending, searchNames(m))
	}
	if frame := text.Strip(m.search.Render()); !strings.Contains(frame, "Searching corp, nuget.org...") {
		t.Fatalf("frame lacks the sources searching:\n%s", frame)
	}
	// nuget.org answers while corp still waits.
	for len(m.search.ecoResults) == 0 {
		msg = nextSearchReport(t, m, msg.next)
	}
	if got := searchNames(m); !slices.Equal(got, []string{"Json.A", "Json.B"}) || m.search.loading || !slices.Equal(m.search.pending, []string{"corp"}) {
		t.Fatalf("before corp answered: results %q loading %v pending %q", got, m.search.loading, m.search.pending)
	}
	if frame := text.Strip(m.search.Render()); !strings.Contains(frame, "Still searching corp...") || !strings.Contains(frame, "Json.A") {
		t.Fatalf("frame lacks the results or the source still searching:\n%s", frame)
	}
	m.search.HandleKey(ui.KeyPress(ui.Key{Code: ui.KeyDown}))
	if m.search.cursor != 1 {
		t.Fatalf("cursor %d", m.search.cursor)
	}

	// corp answers: its result joins the list, Json.B stays selected.
	close(corp.release)
	for msg.next != nil {
		msg = nextSearchReport(t, m, msg.next)
	}
	if got := searchNames(m); !slices.Equal(got, []string{"Json.A", "Json.B", "Corp.Json"}) || len(m.search.pending) != 0 || m.search.loading {
		t.Fatalf("after corp answered: results %q pending %q loading %v", got, m.search.pending, m.search.loading)
	}
	if selected := m.search.ecoResults[m.search.cursor]; selected.Name != "Json.B" {
		t.Fatalf("selection moved to %s", selected.Name)
	}
	if frame := text.Strip(m.search.Render()); strings.Contains(frame, "Still searching") {
		t.Fatalf("frame still says sources are searching:\n%s", frame)
	}

	// A new query cancels the old one's sources still searching.
	slow := newSearchSource(t, true)
	other := t.TempDir()
	mustWriteFile(t, filepath.Join(other, "NuGet.Config"), `<configuration><packageSources><clear/>`+
		`<add key="slow" value="`+slow.indexURL()+`"/><add key="nuget.org" value="`+public.indexURL()+`"/></packageSources></configuration>`)
	writeCLIProject(t, other, "App", `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`)
	m = loadTestApp(t, other, BuiltFlags{SortBy: "name:asc", NoUpdateCheck: true})
	m.openSearch()
	m.search.ecoProjects, m.search.eco = m.eco.projects, ecosystem.NuGet
	m.search.lastQuery = "Json"
	msg = nextSearchReport(t, m, m.search.doSearchCmd("Json"))
	select {
	case <-slow.asked:
	case <-time.After(5 * time.Second):
		t.Fatal("the slow source was not asked")
	}
	m.search.handleInput(ui.KeyPress(ui.Key{Code: 'x'}))
	select {
	case query := <-slow.canceled:
		if query != "Json" {
			t.Fatalf("canceled %q", query)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a new query left the old one's slow source searching")
	}
	// The old search ends; its reports change nothing.
	for steps := 0; msg.next != nil; steps++ {
		if steps > 10 {
			t.Fatal("the canceled search did not end")
		}
		event := msg.next()
		if event == nil {
			break
		}
		msg = event.(searchResultsMsg)
		m.HandleEvent(msg)
	}
	if len(m.search.ecoResults) != 0 || m.search.lastQuery != "x" {
		t.Fatalf("old search changed the new one: results %q query %q", searchNames(m), m.search.lastQuery)
	}
}

// azureTransport answers for an Azure DevOps feed named corp whose upstream
// is nuget.org, in place of http.DefaultTransport. nuget.org finds found,
// "ID version"; the feed serves versions, by lowercase ID, once serve is
// closed.
type azureTransport struct {
	found    []string
	versions map[string]string
	serve    chan struct{}
	public   chan string // the queries nuget.org heard
}

func (a *azureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	code, body := http.StatusNotFound, ""
	path := r.URL.Path
	switch r.URL.Host {
	case "pkgs.dev.azure.com":
		if strings.HasSuffix(path, "/nuget/v3/index.json") {
			code, body = http.StatusOK, `{"version":"3.0.0","resources":[{"@id":"https://pkgs.dev.azure.com/reg/","@type":"RegistrationsBaseUrl/3.6.0"}]}`
			break
		}
		select {
		case <-a.serve:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/reg/"), "/index.json")
		if version, ok := a.versions[id]; ok {
			code, body = http.StatusOK, `{"items":[{"items":[{"catalogEntry":{"id":"`+id+`","version":"`+version+`"}}]}]}`
		}
	case "feeds.dev.azure.com":
		code, body = http.StatusOK, `{"upstreamSources":[{"protocol":"nuget","location":"https://api.nuget.org/v3/index.json","upstreamSourceType":"public"}]}`
		if strings.HasSuffix(path, "/packages") {
			body = `{"value":[]}`
		}
	case "api.nuget.org":
		code, body = http.StatusOK, `{"version":"3.0.0","resources":[{"@id":"https://api.nuget.org/query","@type":"SearchQueryService/3.5.0"},{"@id":"https://api.nuget.org/reg/","@type":"RegistrationsBaseUrl/3.6.0"}]}`
		if strings.HasPrefix(path, "/reg/") {
			code, body = http.StatusNotFound, ""
		}
		if path == "/query" {
			a.public <- r.URL.Query().Get("q")
			var data []string
			for _, item := range a.found {
				id, version, _ := strings.Cut(item, " ")
				data = append(data, `{"id":"`+id+`","version":"`+version+`"}`)
			}
			body = `{"data":[` + strings.Join(data, ",") + `]}`
		}
	}
	return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// azureSearchApp opens a search in a project whose only source is the feed,
// with the package source mapping given.
func azureSearchApp(t *testing.T, a *azureTransport, mapping string) *App {
	t.Helper()
	isolateNuGetUser(t)
	a.public = make(chan string, 8)
	before := http.DefaultTransport
	http.DefaultTransport = a
	t.Cleanup(func() { http.DefaultTransport = before })
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/>`+
		`<add key="corp" value="https://pkgs.dev.azure.com/acme/_packaging/corp/nuget/v3/index.json"/></packageSources>`+mapping+`</configuration>`)
	writeCLIProject(t, root, "App", `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`)
	m := loadTestApp(t, root, BuiltFlags{SortBy: "name:asc", NoUpdateCheck: true})
	m.openSearch()
	m.search.ecoProjects, m.search.eco = m.eco.projects, ecosystem.NuGet
	return m
}

// What nuget.org finds for an Azure feed shows at once, a spinner in place
// of its version, until the feed says which version it serves. A package
// the feed does not have leaves the list, and the cursor goes to the next.
func TestSearchWaitsForTheAzureFeedsVersions(t *testing.T) {
	a := &azureTransport{
		found:    []string{"Widget.Json 3.0.0", "Widget.Blocked 7.0.0", "Widget.Xml 4.0.0"},
		versions: map[string]string{"widget.json": "2.9.0", "widget.xml": "4.0.0"},
		serve:    make(chan struct{}),
	}
	m := azureSearchApp(t, a, "")
	m.search.lastQuery = "widget"
	msg := nextSearchReport(t, m, m.search.doSearchCmd("widget"))
	for len(m.search.ecoResults) == 0 {
		msg = nextSearchReport(t, m, msg.next)
	}
	frame := text.Strip(m.search.Render())
	spinner := text.Strip(m.ctx.Spinner.View())
	for _, name := range []string{"Widget.Json", "Widget.Blocked", "Widget.Xml"} {
		if !slices.ContainsFunc(strings.Split(frame, "\n"), func(line string) bool {
			return strings.Contains(line, name) && strings.Contains(line, spinner)
		}) {
			t.Errorf("%s does not wait with a spinner:\n%s", name, frame)
		}
	}
	if strings.Contains(frame, "3.0.0") || !strings.Contains(frame, "Still searching corp...") {
		t.Errorf("frame before the feed answered:\n%s", frame)
	}
	m.search.HandleKey(ui.KeyPress(ui.Key{Code: ui.KeyDown}))

	close(a.serve)
	for msg.next != nil {
		msg = nextSearchReport(t, m, msg.next)
	}
	if got := searchNames(m); !slices.Equal(got, []string{"Widget.Json", "Widget.Xml"}) {
		t.Fatalf("results %q", got)
	}
	if got := m.search.ecoResults[m.search.cursor].Name; got != "Widget.Xml" {
		t.Errorf("the cursor went to %s", got)
	}
	frame = text.Strip(m.search.Render())
	if !strings.Contains(frame, "2.9.0") || strings.Contains(frame, "3.0.0") || strings.Contains(frame, "Still searching") {
		t.Errorf("frame after the feed answered:\n%s", frame)
	}
}

// A query the mapping names, "Acme.Secret" under Acme.*, is not sent to the
// feed's public upstream; others are.
func TestAzureSearchKeepsAMappedQueryFromTheUpstream(t *testing.T) {
	a := &azureTransport{versions: map[string]string{"acme.secret": "1.0.0"}, serve: make(chan struct{})}
	close(a.serve)
	m := azureSearchApp(t, a, `<packageSourceMapping><packageSource key="corp"><package pattern="*"/><package pattern="Acme.*"/></packageSource></packageSourceMapping>`)
	search := func(query string) {
		m.search.lastQuery = query
		msg := nextSearchReport(t, m, m.search.doSearchCmd(query))
		for msg.next != nil {
			msg = nextSearchReport(t, m, msg.next)
		}
	}
	search("Acme.Secret")
	if got := searchNames(m); !slices.Equal(got, []string{"Acme.Secret"}) || len(a.public) != 0 {
		t.Errorf("results %q; nuget.org heard %d queries", got, len(a.public))
	}
	search("widget")
	if len(a.public) != 1 {
		t.Errorf("nuget.org heard %d queries for widget", len(a.public))
	}
}
