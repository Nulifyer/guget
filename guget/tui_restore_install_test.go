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
// scripts on, as the native tool runs it; u and Ctrl+U bring the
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
		// Tarballs let guget write package-lock.json itself.
		dist := func(name, v string) string {
			return fmt.Sprintf(`{"version":%q,"dist":{"tarball":"http://%s/%s/-/%s-%s.tgz","integrity":"sha512-%s"}}`, v, r.Host, name, name, v, v)
		}
		switch strings.TrimPrefix(r.URL.Path, "/") {
		case "alpha":
			fmt.Fprintf(w, `{"name":"alpha","dist-tags":{"latest":"2.0.0"},"versions":{"1.0.0":%s,"2.0.0":%s}}`, dist("alpha", "1.0.0"), dist("alpha", "2.0.0"))
			return
		case "gamma": // declared beside alpha by a project named "pair"
			fmt.Fprintf(w, `{"name":"gamma","dist-tags":{"latest":"2.0.0"},"versions":{"1.0.0":%s,"2.0.0":%s}}`, dist("gamma", "1.0.0"), dist("gamma", "2.0.0"))
			return
		case "beta": // what an add adds
			fmt.Fprintf(w, `{"name":"beta","dist-tags":{"latest":"1.0.0"},"versions":{"1.0.0":%s}}`, dist("beta", "1.0.0"))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(registry.Close)
	t.Setenv("npm_config_registry", registry.URL+"/")
	root := filepath.Join(t.TempDir(), "install")
	for _, dir := range dirs {
		if dir == "pair" {
			mustWriteFile(t, filepath.Join(root, dir, "package.json"), "{\n  \"name\": \"pair\",\n  \"dependencies\": {\"alpha\": \"^1.0.0\", \"gamma\": \"^1.0.0\"}\n}\n")
			mustWriteFile(t, filepath.Join(root, dir, "package-lock.json"), fmt.Sprintf(`{"name": "pair", "lockfileVersion": 3, "requires": true, "packages": {"": {"name": "pair", "dependencies": {"alpha": "^1.0.0", "gamma": "^1.0.0"}}, "node_modules/alpha": {"version": "1.0.0", "resolved": "%[1]s/alpha/-/alpha-1.0.0.tgz"}, "node_modules/gamma": {"version": "1.0.0", "resolved": "%[1]s/gamma/-/gamma-1.0.0.tgz"}}}`, registry.URL))
			continue
		}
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
	if status := untimed(g.m.ctx.StatusLine); status != "✓ Restored web" {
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
	if status := untimed(g.m.ctx.StatusLine); status != "✓ Restored svc" {
		t.Errorf("status %q", status)
	}
}

// u that rewrites an npm range edits package.json and writes
// package-lock.json itself, and runs no tool; the status says that r
// restores. The update reloads once.
func TestUpdateOfAnNPMRangeRunsNoTool(t *testing.T) {
	g, calls := installWorkspace(t, "web")
	g.selectProject("web")
	g.m.focus = focusPackages
	g.m.packages.cursor = rowNamed(t, g.m, "alpha")
	reloads := g.m.workspaceGeneration
	g.handleKey("u")
	g.pumpUntil("the update", 15*time.Second, func() bool { return !g.m.ctx.Saving && g.m.refreshJob == nil && !g.m.ctx.Reloading })
	g.settle()
	if runs := runsIn(t, calls); len(runs) > 0 {
		t.Fatalf("npm ran %q", runs)
	}
	if web := readFile(t, filepath.Join(g.root, "web", "package.json")); !strings.Contains(web, `"alpha": "^2.0.0"`) {
		t.Errorf("web/package.json:\n%s", web)
	}
	if got := g.m.workspaceGeneration - reloads; got != 1 {
		t.Errorf("%d reloads, want 1", got)
	}
	if status := untimed(g.m.ctx.StatusLine); status != "✓ Updated alpha to 2.0.0 (2 files); r restores" {
		t.Errorf("status %q", status)
	}
	lock := readFile(t, filepath.Join(g.root, "web", "package-lock.json"))
	for _, want := range []string{`"alpha": "^2.0.0"`, `"version": "2.0.0"`, "/alpha/-/alpha-2.0.0.tgz"} {
		if !strings.Contains(lock, want) {
			t.Errorf("web/package-lock.json lacks %s:\n%s", want, lock)
		}
	}
}

// Ctrl+U over two projects that declare one package writes both edits and
// both package-lock.json files, runs no tool, and reloads once.
func TestCtrlURunsNoToolAndWritesTheLockfiles(t *testing.T) {
	g, calls := installWorkspace(t, "web", "api")
	g.selectProject("All Projects")
	g.m.focus = focusPackages
	reloads := g.m.workspaceGeneration
	g.run(afterSettle(g.m, g.m.HandleEvent(ctrl('u'))))
	if !g.m.confirmShown.active {
		t.Fatalf("ctrl+u did not ask: %q", g.m.ctx.StatusLine)
	}
	g.handle(ui.KeyPress(ui.Key{Code: 'y'}))
	g.pumpUntil("the run", 15*time.Second, func() bool { return g.m.shown == nil })
	g.settle()
	if runs := runsIn(t, calls); len(runs) > 0 {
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
	if status := untimed(g.m.ctx.StatusLine); status != "✓ Updated 1 package (npm 1); r restores" {
		t.Errorf("status %q", status)
	}
	for _, dir := range []string{"web", "api"} {
		if lock := readFile(t, filepath.Join(g.root, dir, "package-lock.json")); !strings.Contains(lock, "alpha-2.0.0.tgz") {
			t.Errorf("%s/package-lock.json:\n%s", dir, lock)
		}
	}
}

// Ctrl+U over two packages of one project writes its package-lock.json
// once, with both moves.
func TestCtrlUWritesOneLockfileForTwoPackages(t *testing.T) {
	g, calls := installWorkspace(t, "pair")
	g.selectProject("pair")
	g.m.focus = focusPackages
	g.run(afterSettle(g.m, g.m.HandleEvent(ctrl('u'))))
	if !g.m.confirmShown.active {
		t.Fatalf("ctrl+u did not ask: %q", g.m.ctx.StatusLine)
	}
	g.handle(ui.KeyPress(ui.Key{Code: 'y'}))
	g.pumpUntil("the run", 15*time.Second, func() bool { return g.m.shown == nil })
	g.settle()
	if runs := runsIn(t, calls); len(runs) > 0 {
		t.Fatalf("npm ran:\n%s", strings.Join(runs, "\n"))
	}
	lock := readFile(t, filepath.Join(g.root, "pair", "package-lock.json"))
	for _, want := range []string{"alpha-2.0.0.tgz", "gamma-2.0.0.tgz", `"alpha": "^2.0.0"`, `"gamma": "^2.0.0"`} {
		if !strings.Contains(lock, want) {
			t.Errorf("package-lock.json lacks %s:\n%s", want, lock)
		}
	}
	if status := g.m.ctx.StatusLine; !strings.HasPrefix(status, "✓ Updated 2 packages") || strings.Contains(status, "behind") {
		t.Errorf("status %q", status)
	}
}

// NuGet keeps its flow: u edits the project, and nothing restores until r.
func TestNuGetUpdateRunsNothing(t *testing.T) {
	m, messages, _ := newActionTestApp(t, repeatTestProject)
	save := afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'})))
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

// An add to an npm project edits package.json, writes package-lock.json
// itself, and runs no tool, and the add reloads once.
func TestAddToAnNPMProjectRunsNoTool(t *testing.T) {
	g, calls := installWorkspace(t, "web")
	g.selectProject("web")
	reloads := g.m.workspaceGeneration
	g.run(g.m.addEcoPackage("beta", "1.0.0", "dependencies", []*ecoProject{g.m.selectedEco()}))
	g.pumpUntil("the add", 15*time.Second, func() bool { return !g.m.ctx.Saving && g.m.refreshJob == nil && !g.m.ctx.Reloading })
	g.settle()
	if runs := runsIn(t, calls); len(runs) > 0 {
		t.Fatalf("npm ran %q", runs)
	}
	if web := readFile(t, filepath.Join(g.root, "web", "package.json")); !strings.Contains(web, `"beta"`) {
		t.Errorf("web/package.json:\n%s", web)
	}
	if got := g.m.workspaceGeneration - reloads; got != 1 {
		t.Errorf("%d reloads, want 1", got)
	}
	if status := g.m.ctx.StatusLine; !strings.HasPrefix(status, "✓ Added beta 1.0.0") || !strings.HasSuffix(status, "(2 files); r restores") {
		t.Errorf("status %q", status)
	}
	if lock := readFile(t, filepath.Join(g.root, "web", "package-lock.json")); !strings.Contains(lock, `"node_modules/beta"`) {
		t.Errorf("web/package-lock.json:\n%s", lock)
	}
}

// d on an npm package removes it from package.json and package-lock.json
// and runs no tool.
func TestRemoveFromAnNPMProjectRunsNoTool(t *testing.T) {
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
	if runs := runsIn(t, calls); len(runs) > 0 {
		t.Fatalf("npm ran %q", runs)
	}
	if web := readFile(t, filepath.Join(g.root, "web", "package.json")); strings.Contains(web, `"alpha"`) {
		t.Errorf("web/package.json:\n%s", web)
	}
	if got := g.m.workspaceGeneration - reloads; got != 1 {
		t.Errorf("%d reloads, want 1", got)
	}
	if status := g.m.ctx.StatusLine; !strings.HasPrefix(status, "✓ Removed alpha") || !strings.HasSuffix(status, "(2 files); r restores") {
		t.Errorf("status %q", status)
	}
	if lock := readFile(t, filepath.Join(g.root, "web", "package-lock.json")); strings.Contains(lock, "alpha") {
		t.Errorf("web/package-lock.json:\n%s", lock)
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

// r after u moves an npm package across a major updates the lockfile even
// when npm has to override a peer dependency to do it, which npm says only
// in a warning: the result says it too. The output is npm 11's, as
// captured.
func TestRSaysNPMOverrodeAPeerDependency(t *testing.T) {
	captured, err := filepath.Abs(filepath.Join("internal", "ecosystem", "npm", "testdata", "peers"))
	if err != nil {
		t.Fatal(err)
	}
	update := func(output string) (*goldenApp, string) {
		g, calls := installWorkspace(t, "web")
		t.Setenv("GUGET_FAKE_TOOL_OUTPUT", filepath.Join(captured, output))
		g.selectProject("web")
		g.selectPackage("alpha")
		g.handleKey("u")
		g.pumpUntil("the update", 15*time.Second, func() bool { return !g.m.ctx.Saving && g.m.refreshJob == nil && !g.m.ctx.Reloading })
		g.settle()
		if runs := runsIn(t, calls); len(runs) > 0 {
			t.Fatalf("u ran %q", runs)
		}
		g.handleKey("r")
		g.pumpUntil("the restore", 15*time.Second, func() bool { return g.m.refreshJob == nil && !g.m.ctx.Reloading })
		g.settle()
		if runs := runsIn(t, calls); len(runs) != 1 || runs[0] != "web: npm install --no-audit --no-fund" {
			t.Fatalf("npm ran %q", runs)
		}
		return g, untimed(g.m.ctx.StatusLine)
	}
	g, status := update("npm-11.21.3-overriding.txt")
	if !strings.HasPrefix(status, "✓ Restored web") || !strings.Contains(status, "npm warns: @tanstack/react-query needs peer react@^18.0.0 (+1 more)") {
		t.Errorf("status %q", status)
	}
	if log := g.logged(); !strings.Contains(log, "a later npm install may refuse it") {
		t.Errorf("the log does not say what it means:\n%s", log)
	}
	// Without a peer warning, a plain success.
	if _, status := update("npm-11.21.3-clean.txt"); status != "✓ Restored web" {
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
	if status, want := untimed(g.m.ctx.StatusLine), "✓ Restored web · npm skipped esbuild's install script (allowScripts); l for logs"; status != want {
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
	if status := untimed(g2.m.ctx.StatusLine); status != "✓ Restored web" {
		t.Errorf("npm 11: status %q", status)
	}
}
