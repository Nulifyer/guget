package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	ui "github.com/nulifyer/guget/internal/ui"
)

// r makes a project ready to build with the package manager's own install,
// scripts on, as the native tool runs it; u, a, and Ctrl+U bring the
// lockfile of the manifests they edit along at once, lockfile only. The
// tools are the recording fake on PATH: nothing real runs.

// installWorkspace is npm projects named dirs, each with a package-lock.json
// and alpha declared at ^1.0.0 and locked at 1.0.0, on a registry whose
// latest alpha is 2.0.0 and which publishes beta 1.0.0 to add. Under the stable update target, which the app is
// given, u moves the range to ^2.0.0, a manifest edit. It returns the app on All Projects and the
// recording.
func installWorkspace(t *testing.T, dirs ...string) (*goldenApp, string) {
	t.Helper()
	isolateEcosystemHome(t)
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			io.Copy(io.Discard, r.Body)
			io.WriteString(w, `{}`)
			return
		}
		switch strings.TrimPrefix(r.URL.Path, "/") {
		case "alpha":
			io.WriteString(w, `{"name":"alpha","dist-tags":{"latest":"2.0.0"},"versions":{"1.0.0":{},"2.0.0":{}}}`)
			return
		case "beta": // what an add adds
			io.WriteString(w, `{"name":"beta","dist-tags":{"latest":"1.0.0"},"versions":{"1.0.0":{}}}`)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(registry.Close)
	t.Setenv("npm_config_registry", registry.URL+"/")
	root := filepath.Join(t.TempDir(), "install")
	for _, dir := range dirs {
		mustWriteFile(t, filepath.Join(root, dir, "package.json"), fmt.Sprintf("{\n  \"name\": %q,\n  \"dependencies\": {\"alpha\": \"^1.0.0\"}\n}\n", dir))
		mustWriteFile(t, filepath.Join(root, dir, "package-lock.json"), fmt.Sprintf(`{"name": %q, "lockfileVersion": 3, "requires": true, "packages": {"": {"name": %q, "dependencies": {"alpha": "^1.0.0"}}, "node_modules/alpha": {"version": "1.0.0", "resolved": "%s/alpha/-/alpha-1.0.0.tgz"}}}`,
			dir, dir, registry.URL))
	}
	calls := filepath.Join(t.TempDir(), "calls")
	installFakeTool(t, "npm", "record")
	t.Setenv("GUGET_FAKE_TOOL_LOG", calls)
	g := newGoldenAppWith(t, root, 140, 40, nil, BuiltFlags{NoUpdateCheck: true, NoMouse: true, UpdateTarget: string(UpdateTargetStable)})
	captureAppLog(t, g)
	return g, calls
}

// r on an npm project runs npm install as npm's own users do: no
// --package-lock-only, no --ignore-scripts.
func TestRInstallsAnNPMProject(t *testing.T) {
	g, calls := installWorkspace(t, "web")
	g.selectProject("web")
	reloads := g.m.workspaceGeneration
	g.handleKey("r")
	g.pumpUntil("the restore", 15*time.Second, func() bool { return g.m.refreshJob == nil })
	g.settle()
	if runs := runsIn(t, calls); strings.Join(runs, "\n") != "web: npm install --no-audit --no-fund" {
		t.Fatalf("npm ran %q", runs)
	}
	if status := g.m.ctx.StatusLine; status != "✓ Restored web" {
		t.Errorf("status %q", status)
	}
	if got := g.m.workspaceGeneration - reloads; got != 1 {
		t.Errorf("%d reloads, want 1", got)
	}
}

// r on a uv project syncs its environment with uv sync.
func TestRSyncsAUvProject(t *testing.T) {
	isolateEcosystemHome(t)
	root := filepath.Join(t.TempDir(), "py")
	mustWriteFile(t, filepath.Join(root, "pyproject.toml"), "[project]\nname = \"svc\"\nversion = \"0.1.0\"\nrequires-python = \">=3.12\"\ndependencies = []\n\n[tool.uv]\npackage = false\n")
	mustWriteFile(t, filepath.Join(root, "uv.lock"), "version = 1\nrequires-python = \">=3.12\"\n\n[[package]]\nname = \"svc\"\nversion = \"0.1.0\"\nsource = { virtual = \".\" }\n")
	calls := filepath.Join(t.TempDir(), "calls")
	installFakeTool(t, "uv", "record")
	t.Setenv("GUGET_FAKE_TOOL_LOG", calls)
	g := newGoldenApp(t, root, 140, 40)
	g.selectProject("svc")
	g.handleKey("r")
	g.pumpUntil("the restore", 15*time.Second, func() bool { return g.m.refreshJob == nil })
	g.settle()
	if runs := runsIn(t, calls); strings.Join(runs, "\n") != "py: uv sync" {
		t.Fatalf("uv ran %q", runs)
	}
	if status := g.m.ctx.StatusLine; status != "✓ Restored svc" {
		t.Errorf("status %q", status)
	}
}

