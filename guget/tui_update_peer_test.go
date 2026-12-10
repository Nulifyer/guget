package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
	ui "github.com/nulifyer/guget/internal/ui"
)

// An npm version whose exact peer the project's range cannot reach waits
// for that package (vue #14430: @vitest/coverage-v8 4.0.18 asks for vitest
// 4.0.18): the row is [deps], u refuses and names the package, and Ctrl+U
// moves vitest first and then coverage-v8.
func TestNpmPeerWaitsForItsPackage(t *testing.T) {
	docs := map[string]string{
		"vitest":              `{"name":"vitest","dist-tags":{"latest":"4.0.18"},"versions":{"3.2.4":{},"4.0.18":{}}}`,
		"@vitest/coverage-v8": `{"name":"@vitest/coverage-v8","dist-tags":{"latest":"4.0.18"},"versions":{"3.2.4":{"peerDependencies":{"vitest":"3.2.4"}},"4.0.18":{"peerDependencies":{"vitest":"4.0.18"}}}}`,
	}
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			io.WriteString(w, `{}`)
			return
		}
		name := strings.NewReplacer("%2f", "/", "%2F", "/").Replace(strings.TrimPrefix(r.URL.Path, "/"))
		if doc, ok := docs[name]; ok {
			io.WriteString(w, doc)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(registry.Close)

	m, _, project := newActionTestApp(t, "")
	root := filepath.Dir(project)
	manifest := filepath.Join(root, "web", "package.json")
	mustWriteFile(t, manifest, `{"name":"web","devDependencies":{"@vitest/coverage-v8":"^3.2.4","vitest":"^3.2.4"}}`)
	env := map[string]string{"npm_config_registry": registry.URL}
	adapter := npm.New(npm.Options{Home: t.TempDir(), Env: func(k string) string { return env[k] }, OSV: osv.New(osv.Options{API: "http://127.0.0.1:1"})})
	projects, warnings := adapter.Load(root, []string{manifest})
	if len(projects) != 1 || len(warnings) != 0 {
		t.Fatalf("load: %d projects, %q", len(projects), warnings)
	}
	assessments := ecosystem.AssessAll(context.Background(), adapter, projects)
	m.send = nil
	m.eco.projects = arrangeEcoProjects([]*ecoProject{{adapter: adapter, project: projects[0], assessments: assessments[0]}})
	m.selectProjectByKey("")
	m.rebuildPackageRows()
	m.focus = focusPackages

	row := rowNamed(t, m, "@vitest/coverage-v8")
	blockers := m.packages.rows[row].eco.Blockers
	if len(blockers) != 1 || blockers[0].Name != "vitest" || blockers[0].Minimum != "4.0.18" || blockers[0].Requested != "^3.2.4" {
		t.Fatalf("blockers %+v", blockers)
	}
	m.packages.cursor = row
	if effect := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'})); effect != nil {
		t.Fatal("u moved coverage-v8 past its peer")
	}
	if want := "Update vitest first: ^3.2.4 -> 4.0.18 (package.json)"; !strings.Contains(m.ctx.StatusLine, want) {
		t.Fatalf("status %q, want %q", m.ctx.StatusLine, want)
	}

	m.HandleEvent(ctrl('u'))
	if !m.confirmShown.active || len(m.confirmShown.plan.rows) != 2 {
		t.Fatalf("ctrl+u plan: %q", m.ctx.StatusLine)
	}
	executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'})))
	web := readFile(t, manifest)
	for _, want := range []string{`"@vitest/coverage-v8":"^4.0.18"`, `"vitest":"^4.0.18"`} {
		if !strings.Contains(web, want) {
			t.Errorf("package.json lacks %s:\n%s", want, web)
		}
	}
	if !strings.HasPrefix(m.ctx.StatusLine, "✓ Updated 2 packages") {
		t.Fatalf("status %q", m.ctx.StatusLine)
	}
	var history string
	for _, entry := range m.ctx.Log {
		if entry.action != nil {
			history += entry.action.View().Text(m.historyFormat(), 0)
		}
	}
	if !strings.Contains(history, "Saved web/package.json: vitest, @vitest/coverage-v8") {
		t.Fatalf("vitest did not move first:\n%s", history)
	}
}
