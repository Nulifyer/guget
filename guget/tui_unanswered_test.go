package main

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/model"
	ui "github.com/nulifyer/guget/internal/ui"
	"github.com/nulifyer/guget/internal/ui/text"
)

// halfDown answers for mirror.example, which has Acme.Core and Acme.Json
// up to 2.0.0, while corp.example refuses connections until up is set.
type halfDown struct{ up *bool }

func (h halfDown) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host == "corp.example" && !*h.up {
		return nil, errors.New("dial tcp 192.0.2.1:443: connect: connection refused")
	}
	body, code := "", http.StatusOK
	switch path := r.URL.Path; {
	case path == "/index.json":
		body = `{"version":"3.0.0","resources":[{"@id":"https://` + r.URL.Host + `/reg/","@type":"RegistrationsBaseUrl/3.6.0"}]}`
	case path == "/reg/acme.core/index.json", path == "/reg/acme.json/index.json":
		id := map[bool]string{true: "Acme.Core", false: "Acme.Json"}[strings.Contains(path, "core")]
		body = `{"items":[{"items":[{"catalogEntry":{"id":"` + id + `","version":"1.0.0"}},{"catalogEntry":{"id":"` + id + `","version":"2.0.0"}}]}]}`
	default:
		code = http.StatusNotFound
	}
	return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// halfDownApp has one project on Acme.Core 1.0.0 and Acme.Json 2.0.0, with
// the sources corp, which does not answer, and mirror, which does.
func halfDownApp(t *testing.T) (g *goldenApp, project string, up *bool) {
	t.Helper()
	isolateNuGetUser(t)
	before := http.DefaultTransport
	up = new(bool)
	http.DefaultTransport = halfDown{up}
	feed.ForgetServiceIndexes()
	t.Cleanup(func() { http.DefaultTransport = before; feed.ForgetServiceIndexes() })
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="corp" value="https://corp.example/index.json"/><add key="mirror" value="https://mirror.example/index.json"/></packageSources></configuration>`)
	project = writeCLIProject(t, root, "App", `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="Acme.Core" Version="1.0.0"/><PackageReference Include="Acme.Json" Version="2.0.0"/></ItemGroup></Project>`)
	g = newGoldenAppWith(t, root, 140, 40, nil, BuiltFlags{SortBy: "name:asc", NoUpdateCheck: true})
	return g, project, up
}

// A source that fails while another answers shows on the packages it may
// have newer versions of, on the status row, and in the log as an error.
func TestUnansweredSourceShows(t *testing.T) {
	g, _, _ := halfDownApp(t)
	m := g.m
	m.selectPackageByName("Acme.Json")
	row := selectedRow(m)
	if got := row.eco.Status(); got != model.StatusUnchecked {
		t.Errorf("a package that may lack newer versions has status %v", got)
	}
	frame := text.Strip(m.Render().Content)
	for _, want := range []string{"? corp did not answer", "newer versions may be missing"} {
		if !strings.Contains(frame, want) {
			t.Errorf("no %q in:\n%s", want, frame)
		}
	}
	var errs []string
	for _, f := range sourceFailures(m.eco.projects, m.ecosystemName) {
		if f.failed {
			errs = append(errs, f.line)
		}
	}
	if len(errs) != 1 || !strings.HasPrefix(errs[0], "NuGet corp: ") || !strings.Contains(errs[0], "2 packages may lack newer versions") || !strings.Contains(errs[0], "refused the connection") {
		t.Errorf("errors in the log: %q", errs)
	}
	m.eco.lastUnanswered, m.ctx.StatusLine = nil, ""
	m.reportUnanswered(false)
	if want := "✗ corp did not answer: 2 packages may lack newer versions; ctrl+r retries"; !strings.Contains(m.ctx.StatusLine, want) {
		t.Errorf("status row %q", m.ctx.StatusLine)
	}
	// The same failure after a reload nobody asked for is not news.
	m.ctx.StatusLine = ""
	m.reportUnanswered(false)
	if m.ctx.StatusLine != "" {
		t.Errorf("reported twice: %q", m.ctx.StatusLine)
	}
	// u does not call it up to date.
	afterSettle(m, m.updateEcoPackage(row, scopeSelected))
	if want := "Acme.Json may not be up to date: corp did not answer"; !strings.Contains(m.ctx.StatusLine, want) {
		t.Errorf("u says %q", m.ctx.StatusLine)
	}
	executeActionCmd(t, m, m.openEcoVersions(row))
	if frame := text.Strip(m.ecoPicker.Render()); !strings.Contains(frame, "? corp did not answer") {
		t.Errorf("the picker does not say it:\n%s", frame)
	}
}

// u asks before it writes a version chosen without corp's, with Cancel
// focused; Ctrl+U leaves the package alone and counts it.
func TestUnansweredSourceAsksBeforeAnUpdate(t *testing.T) {
	g, project, _ := halfDownApp(t)
	m := g.m
	m.selectPackageByName("Acme.Core")
	before, _ := os.ReadFile(project)
	afterSettle(m, m.updateEcoPackage(selectedRow(m), scopeSelected))
	if !m.confirmUpdate.active || m.confirmUpdate.focus != 0 {
		t.Fatalf("no question with Cancel focused; status %q", m.ctx.StatusLine)
	}
	frame := text.Strip(m.Render().Content)
	for _, want := range []string{"corp did not answer", "Newer versions of Acme.Core may be", "▸ Cancel ◂  [ Update ]"} {
		if !strings.Contains(frame, want) {
			t.Errorf("no %q in:\n%s", want, frame)
		}
	}
	m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEnter}))
	if after, _ := os.ReadFile(project); string(after) != string(before) || m.confirmUpdate.active {
		t.Fatal("Cancel wrote the project")
	}
	plan := m.planShownUpdate()
	if len(plan.rows) != 0 || plan.unanswered != 1 || plan.skippedText() != "1 not fully checked" {
		t.Errorf("ctrl+u plans %d rows, skips %q", len(plan.rows), plan.skippedText())
	}
	afterSettle(m, m.updateEcoPackage(selectedRow(m), scopeSelected))
	m.confirmUpdate.focus = 1
	executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEnter})))
	if after, _ := os.ReadFile(project); !strings.Contains(string(after), `"Acme.Core" Version="2.0.0"`) {
		t.Errorf("Update did not write 2.0.0:\n%s", after)
	}
}

// Ctrl+R asks the source again, and the warning goes once it answers.
func TestUnansweredSourceClearsOnRetry(t *testing.T) {
	g, _, up := halfDownApp(t)
	m := g.m
	m.selectPackageByName("Acme.Json")
	if len(selectedRow(m).eco.Unanswered) != 1 {
		t.Fatal("corp answered")
	}
	*up = true
	g.handle(ui.KeyPress(ui.Key{Code: 'r', Mod: ui.ModCtrl}))
	g.pumpUntil("the retry", 10*time.Second, func() bool {
		m.selectPackageByName("Acme.Json")
		row := selectedRow(m)
		return row.eco != nil && len(row.eco.Unanswered) == 0 && row.eco.Status() == model.StatusCurrent
	})
}