// u that rewrites an npm range updates the lockfile once, lockfile only and
// without install scripts, and the update reloads once.
func TestUpdateOfAnNPMRangeUpdatesTheLockfileOnce(t *testing.T) {
	g, calls := installWorkspace(t, "web")
	g.selectProject("web")
	g.m.focus = focusPackages
	g.m.packages.cursor = rowNamed(t, g.m, "alpha")
	reloads := g.m.workspaceGeneration
	g.handleKey("u")
	g.pumpUntil("the update", 15*time.Second, func() bool { return !g.m.ctx.Saving && g.m.refreshJob == nil && !g.m.ctx.Reloading })
	g.settle()
	if runs := runsIn(t, calls); strings.Join(runs, "\n") != "web: npm install --package-lock-only --ignore-scripts --no-audit --no-fund" {
		t.Fatalf("npm ran %q", runs)
	}
	if web := readFile(t, filepath.Join(g.root, "web", "package.json")); !strings.Contains(web, `"alpha": "^2.0.0"`) {
		t.Errorf("web/package.json:\n%s", web)
	}
	// One reload shows the edit at once, and one the lockfile after it.
	if got := g.m.workspaceGeneration - reloads; got != 2 {
		t.Errorf("%d reloads, want 2", got)
	}
	// The lockfile came along: package.json and package-lock.json (report
	// P5).
	if status := g.m.ctx.StatusLine; status != "✓ Updated alpha to 2.0.0 (2 files); r restores" {
		t.Errorf("status %q", status)
	}
}

// A failed lockfile update after u keeps the saved edit and says so.
func TestUpdateSaysTheEditStandsWhenTheLockfileUpdateFails(t *testing.T) {
	g, calls := installWorkspace(t, "web")
	t.Setenv("GUGET_FAKE_TOOL_FAIL", "web")
	g.selectProject("web")
	g.m.focus = focusPackages
	g.m.packages.cursor = rowNamed(t, g.m, "alpha")
	reloads := g.m.workspaceGeneration
	g.handleKey("u")
	g.pumpUntil("the update", 15*time.Second, func() bool { return !g.m.ctx.Saving && g.m.refreshJob == nil && !g.m.ctx.Reloading })
	g.settle()
	if runs := runsIn(t, calls); len(runs) != 1 {
		t.Fatalf("npm ran %q", runs)
	}
	if web := readFile(t, filepath.Join(g.root, "web", "package.json")); !strings.Contains(web, `"alpha": "^2.0.0"`) {
		t.Errorf("the edit did not stay:\n%s", web)
	}
	// One reload shows the edit at once, and one the lockfile after it.
	if got := g.m.workspaceGeneration - reloads; got != 2 {
		t.Errorf("%d reloads, want 2", got)
	}
	if status := g.m.ctx.StatusLine; !g.m.ctx.StatusIsErr || !strings.HasPrefix(status, "✗ alpha saved, lockfile not updated: npm install failed") {
		t.Errorf("status %q", status)
	}
}

// Ctrl+U over two projects that declare one package writes both edits,
// updates each lockfile once at the end, and reloads once.
func TestCtrlUUpdatesEachLockfileOnceAtTheEnd(t *testing.T) {
	g, calls := installWorkspace(t, "web", "api")
	g.selectProject("All Projects")
	g.m.focus = focusPackages
	reloads := g.m.workspaceGeneration
	g.handle(ctrl('u'))
	if !g.m.confirmShown.active {
		t.Fatalf("ctrl+u did not ask: %q", g.m.ctx.StatusLine)
	}
	g.handle(ui.KeyPress(ui.Key{Code: 'y'}))
	g.pumpUntil("the run", 15*time.Second, func() bool { return g.m.shown == nil })
	g.settle()
	runs := runsIn(t, calls)
	want := []string{"api: npm install --package-lock-only --ignore-scripts --no-audit --no-fund", "web: npm install --package-lock-only --ignore-scripts --no-audit --no-fund"}
	if strings.Join(runs, "\n") != strings.Join(want, "\n") && strings.Join(runs, "\n") != want[1]+"\n"+want[0] {
		t.Fatalf("npm ran:\n%s", strings.Join(runs, "\n"))
	}
	if got := g.m.workspaceGeneration - reloads; got != 1 {
		t.Errorf("%d reloads, want 1", got)
	}
	for _, dir := range []string{"web", "api"} {
		if manifest := readFile(t, filepath.Join(g.root, dir, "package.json")); !strings.Contains(manifest, `"alpha": "^2.0.0"`) {
			t.Errorf("%s/package.json:\n%s", dir, manifest)
		}
	}
	if status := g.m.ctx.StatusLine; !strings.HasPrefix(status, "✓ Updated 1 package (npm 1)") || !strings.HasSuffix(status, "; r restores") {
		t.Errorf("status %q", status)
	}
}

