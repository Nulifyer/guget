package main

import (
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	ui "github.com/nulifyer/guget/internal/ui"
	"github.com/nulifyer/guget/internal/ui/text"
)

// laggingFeed answers for an Azure DevOps feed and its upstream, nuget.org,
// which has had Widget.Linq 2.0.0-rc.7 for a while.
type laggingFeed struct{}

func (laggingFeed) RoundTrip(r *http.Request) (*http.Response, error) {
	registration := func(versions ...string) string {
		var leaves []string
		for i, v := range versions {
			published := time.Now().Add(-time.Duration(len(versions)-i) * 48 * time.Hour).UTC().Format(time.RFC3339)
			leaves = append(leaves, fmt.Sprintf(`{"catalogEntry":{"id":"Widget.Linq","version":%q,"published":%q}}`, v, published))
		}
		return `{"items":[{"items":[` + strings.Join(leaves, ",") + `]}]}`
	}
	index := func(host string) string {
		return `{"version":"3.0.0","resources":[{"@id":"https://` + host + `/reg/","@type":"RegistrationsBaseUrl/3.6.0"}]}`
	}
	body := ""
	switch url := r.URL.Host + r.URL.Path; {
	case url == "pkgs.dev.azure.com/acme/_packaging/corp/nuget/v3/index.json", url == "api.nuget.org/v3/index.json":
		body = index(r.URL.Host)
	case url == "pkgs.dev.azure.com/reg/widget.linq/index.json":
		body = registration("1.0.0", "2.0.0-rc.5", "2.0.0-rc.6")
	case url == "api.nuget.org/reg/widget.linq/index.json":
		body = registration("1.0.0", "2.0.0-rc.5", "2.0.0-rc.6", "2.0.0-rc.7")
	case strings.HasSuffix(url, "/packages"):
		body = `{"value":[]}`
		if r.URL.Query().Get("$skip") == "0" {
			body = `{"value":[{"name":"Widget.Linq","versions":[{"version":"2.0.0-rc.6","directUpstreamSourceId":"gallery"}]}]}`
		}
	case r.URL.Host == "feeds.dev.azure.com":
		body = `{"upstreamSources":[{"id":"gallery","protocol":"nuget","location":"https://api.nuget.org/v3/index.json","upstreamSourceType":"public"}]}`
	}
	code := http.StatusOK
	if body == "" {
		code = http.StatusNotFound
	}
	return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// laggingApp has one project on Widget.Linq at version, from the feed.
func laggingApp(t *testing.T, version string) *App {
	t.Helper()
	isolateNuGetUser(t)
	before := http.DefaultTransport
	http.DefaultTransport = laggingFeed{}
	feed.ForgetServiceIndexes()
	t.Cleanup(func() { http.DefaultTransport = before; feed.ForgetServiceIndexes() })
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="corp" value="https://pkgs.dev.azure.com/acme/_packaging/corp/nuget/v3/index.json"/></packageSources></configuration>`)
	writeCLIProject(t, root, "App", `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="Widget.Linq" Version="`+version+`"/></ItemGroup></Project>`)
	m := loadTestApp(t, root, BuiltFlags{SortBy: "name:asc", NoUpdateCheck: true})
	m.selectPackageByName("Widget.Linq")
	return m
}

// A version the feed has yet to pick up from nuget.org shows in the detail
// panel, and no update goes to it.
func TestDetailShowsAVersionTheFeedDoesNotServeYet(t *testing.T) {
	m := laggingApp(t, "2.0.0-rc.5")
	e := selectedRow(m).eco
	if e.Update != "2.0.0-rc.6" || e.Stable != "" {
		t.Errorf("u writes %q, a %q; want rc.6, which the feed serves", e.Update, e.Stable)
	}
	detail := text.Strip(m.Render().Content)
	for _, want := range []string{"2.0.0-rc.7 on nuget.org", "not on corp yet · published 2 days ago"} {
		if !strings.Contains(detail, want) {
			t.Errorf("no %q in:\n%s", want, detail)
		}
	}
	// A project that stays on stable versions hears nothing of it.
	if u := selectedRow(laggingApp(t, "1.0.0")).eco.Unserved; u.Version != "" {
		t.Errorf("a stable reference is told of %s", u.Version)
	}
}

// The version picker lists it where it sorts, and the cursor cannot reach
// it.
func TestPickerListsAVersionTheFeedDoesNotServeYet(t *testing.T) {
	m := laggingApp(t, "2.0.0-rc.5")
	executeActionCmd(t, m, m.openEcoVersions(selectedRow(m)))
	s := &m.ecoPicker
	if !s.active {
		t.Fatalf("no picker: %s", m.ctx.StatusLine)
	}
	frame := text.Strip(s.Render())
	unserved, served := strings.Index(frame, "2.0.0-rc.7  nuget.org only"), strings.Index(frame, "2.0.0-rc.6")
	if unserved < 0 || served < unserved {
		t.Fatalf("rc.7 is not listed above rc.6:\n%s", frame)
	}
	for _, key := range []rune{'g', 'k', 'k'} {
		s.HandleKey(ui.KeyPress(ui.Key{Code: key, Text: string(key)}))
	}
	if got := s.info.Versions[s.cursor].Version; got != "2.0.0-rc.6" {
		t.Errorf("the top of the list selects %s", got)
	}
	if frame := text.Strip(s.Render()); !strings.Contains(frame, glyph("▶")+" 2.0.0-rc.6") {
		t.Errorf("the cursor is not on rc.6:\n%s", frame)
	}
	// A click lands on the version drawn under it, past the row that
	// cannot be chosen.
	lines := strings.Split(text.Strip(s.Render()), "\n")
	clicked := 0
	for _, region := range s.MouseRegions() {
		if region.click == nil || region.rect.y >= len(lines) || region.rect.y < 0 {
			continue
		}
		line := lines[region.rect.y]
		if strings.Contains(line, "nuget.org only") {
			t.Errorf("the unserved row can be clicked: %s", line)
		}
		if !strings.Contains(line, " days ago") {
			continue
		}
		region.click(ui.MouseClick(ui.Mouse{Button: ui.MouseLeft}))
		if got := s.info.Versions[s.cursor].Version; !strings.Contains(line, got) {
			t.Errorf("a click on %q selects %s", strings.TrimSpace(line), got)
		}
		clicked++
	}
	if clicked != 3 {
		t.Errorf("%d versions can be clicked, want 3", clicked)
	}
}
