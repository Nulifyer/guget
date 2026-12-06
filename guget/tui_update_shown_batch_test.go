package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	ui "github.com/nulifyer/guget/internal/ui"
)

// batchWorkspace is two npm projects, web and api, each with a
// package-lock.json. web declares alpha and beta at ^1.0.0 and carrot at
// exactly 1.0.0; api declares delta and gamma at ^1.0.0 and echo at 1.0.0.
// Each is locked at 1.0.0 and the registry's latest is 1.3.0, so Ctrl+A
// moves the ranges in the lockfile (npm update) and edits the exact
// versions in package.json. Ctrl+U runs the same batch; Ctrl+A is the key
// that moves an npm exact version. A recording npm is on PATH; it returns the
// app, on All Projects, and the recording.
func batchWorkspace(t *testing.T) (*goldenApp, string) {
	t.Helper()
	isolateEcosystemHome(t)
	names := []string{"alpha", "beta", "carrot", "delta", "echo", "gamma"}
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			io.Copy(io.Discard, r.Body)
			io.WriteString(w, `{}`)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/")
		for _, known := range names {
			if name == known {
				fmt.Fprintf(w, `{"name":%q,"dist-tags":{"latest":"1.3.0"},"versions":{"1.0.0":{},"1.3.0":{}}}`, name)
				return
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(registry.Close)
	t.Setenv("npm_config_registry", registry.URL+"/")
	root := filepath.Join(t.TempDir(), "batch")
	project := func(dir, ranged1, ranged2, exact string) {
		deps := fmt.Sprintf(`{%q: "^1.0.0", %q: "^1.0.0", %q: "1.0.0"}`, ranged1, ranged2, exact)
		mustWriteFile(t, filepath.Join(root, dir, "package.json"), fmt.Sprintf("{\n  \"name\": %q,\n  \"dependencies\": %s\n}\n", dir, deps))
		var locked []string
		for _, name := range []string{ranged1, ranged2, exact} {
			locked = append(locked, fmt.Sprintf(`"node_modules/%s": {"version": "1.0.0", "resolved": "%s/%s/-/%s-1.0.0.tgz"}`, name, registry.URL, name, name))
		}
		mustWriteFile(t, filepath.Join(root, dir, "package-lock.json"), fmt.Sprintf(`{"name": %q, "lockfileVersion": 3, "requires": true, "packages": {"": {"name": %q, "dependencies": %s}, %s}}`,
			dir, dir, deps, strings.Join(locked, ", ")))
	}
	project("web", "alpha", "beta", "carrot")
	project("api", "delta", "gamma", "echo")
	calls := filepath.Join(t.TempDir(), "calls")
	installFakeTool(t, "npm", "record")
	t.Setenv("GUGET_FAKE_TOOL_LOG", calls)
	g := newGoldenApp(t, root, 140, 40)
	captureAppLog(t, g)
	g.selectProject("All Projects")
	g.m.focus = focusPackages
	return g, calls
}

// pressShown presses Ctrl+A and confirms it.
func (g *goldenApp) pressShown() {
	g.t.Helper()
	g.handle(ctrl('a'))
	if !g.m.confirmShown.active || len(g.m.confirmShown.plan.rows) != 6 {
		g.t.Fatalf("ctrl+a plan %d rows: %q", len(g.m.confirmShown.plan.rows), g.m.ctx.StatusLine)
	}
	g.handle(ui.KeyPress(ui.Key{Code: 'y'}))
}

// runsIn are the recorded runs, each "folder: command".
func runsIn(t *testing.T, calls string) []string {
	t.Helper()
	var out []string
	for _, line := range recordedCalls(t, calls) {
		dir, command, _ := strings.Cut(line, "\t")
		out = append(out, filepath.Base(dir)+": "+command)
	}
	return out
}

const batchTail = " --package-lock-only --ignore-scripts --no-save"

// refreshTail is the lockfile-only update after the manifest edits.
const refreshTail = "npm install --package-lock-only --ignore-scripts"

// Ctrl+A over two npm projects runs npm once per project, naming every
// package it moves there, writes each project's exact versions in one
// transaction, then updates each lockfile once for those edits, lockfile
// only, and reloads once at the end.
func TestCtrlABatchRunsOneToolRunPerProject(t *testing.T) {
	g, calls := batchWorkspace(t)
	reloads := g.m.workspaceGeneration
	g.pressShown()
	g.pumpUntil("the run", 15*time.Second, func() bool { return g.m.shown == nil })
	g.settle()

	runs := runsIn(t, calls)
	want := []string{"web: npm update alpha beta" + batchTail, "api: npm update delta gamma" + batchTail, "web: " + refreshTail, "api: " + refreshTail}
	if strings.Join(runs, "\n") != strings.Join(want, "\n") {
		t.Fatalf("npm ran:\n%s\nwant:\n%s", strings.Join(runs, "\n"), strings.Join(want, "\n"))
	}
	if got := g.m.workspaceGeneration - reloads; got != 1 {
		t.Errorf("%d reloads, want 1", got)
	}
	if web := readFile(t, filepath.Join(g.root, "web", "package.json")); !strings.Contains(web, `"carrot": "1.3.0"`) || !strings.Contains(web, `"alpha": "^1.0.0"`) {
		t.Errorf("web/package.json:\n%s", web)
	}
	if api := readFile(t, filepath.Join(g.root, "api", "package.json")); !strings.Contains(api, `"echo": "1.3.0"`) {
		t.Errorf("api/package.json:\n%s", api)
	}
	if status := g.m.ctx.StatusLine; !strings.HasPrefix(status, "✓ Updated 6 packages (npm 6)") || g.m.ctx.StatusIsErr {
		t.Errorf("status %q", status)
	}
	logged := g.logged()
	for _, want := range []string{"ctrl+a", "update 6 packages", "npm update alpha beta", "npm update delta gamma", "Saved web/package.json: carrot", "Saved api/package.json: echo"} {
		if !strings.Contains(logged, want) {
			t.Errorf("the log lacks %q:\n%s", want, logged)
		}
	}
}

// A failed run in the first project leaves the second to run; the summary
// names the packages that failed, the command, and the project. The
// lockfile update after web's edit fails too: carrot's edit stands, and
// the summary names the lockfile.
func TestCtrlABatchGoesOnPastAFailedProject(t *testing.T) {
	g, calls := batchWorkspace(t)
	t.Setenv("GUGET_FAKE_TOOL_FAIL", "web")
	reloads := g.m.workspaceGeneration
	g.pressShown()
	g.pumpUntil("the run", 15*time.Second, func() bool { return g.m.shown == nil })
	g.settle()

	if runs := runsIn(t, calls); len(runs) != 4 || !strings.HasPrefix(runs[1], "api: npm update delta gamma") || runs[3] != "api: "+refreshTail {
		t.Fatalf("npm ran %q", runs)
	}
	if got := g.m.workspaceGeneration - reloads; got != 1 {
		t.Errorf("%d reloads, want 1", got)
	}
	// The log keeps the whole summary.
	if logged := g.logged(); !strings.Contains(logged, "Updated 4 of 6 packages (npm 4)") || !strings.Contains(logged, "2 failed: alpha, beta (npm update failed in web/package-lock.json)") ||
		!strings.Contains(logged, "1 lockfile update failed: web/package-lock.json (npm install failed)") {
		t.Errorf("the log lacks the summary:\n%s", logged)
	}
	if status := g.m.ctx.StatusLine; !strings.HasPrefix(status, "✗ Updated 4 of 6 packages") || !g.m.ctx.StatusIsErr {
		t.Errorf("status %q", status)
	}
}

// Esc during the first run stops it and keeps the second from starting;
// the run reloads once and names the packages it did not update, and the
// lockfiles whose update after the edits never started.
func TestEscStopsTheCtrlABatch(t *testing.T) {
	g, calls := batchWorkspace(t)
	t.Setenv("GUGET_FAKE_TOOL_HANG", "web")
	reloads := g.m.workspaceGeneration
	g.pressShown()
	g.pumpUntil("the first run", 15*time.Second, func() bool { return len(recordedCalls(t, calls)) == 1 })
	footer := footerText(g.m)
	for _, want := range []string{"1/4", "npm update alpha beta", "ctrl+a 1/4 · alpha, beta"} {
		if !strings.Contains(footer, want) {
			t.Fatalf("the running line lacks %q:\n%s", want, footer)
		}
	}
	g.handleKey("esc")
	g.pumpUntil("the stop", 15*time.Second, func() bool { return g.m.shown == nil })
	g.settle()

	if runs := runsIn(t, calls); len(runs) != 1 {
		t.Fatalf("npm ran %q after the stop", runs)
	}
	if got := g.m.workspaceGeneration - reloads; got != 1 {
		t.Errorf("%d reloads, want 1", got)
	}
	status := g.m.ctx.StatusLine
	if !strings.HasPrefix(status, "■ Updated 2 of 6 packages (npm 2)") || !strings.Contains(status, "stopped: 4 not updated") || !strings.Contains(status, "stopped: 2 lockfiles not updated") {
		t.Errorf("status %q", status)
	}
	if logged := g.logged(); !strings.Contains(logged, "stopped: 4 not updated (alpha, beta, delta, gamma)") ||
		!strings.Contains(logged, "stopped: 2 lockfiles not updated (web/package-lock.json, api/package-lock.json)") {
		t.Errorf("the log lacks the stopped lockfiles:\n%s", logged)
	}
	// The exact versions were written before the runs.
	if web := readFile(t, filepath.Join(g.root, "web", "package.json")); !strings.Contains(web, `"carrot": "1.3.0"`) {
		t.Errorf("web/package.json:\n%s", web)
	}
}

// NuGet's packages batch too: the project's references are one
// transaction, and a package that needs another updated first goes along
// when the run moves that one far enough. Nothing restores; the hint says
// r does.
func TestCtrlUBatchWritesANuGetProjectOnce(t *testing.T) {
	packages := actionTestPackages()
	packages[0].versions[1].deps = map[string]string{"B": "[2.0.0, )"}
	m, messages, path := newActionTestAppFeed(t, repeatTestProject, packages)
	m.rebuildPackageRows()
	if a := m.packages.rows[1]; a.name != "A" || len(a.eco.Blockers) == 0 {
		t.Fatalf("A has no blocker: %+v", a.eco.Blockers)
	}
	m.HandleEvent(ctrl('u'))
	if !m.confirmShown.active || len(m.confirmShown.plan.rows) != 3 {
		t.Fatalf("ctrl+u plan: %q", m.ctx.StatusLine)
	}
	executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'})))
	finishActionReload(t, m, messages)
	executeActionCmd(t, m, m.settleShown())
	if versions := repeatTestVersions(t, path); versions["A"] != "2.0.0" || versions["B"] != "2.0.0" || versions["C"] != "2.0.0" {
		t.Fatalf("versions=%v", versions)
	}
	if status := m.ctx.StatusLine; !strings.HasPrefix(status, "✓ Updated 3 packages (NuGet 3)") || !strings.HasSuffix(status, "; r restores") {
		t.Fatalf("status %q", status)
	}
	if m.ctx.Restoring || m.restoreJob != nil {
		t.Fatal("the run restored")
	}
	var saved []string
	for _, entry := range m.ctx.Log {
		if entry.action != nil {
			for _, line := range strings.Split(entry.action.View().Text(m.historyFormat(), 0), "\n") {
				if strings.Contains(line, "Saved ") {
					saved = append(saved, strings.TrimSpace(line))
				}
			}
		}
	}
	if len(saved) != 1 || !strings.HasSuffix(saved[0], "App.csproj: B, A, C") {
		t.Fatalf("saves %q", saved)
	}
}