// NuGet keeps its flow: u edits the project, and nothing restores until r.
func TestNuGetUpdateRunsNothing(t *testing.T) {
	m, messages, _ := newActionTestApp(t, repeatTestProject)
	save := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'}))
	if save == nil {
		t.Fatalf("u did nothing: %q", m.ctx.StatusLine)
	}
	written, ok := save().(writeResultMsg)
	if !ok || written.err != nil || len(written.moves) != 0 {
		t.Fatalf("write result %+v", written)
	}
	executeActionCmd(t, m, m.HandleEvent(written))
	finishActionReload(t, m, messages)
	if m.ctx.Restoring || m.restoreJob != nil || m.refreshJob != nil || m.eco.refreshing != 0 {
		t.Fatal("u on a NuGet project ran a command")
	}
	if !strings.HasSuffix(m.ctx.StatusLine, "; r restores") {
		t.Errorf("status %q", m.ctx.StatusLine)
	}
}

// What an install writes, node_modules and a virtual environment, is
// neither a project nor a watched file: a restore does not make the
// workspace reload itself again, nor list the installed packages' own
// manifests as projects.
func TestTheWatcherIgnoresWhatAnInstallWrites(t *testing.T) {
	g, _ := installWorkspace(t, "web")
	mustWriteFile(t, filepath.Join(g.root, "py", "pyproject.toml"), "[project]\nname = \"svc\"\nversion = \"0.1.0\"\ndependencies = []\n\n[tool.uv]\npackage = false\n")
	installed := []string{
		"web/node_modules/alpha/package.json",
		"web/node_modules/alpha/Alpha.csproj",
		"web/node_modules/.package-lock.json",
		"py/.venv/lib/python3.12/site-packages/pkg/pyproject.toml",
		"py/.venv/Directory.Build.props",
		"py/venv/pyvenv.cfg",
		"py/venv/lib/python3.12/site-packages/pkg/requirements.txt",
	}
	for _, rel := range installed {
		mustWriteFile(t, filepath.Join(g.root, filepath.FromSlash(rel)), "{}")
	}
	tree, err := walkWorkspace(g.root, g.m.scanOptions)
	if err != nil {
		t.Fatal(err)
	}
	states, err := scanWatchedWorkspaceFiles(g.root, g.m.scanOptions, g.m.watchInputs.inputPaths()...)
	if err != nil {
		t.Fatal(err)
	}
	inInstall := func(path string) bool {
		for _, dir := range []string{"node_modules", ".venv", "venv"} {
			if strings.Contains(filepath.ToSlash(path), "/"+dir+"/") {
				return true
			}
		}
		return false
	}
	for _, path := range append(append(slices.Clone(tree.ProjectFiles), tree.EcosystemFiles...), tree.WatchedFiles...) {
		if inInstall(path) {
			t.Errorf("the workspace walk found %s", path)
		}
	}
	for path := range states {
		if inInstall(path) {
			t.Errorf("the watcher reads %s", path)
		}
	}
	if !slices.ContainsFunc(tree.EcosystemFiles, func(path string) bool { return filepath.Base(filepath.Dir(path)) == "py" }) {
		t.Errorf("the walk lost py/pyproject.toml: %q", tree.EcosystemFiles)
	}
}

