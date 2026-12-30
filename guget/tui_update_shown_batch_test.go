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

	"github.com/nulifyer/guget/internal/ecosystem"
	ui "github.com/nulifyer/guget/internal/ui"
)

// batchWorkspace is two npm projects, web and api, each with a
// package-lock.json. web declares alpha and beta at ^1.0.0 and carrot at
// exactly 1.0.0; api declares delta and gamma at ^1.0.0 and echo at 1.0.0.
// Each is locked at 1.0.0 and the registry's latest is 1.3.0, so Ctrl+U
// edits the exact versions in package.json and leaves the ranges' moves
// (npm update) for r. A recording npm is on PATH; it returns the app, on
// All Projects, and the recording.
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

// pressShown presses Ctrl+U and confirms it.
func (g *goldenApp) pressShown() {
	g.t.Helper()
	g.run(afterSettle(g.m, g.m.HandleEvent(ctrl('u'))))
	if !g.m.confirmShown.active || len(g.m.confirmShown.plan.rows) != 6 {
		g.t.Fatalf("ctrl+u plan %d rows: %q", len(g.m.confirmShown.plan.rows), g.m.ctx.StatusLine)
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

// Ctrl+U over two npm projects writes each project's exact versions in
// one transaction and runs no tool: the moves inside the ranges wait, and
// the summary counts them and the lockfiles behind. R then runs npm once
// per project, one npm update naming every package that moves there,
// which also installs. Each reloads once.
func TestCtrlURunsNoToolAndRMovesEachProjectInOneRun(t *testing.T) {
	g, calls := batchWorkspace(t)
	reloads := g.m.workspaceGeneration
	g.pressShown()
	g.pumpUntil("the run", 15*time.Second, func() bool { return g.m.shown == nil })
	g.settle()

	if runs := runsIn(t, calls); len(runs) > 0 {
		t.Fatalf("ctrl+u ran:\n%s", strings.Join(runs, "\n"))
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
	if status := untimed(g.m.ctx.StatusLine); status != "✓ Updated 6 packages (npm 6) · 4 wait for r · 2 lockfiles behind; r restores" {
		t.Errorf("status %q", status)
	}
	if len(g.m.eco.moves) != 4 {
		t.Errorf("moves = %+v", g.m.eco.moves)
	}
	logged := g.logged()
	for _, want := range []string{"ctrl+u", "update 6 packages", "Saved web/package.json: carrot", "Saved api/package.json: echo", "Nothing ran yet"} {
		if !strings.Contains(logged, want) {
			t.Errorf("the log lacks %q:\n%s", want, logged)
		}
	}

	reloads = g.m.workspaceGeneration
	g.handleKey("R")
	g.pumpUntil("the restore", 15*time.Second, func() bool { return g.m.refreshJob == nil && !g.m.ctx.Reloading })
	g.settle()
	want := []string{"api: npm update delta gamma --no-save --no-audit --no-fund", "web: npm update alpha beta --no-save --no-audit --no-fund"}
	if runs := runsIn(t, calls); strings.Join(runs, "\n") != strings.Join(want, "\n") {
		t.Fatalf("R ran:\n%s\nwant:\n%s", strings.Join(runs, "\n"), strings.Join(want, "\n"))
	}
	if len(g.m.eco.moves) != 0 {
		t.Errorf("moves left after R: %+v", g.m.eco.moves)
	}
	if got := g.m.workspaceGeneration - reloads; got != 1 {
		t.Errorf("R: %d reloads, want 1", got)
	}
}

// A restore that fails in one project still restores the other; the
// failed project's moves still wait, and the other's are made.
func TestRGoesOnPastAFailedProjectAndKeepsItsMoves(t *testing.T) {
	g, calls := batchWorkspace(t)
	g.pressShown()
	g.pumpUntil("the run", 15*time.Second, func() bool { return g.m.shown == nil })
	g.settle()
	t.Setenv("GUGET_FAKE_TOOL_FAIL", "web")
	g.handleKey("R")
	g.pumpUntil("the restore", 15*time.Second, func() bool { return g.m.refreshJob == nil && !g.m.ctx.Reloading })
	g.settle()

	if runs := runsIn(t, calls); len(runs) != 2 || !strings.HasPrefix(runs[0], "api: npm update delta gamma") || !strings.HasPrefix(runs[1], "web: npm update alpha beta") {
		t.Fatalf("npm ran %q", runs)
	}
	var left []string
	for _, move := range g.m.eco.moves {
		left = append(left, move.name)
	}
	if strings.Join(left, " ") != "alpha beta" {
		t.Errorf("moves left %q, want web's", left)
	}
	if !g.m.ctx.StatusIsErr {
		t.Errorf("status %q", g.m.ctx.StatusLine)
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
	afterSettle(m, m.HandleEvent(ctrl('u')))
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

// Two Go modules that need different versions of a third, which has an
// update of its own, edit one line of go.mod: one Ctrl+U writes them all,
// the third at the highest, and go.sum with them.
func TestCtrlUWritesOverlappingGoUpdatesInOnePress(t *testing.T) {
	isolateEcosystemHome(t)
	const head = "\n\ngo 1.22\n"
	serveGoModules(t, map[string]string{
		"a@v1.0.0": "module example.com/a" + head + "\nrequire example.com/s v1.0.0\n",
		"a@v1.1.0": "module example.com/a" + head + "\nrequire example.com/s v1.2.0\n",
		"c@v1.0.0": "module example.com/c" + head + "\nrequire example.com/s v1.0.0\n",
		"c@v1.1.0": "module example.com/c" + head + "\nrequire example.com/s v1.1.0\n",
		"s@v1.0.0": "module example.com/s" + head,
		"s@v1.1.0": "module example.com/s" + head,
		"s@v1.2.0": "module example.com/s" + head,
		"s@v1.3.0": "module example.com/s" + head,
	}, map[string]string{"a": "v1.1.0", "c": "v1.1.0", "s": "v1.3.0"})
	root := t.TempDir()
	goMod := filepath.Join(root, "go.mod")
	const declared = "module example.com/app\n\ngo 1.22\n\nrequire (\n\texample.com/a %s\n\texample.com/c %s\n)\n\nrequire example.com/s %s // indirect\n"
	mustWriteFile(t, goMod, fmt.Sprintf(declared, "v1.0.0", "v1.0.0", "v1.0.0"))
	mustWriteFile(t, filepath.Join(root, "go.sum"), "")
	mustWriteFile(t, filepath.Join(root, "main.go"), "package main\n\nimport (\n\t_ \"example.com/a\"\n\t_ \"example.com/c\"\n)\n\nfunc main() {}\n")
	g := newGoldenApp(t, root, 140, 40)
	captureAppLog(t, g)
	g.selectProject("All Projects")
	g.m.focus = focusPackages
	g.run(afterSettle(g.m, g.m.HandleEvent(ctrl('u'))))
	if !g.m.confirmShown.active || len(g.m.confirmShown.plan.rows) != 3 {
		t.Fatalf("ctrl+u plan %d rows: %q", len(g.m.confirmShown.plan.rows), g.m.ctx.StatusLine)
	}
	g.handle(ui.KeyPress(ui.Key{Code: 'y'}))
	g.pumpUntil("the run", 15*time.Second, func() bool { return g.m.shown == nil })
	g.settle()

	if got, want := readFile(t, goMod), fmt.Sprintf(declared, "v1.1.0", "v1.1.0", "v1.3.0"); got != want {
		t.Errorf("go.mod:\n%s\nwant:\n%s", got, want)
	}
	if sum := readFile(t, filepath.Join(root, "go.sum")); !strings.Contains(sum, "example.com/s v1.3.0 h1:") {
		t.Errorf("go.sum:\n%s", sum)
	}
	if status := untimed(g.m.ctx.StatusLine); !strings.HasPrefix(status, "✓ Updated 3 packages (Go 3)") {
		t.Errorf("status %q", status)
	}
}

// A package saved in one project and not in another counts as updated, and
// is named as failed.
func TestCtrlUNamesAPackageSavedInSomeProjectsOnly(t *testing.T) {
	root := pairWorkspace(t)
	readOnlyFolder(t, filepath.Join(root, "two"))
	g := newGoldenApp(t, root, 200, 40)
	captureAppLog(t, g)
	g.selectProject("All Projects")
	g.m.focus = focusPackages
	g.run(afterSettle(g.m, g.m.HandleEvent(ctrl('u'))))
	g.handle(ui.KeyPress(ui.Key{Code: 'y'}))
	g.pumpUntil("the run", hangLimit, func() bool { return g.m.shown == nil })
	g.settle()
	if got := readFile(t, filepath.Join(root, "one", "package.json")); !strings.Contains(got, `"alpha": "^2.0.0", "beta": "^2.0.0"`) {
		t.Errorf("one/package.json:\n%s", got)
	}
	if status := untimed(g.m.ctx.StatusLine); !strings.HasPrefix(status, "✗ Updated 2 of 3 packages") || !strings.Contains(status, "2 failed") {
		t.Errorf("status %q", status)
	}
}

// A package's waiting moves go only where its edit was saved: a project
// whose write failed keeps its own.
func TestCtrlUKeepsTheWaitingMovesOfAFailedWrite(t *testing.T) {
	root := pairWorkspace(t)
	readOnlyFolder(t, filepath.Join(root, "two"))
	g := newGoldenApp(t, root, 200, 40)
	g.selectProject("All Projects")
	g.m.focus = focusPackages
	for _, dir := range []string{"one", "two"} {
		g.m.eco.moves = g.m.eco.moves.add(pendingMove{eco: ecosystem.NPM, name: "alpha", version: "1.0.1",
			lockfile: filepath.Join(root, dir, "package-lock.json"), manifests: []string{filepath.Join(root, dir, "package.json")}})
	}
	g.run(afterSettle(g.m, g.m.HandleEvent(ctrl('u'))))
	g.handle(ui.KeyPress(ui.Key{Code: 'y'}))
	g.pumpUntil("the run", hangLimit, func() bool { return g.m.shown == nil })
	g.settle()
	if moves := g.m.eco.moves; len(moves) != 1 || moves[0].manifests[0] != filepath.Join(root, "two", "package.json") {
		t.Errorf("status %q, moves %+v, want two's", g.m.ctx.StatusLine, moves)
	}
}
