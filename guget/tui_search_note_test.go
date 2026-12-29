package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/gomod"
	ui "github.com/nulifyer/guget/internal/ui"
	"github.com/nulifyer/guget/internal/ui/text"
)

// The TUI's search says, under its results, where a Go search's versions
// come from when that is not GOPROXY's first entry, as the CLI's does.
func TestGoSearchSaysWhereItsVersionsComeFrom(t *testing.T) {
	const note = "versions from pkg.go.dev, not GOPROXY (127.0.0.1:"
	for _, tc := range []struct{ name, items, body string }{
		{"results", `{"packagePath":"example.com/yaml","modulePath":"example.com/yaml","version":"v1.2.0"}`, "example.com/yaml"},
		{"none", "", "No results found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			serveIndirect(t)
			site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				io.WriteString(w, `{"items":[`+tc.items+`]}`)
			}))
			t.Cleanup(site.Close)
			root := t.TempDir()
			writeGoApp(t, root, goModAt("v1.0.0", "v1.0.0"))
			g := newGoldenApp(t, root, 140, 40)
			g.selectProject("example.com/app")
			t.Setenv("GOSUMDB", "sum.golang.org") // a query may reach pkg.go.dev
			g.m.selectedEco().adapter = gomod.New(gomod.Options{PkgSite: site.URL})
			g.m.openSearch()
			g.m.search.eco, g.m.search.ecoProjects = ecosystem.Go, g.m.searchProjects(ecosystem.Go)
			g.m.search.lastQuery = "yaml"
			msg := nextSearchReport(t, g.m, g.m.search.doSearchCmd("yaml"))
			for msg.next != nil {
				msg = nextSearchReport(t, g.m, msg.next)
			}
			frame := text.Strip(g.m.search.Render())
			at, body := strings.Index(frame, note), strings.Index(frame, tc.body)
			if body < 0 || at < body {
				t.Fatalf("no %q under %q:\n%s", note, tc.body, frame)
			}
			// The note is the last query's.
			g.m.search.handleInput(ui.KeyPress(ui.Key{Code: 'x', Text: "x"}))
			if frame := text.Strip(g.m.search.Render()); strings.Contains(frame, note) {
				t.Errorf("a new query keeps the note:\n%s", frame)
			}
		})
	}
}