// An add to an npm project brings package-lock.json along in the same
// action, lockfile only and without install scripts, as u does, and the
// add reloads once.
func TestAddToAnNPMProjectUpdatesTheLockfileOnce(t *testing.T) {
	g, calls := installWorkspace(t, "web")
	g.selectProject("web")
	reloads := g.m.workspaceGeneration
	g.run(g.m.addEcoPackage("beta", "1.0.0", "dependencies", []*ecoProject{g.m.selectedEco()}))
	g.pumpUntil("the add", 15*time.Second, func() bool { return !g.m.ctx.Saving && g.m.refreshJob == nil && !g.m.ctx.Reloading })
	g.settle()
	if runs := runsIn(t, calls); strings.Join(runs, "\n") != "web: "+refreshTail {
		t.Fatalf("npm ran %q", runs)
	}
	if web := readFile(t, filepath.Join(g.root, "web", "package.json")); !strings.Contains(web, `"beta"`) {
		t.Errorf("web/package.json:\n%s", web)
	}
	// One reload shows the edit at once, and one the lockfile after it.
	if got := g.m.workspaceGeneration - reloads; got != 2 {
		t.Errorf("%d reloads, want 2", got)
	}
	if status := g.m.ctx.StatusLine; !strings.HasPrefix(status, "✓ Added beta 1.0.0") || !strings.HasSuffix(status, "; r restores") {
		t.Errorf("status %q", status)
	}
}

// d on an npm package removes it and brings package-lock.json along in the
// same action, once.
func TestRemoveFromAnNPMProjectUpdatesTheLockfileOnce(t *testing.T) {
	g, calls := installWorkspace(t, "web")
	g.selectProject("web")
	g.m.focus = focusPackages
	g.m.packages.cursor = rowNamed(t, g.m, "alpha")
	reloads := g.m.workspaceGeneration
	g.handleKey("d")
	if !g.m.confirmRemove.active {
		t.Fatalf("d did not ask: %q", g.m.ctx.StatusLine)
	}
	g.handle(ui.KeyPress(ui.Key{Code: 'y'}))
	g.pumpUntil("the removal", 15*time.Second, func() bool { return !g.m.ctx.Saving && g.m.refreshJob == nil && !g.m.ctx.Reloading })
	g.settle()
	if runs := runsIn(t, calls); strings.Join(runs, "\n") != "web: "+refreshTail {
		t.Fatalf("npm ran %q", runs)
	}
	if web := readFile(t, filepath.Join(g.root, "web", "package.json")); strings.Contains(web, `"alpha"`) {
		t.Errorf("web/package.json:\n%s", web)
	}
	// One reload shows the edit at once, and one the lockfile after it.
	if got := g.m.workspaceGeneration - reloads; got != 2 {
		t.Errorf("%d reloads, want 2", got)
	}
	if status := g.m.ctx.StatusLine; !strings.HasPrefix(status, "✓ Removed alpha") || !strings.HasSuffix(status, "; r restores") {
		t.Errorf("status %q", status)
	}
}

// A failed lockfile update after d keeps the removal and says so.
func TestRemoveSaysTheEditStandsWhenTheLockfileUpdateFails(t *testing.T) {
	g, calls := installWorkspace(t, "web")
	t.Setenv("GUGET_FAKE_TOOL_FAIL", "web")
	g.selectProject("web")
	g.m.focus = focusPackages
	g.m.packages.cursor = rowNamed(t, g.m, "alpha")
	g.handleKey("d")
	g.handle(ui.KeyPress(ui.Key{Code: 'y'}))
	g.pumpUntil("the removal", 15*time.Second, func() bool { return !g.m.ctx.Saving && g.m.refreshJob == nil && !g.m.ctx.Reloading })
	g.settle()
	if runs := runsIn(t, calls); len(runs) != 1 {
		t.Fatalf("npm ran %q", runs)
	}
	if web := readFile(t, filepath.Join(g.root, "web", "package.json")); strings.Contains(web, `"alpha"`) {
		t.Errorf("the removal did not stay:\n%s", web)
	}
	if status := g.m.ctx.StatusLine; !g.m.ctx.StatusIsErr || !strings.HasPrefix(status, "✗ alpha removed, lockfile not updated: npm install failed") {
		t.Errorf("status %q", status)
	}
}

// NuGet keeps its flow for an add too: the project is edited, and nothing
// runs until r.
func TestNuGetAddRunsNothing(t *testing.T) {
	m, messages, _ := newActionTestApp(t, "")
	save := addToSelected(m, "C", "2.0.0")
	if save == nil {
		t.Fatalf("the add did nothing: %q", m.ctx.StatusLine)
	}
	written, ok := save().(writeResultMsg)
	if !ok || written.err != nil || written.written == 0 || len(written.moves) != 0 {
		t.Fatalf("write result %+v", written)
	}
	executeActionCmd(t, m, m.HandleEvent(written))
	finishActionReload(t, m, messages)
	if m.ctx.Restoring || m.restoreJob != nil || m.refreshJob != nil || m.eco.refreshing != 0 {
		t.Fatal("an add to a NuGet project ran a command")
	}
	if !strings.HasSuffix(m.ctx.StatusLine, "; r restores") {
		t.Errorf("status %q", m.ctx.StatusLine)
	}
}

// a moving an npm package across a major updates the lockfile even when
// npm has to override a peer dependency to do it, which npm says only in a
// warning: the result says it too. The output is npm 11's, as captured.
func TestAUpdateSaysNPMOverrodeAPeerDependency(t *testing.T) {
	captured, err := filepath.Abs(filepath.Join("internal", "ecosystem", "npm", "testdata", "peers"))
	if err != nil {
		t.Fatal(err)
	}
	g, calls := installWorkspace(t, "web")
	t.Setenv("GUGET_FAKE_TOOL_OUTPUT", filepath.Join(captured, "npm-11.21.3-overriding.txt"))
	g.selectProject("web")
	g.selectPackage("alpha")
	g.handleKey("a")
	g.pumpUntil("the update", 15*time.Second, func() bool { return !g.m.ctx.Saving && g.m.refreshJob == nil && !g.m.ctx.Reloading })
	g.settle()
	if runs := runsIn(t, calls); len(runs) != 1 || !strings.Contains(runs[0], "npm install --package-lock-only") {
		t.Fatalf("npm ran %q", runs)
	}
	status := g.m.ctx.StatusLine
	if !strings.HasPrefix(status, "✓ Updated alpha to 2.0.0") || !strings.HasSuffix(status, " · npm warns: @tanstack/react-query needs peer react@^18.0.0 (+1 more); l for logs") {
		t.Errorf("status %q", status)
	}
	if log := g.logged(); !strings.Contains(log, "a later npm install may refuse it") {
		t.Errorf("the log does not say what it means:\n%s", log)
	}
	// Without a peer warning, a plain success.
	g2, _ := installWorkspace(t, "web")
	t.Setenv("GUGET_FAKE_TOOL_OUTPUT", filepath.Join(captured, "npm-11.21.3-clean.txt"))
	g2.selectProject("web")
	g2.selectPackage("alpha")
	g2.handleKey("a")
	g2.pumpUntil("the update", 15*time.Second, func() bool { return !g2.m.ctx.Saving && g2.m.refreshJob == nil && !g2.m.ctx.Reloading })
	g2.settle()
	if status := g2.m.ctx.StatusLine; !strings.HasPrefix(status, "✓ Updated alpha to 2.0.0") || strings.Contains(status, "warns") {
		t.Errorf("clean status %q", status)
	}
}

// An install that skipped install scripts did not make the project ready
// to build: r says which, after the success, and the log says how to
// allow them. The output is npm 12's, as captured.
func TestRSaysWhichInstallScriptsNPMSkipped(t *testing.T) {
	captured, err := filepath.Abs(filepath.Join("internal", "ecosystem", "npm", "testdata", "installscripts"))
	if err != nil {
		t.Fatal(err)
	}
	g, _ := installWorkspace(t, "web")
	t.Setenv("GUGET_FAKE_TOOL_OUTPUT", filepath.Join(captured, "npm-12.2.3.txt"))
	g.selectProject("web")
	g.handleKey("r")
	g.pumpUntil("the restore", 15*time.Second, func() bool { return g.m.refreshJob == nil })
	g.settle()
	if status, want := g.m.ctx.StatusLine, "✓ Restored web · npm skipped esbuild's install script (allowScripts); l for logs"; status != want {
		t.Errorf("status %q, want %q", status, want)
	}
	if log := g.logged(); !strings.Contains(log, "web: npm skipped esbuild's install script (allowScripts); npm install-scripts ls reviews them") {
		t.Errorf("the log does not say how to allow it:\n%s", log)
	}
	// npm 11 warns about the same script but runs it: a plain success.
	g2, _ := installWorkspace(t, "web")
	t.Setenv("GUGET_FAKE_TOOL_OUTPUT", filepath.Join(captured, "npm-11.21.3-windows.txt"))
	g2.selectProject("web")
	g2.handleKey("r")
	g2.pumpUntil("the restore", 15*time.Second, func() bool { return g2.m.refreshJob == nil })
	g2.settle()
	if status := g2.m.ctx.StatusLine; status != "✓ Restored web" {
		t.Errorf("npm 11: status %q", status)
	}
}
