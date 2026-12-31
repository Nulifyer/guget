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

// Package actions are instant: u writes its manifest edit and shows it at
// once, whatever the package manager is doing, and runs no tool. The
// lockfile follows only when the user restores: r runs the package manager
// once for the project, with every lockfile move that waits. The package
// manager here is the recording fake, slowed to 2 seconds a run, as npm
// takes a second or two.

// quickPackages are web's dependencies, each declared at ^1.0.0 and locked
// at 1.0.0 on a registry whose latest is 2.0.0: u moves each range to
// ^2.0.0, a manifest edit.
var quickPackages = []string{"alpha", "bravo", "charlie", "delta", "echo"}

// quickMove is a dependency of web declared at ^1.0.0 and locked at 1.0.0
// whose latest is 1.5.0: u moves its lockfile alone, with npm update, at
// the next r.
const quickMove = "foxtrot"

// quickWorkspace is two npm projects with package-lock.json files: web,
// declaring quickPackages, and api, declaring alpha. npm is the recording
// fake. It returns the app on web's packages and the recording.
func quickWorkspace(t *testing.T) (*goldenApp, string) {
	t.Helper()
	isolateEcosystemHome(t)
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			io.Copy(io.Discard, r.Body)
			io.WriteString(w, `{}`)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/")
		for _, known := range quickPackages {
			if name == known {
				fmt.Fprintf(w, `{"name":%q,"dist-tags":{"latest":"2.0.0"},"versions":{"1.0.0":{},"2.0.0":{}}}`, name)
				return
			}
		}
		if name == quickMove {
			fmt.Fprintf(w, `{"name":%q,"dist-tags":{"latest":"1.5.0"},"versions":{"1.0.0":{},"1.5.0":{}}}`, name)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(registry.Close)
	t.Setenv("npm_config_registry", registry.URL+"/")
	root := filepath.Join(t.TempDir(), "quick")
	write := func(dir string, names []string) {
		var deps, locked []string
		for _, name := range names {
			deps = append(deps, fmt.Sprintf("%q: \"^1.0.0\"", name))
			locked = append(locked, fmt.Sprintf(`"node_modules/%s": {"version": "1.0.0", "resolved": "%s/%s/-/%s-1.0.0.tgz"}`, name, registry.URL, name, name))
		}
		mustWriteFile(t, filepath.Join(root, dir, "package.json"), fmt.Sprintf("{\n  \"name\": %q,\n  \"dependencies\": {\n    %s\n  }\n}\n", dir, strings.Join(deps, ",\n    ")))
		mustWriteFile(t, filepath.Join(root, dir, "package-lock.json"), fmt.Sprintf(`{"name": %q, "lockfileVersion": 3, "requires": true, "packages": {"": {"name": %q, "dependencies": {%s}}, %s}}`,
			dir, dir, strings.Join(deps, ", "), strings.Join(locked, ", ")))
	}
	write("web", append(slices.Clone(quickPackages), quickMove))
	write("api", []string{"alpha"})
	calls := filepath.Join(t.TempDir(), "calls")
	installFakeTool(t, "npm", "record")
	t.Setenv("GUGET_FAKE_TOOL_LOG", calls)
	g := newGoldenAppWith(t, root, 140, 40, nil, BuiltFlags{NoUpdateCheck: true, NoMouse: true, UpdateTarget: string(UpdateTargetStable)})
	captureAppLog(t, g)
	g.selectProject("web")
	g.m.focus = focusPackages
	return g, calls
}

// pumpFor handles the app's events until done holds. Unlike settle, it does
// not wait for the running tool. It fails only when done never holds, with
// the goroutines' stacks, which tell a lost event from a slow machine.
func (g *goldenApp) pumpFor(what string, done func() bool) {
	g.t.Helper()
	start := time.Now()
	stacks := ""
	for !done() {
		select {
		case e := <-g.events:
			g.handle(e)
			continue
		case <-time.After(time.Millisecond):
		}
		waited := time.Since(start)
		if stacks == "" && waited > lateAfter {
			stacks = goroutineStacks()
		}
		if waited > hangLimit && len(g.events) == 0 {
			g.t.Fatalf("%s did not happen; status %q; log:\n%s\ngoroutines:\n%s", what, g.statusRow(), g.logged(), goroutineStacks())
		}
	}
	if stacks != "" {
		noteLate(g.t, what, time.Since(start), stacks)
	}
}

// moveTo puts the package cursor on name with the arrow keys, as the user
// does.
func (g *goldenApp) moveTo(name string) {
	g.t.Helper()
	target := rowNamed(g.t, g.m, name)
	for g.m.packages.cursor != target {
		key := ui.KeyDown
		if g.m.packages.cursor > target {
			key = ui.KeyUp
		}
		g.handle(ui.KeyPress(ui.Key{Code: key}))
	}
}

// holdTool keeps each run of the recording fake from ending until release
// is called.
func holdTool(t *testing.T) (release func()) {
	t.Helper()
	gate := filepath.Join(t.TempDir(), "gate")
	t.Setenv("GUGET_FAKE_TOOL_GATE", gate)
	return func() { mustWriteFile(t, gate, "") }
}

// pressU presses u on name and waits for its edit to reach dir's
// package.json.
func (g *goldenApp) pressU(dir, name string) {
	g.t.Helper()
	g.moveTo(name)
	manifest := filepath.Join(g.root, dir, "package.json")
	g.handleKey("u")
	g.pumpFor(name+"'s edit", func() bool {
		return strings.Contains(readFile(g.t, manifest), fmt.Sprintf("%q: \"^2.0.0\"", name))
	})
}

// lockfilesIdle reports whether no tool runs and nothing is being saved.
func lockfilesIdle(m *App) bool {
	return m.refreshJob == nil && !m.ctx.Saving && !m.ctx.Reloading
}

// Five quick u presses on one npm project write each edit and run no tool:
// package-lock.json is behind until r. A tool that did run would never end.
func TestQuickUpdatesAreWrittenAtOnceAndRunNoTool(t *testing.T) {
	g, calls := quickWorkspace(t)
	holdTool(t)
	for _, name := range quickPackages {
		g.pressU("web", name)
	}
	g.pumpFor("the saves", func() bool { return lockfilesIdle(g.m) })
	g.settle()
	if runs := runsIn(t, calls); len(runs) > 0 {
		t.Fatalf("npm ran %q", runs)
	}
	if g.m.refreshJob != nil || g.m.eco.refreshing != 0 {
		t.Fatal("a tool job started")
	}
	if hint := ecoLockfileHint([]*ecoProject{g.m.selectedEco()}, nil); hint != "; lockfile behind, r restores" {
		t.Errorf("hint = %q", hint)
	}
}

// u inside the declared range runs no tool: the row says the lockfile is
// behind and that r makes the move, and r then runs npm once, a single
// command that makes the move as it installs.
func TestAnInRangeUpdateWaitsForOneRestoreCommand(t *testing.T) {
	g, calls := quickWorkspace(t)
	g.pressU("web", "alpha")
	g.moveTo(quickMove)
	g.handleKey("u")
	g.pumpFor("the move to wait", func() bool { return len(g.m.eco.moves) == 1 })
	g.pumpFor("the saves", func() bool { return lockfilesIdle(g.m) })
	if runs := runsIn(t, calls); len(runs) > 0 {
		t.Fatalf("u ran %q", runs)
	}
	if status := g.m.ctx.StatusLine; !strings.Contains(status, quickMove+" 1.5.0 waits for r") || !strings.Contains(status, "nothing ran yet") {
		t.Errorf("status %q", status)
	}
	frame := g.frame()
	if !strings.Contains(frame, "1.5.0 on r") {
		t.Errorf("the row does not say the move waits for r:\n%s", frame)
	}
	// The log says it too.
	g.pumpFor("the log", func() bool {
		logged := g.logged()
		return strings.Contains(logged, quickMove+" 1.5.0 waits for r") && strings.Contains(logged, "nothing ran yet")
	})

	g.handleKey("r")
	g.pumpFor("the restore", func() bool { return lockfilesIdle(g.m) })
	g.settle()
	want := []string{"web: npm update " + quickMove + " --no-save --no-audit --no-fund"}
	if runs := runsIn(t, calls); !slices.Equal(runs, want) {
		t.Errorf("npm ran:\n%s\nwant:\n%s", strings.Join(runs, "\n"), strings.Join(want, "\n"))
	}
	if len(g.m.eco.moves) != 0 {
		t.Errorf("moves left after r: %+v", g.m.eco.moves)
	}
}

// A restore that fails keeps the moves waiting, so the next r makes them.
func TestAFailedRestoreKeepsTheMovesWaiting(t *testing.T) {
	g, calls := quickWorkspace(t)
	t.Setenv("GUGET_FAKE_TOOL_FAIL", "web")
	g.moveTo(quickMove)
	g.handleKey("u")
	g.pumpFor("the move to wait", func() bool { return len(g.m.eco.moves) == 1 })
	g.handleKey("r")
	g.pumpFor("the restore", func() bool { return lockfilesIdle(g.m) })
	g.settle()
	if runs := runsIn(t, calls); len(runs) != 1 {
		t.Fatalf("npm ran %q", runs)
	}
	if !g.m.ctx.StatusIsErr || len(g.m.eco.moves) != 1 {
		t.Errorf("status %q, moves %+v", g.m.ctx.StatusLine, g.m.eco.moves)
	}
	if frame := g.frame(); !strings.Contains(frame, "1.5.0 on r") {
		t.Errorf("the row lost the waiting move:\n%s", frame)
	}
}

// While npm restores, the keys answer at once: the cursor moves, help
// opens and esc closes it, the log opens, q quits; esc on the main view
// stops npm.
func TestKeysAnswerWhileTheRestoreRuns(t *testing.T) {
	g, _ := quickWorkspace(t)
	holdTool(t)
	g.handleKey("r")
	g.pumpFor("npm to start", func() bool { return g.m.refreshJob != nil })
	// npm is held open, so a key that waited for it would never return.
	press := func(what string, key ui.Key) ui.Effect {
		t.Helper()
		done := make(chan ui.Effect, 1)
		go func() { done <- g.m.HandleEvent(ui.KeyPress(key)) }()
		select {
		case effect := <-done:
			return effect
		case <-time.After(hangLimit):
			t.Fatalf("%s did not return while npm ran:\n%s", what, goroutineStacks())
			return nil
		}
	}
	before := g.m.packages.cursor
	g.run(press("down", ui.Key{Code: ui.KeyDown}))
	if g.m.packages.cursor == before {
		t.Error("down did not move the cursor while npm ran")
	}
	g.run(press("?", ui.Key{Code: '?', Text: "?"}))
	if !g.m.help.active {
		t.Error("? did not open help while npm ran")
	}
	g.run(press("esc", ui.Key{Code: ui.KeyEscape}))
	if g.m.help.active || g.m.refreshJob == nil || g.m.refreshJob.stopping {
		t.Error("esc in help did not close it, or stopped npm")
	}
	if effect := press("q", ui.Key{Code: 'q', Text: "q"}); effect == nil {
		t.Error("q did nothing while npm ran")
	} else if _, quit := effect().(ui.QuitEvent); !quit {
		t.Error("q did not quit while npm ran")
	}
	g.run(press("esc", ui.Key{Code: ui.KeyEscape}))
	if g.m.refreshJob == nil || !g.m.refreshJob.stopping {
		t.Fatal("esc did not stop npm")
	}
	g.pumpFor("the stop", func() bool { return g.m.refreshJob == nil })
	if !strings.HasPrefix(g.m.ctx.StatusLine, "■ Stopped") {
		t.Errorf("status %q", g.m.ctx.StatusLine)
	}
}

// An edit to another project does not wait for the first project's
// restore: it is written at once, and runs nothing.
func TestAnotherProjectsEditDoesNotWaitForTheRestore(t *testing.T) {
	g, calls := quickWorkspace(t)
	release := holdTool(t)
	g.handleKey("r")
	g.pumpFor("npm to start", func() bool { return g.m.refreshJob != nil })
	g.selectProjectFast("api")
	g.pressU("api", "alpha")
	if g.m.refreshJob == nil {
		t.Fatal("web's npm run ended, though it is held open")
	}
	release()
	g.pumpFor("the restore", func() bool { return lockfilesIdle(g.m) })
	if runs := strings.Join(runsIn(t, calls), "\n"); runs != "web: npm install --no-audit --no-fund" {
		t.Errorf("npm ran:\n%s", runs)
	}
}

// selectProjectFast is selectProject without waiting for running tools.
func (g *goldenApp) selectProjectFast(name string) {
	g.t.Helper()
	g.m.focus = focusProjects
	for i, item := range g.m.projects.items {
		if item.name != name {
			continue
		}
		for g.m.projects.cursor != i {
			key := ui.KeyDown
			if g.m.projects.cursor > i {
				key = ui.KeyUp
			}
			g.handle(ui.KeyPress(ui.Key{Code: key}))
		}
		g.handleKey("enter")
		return
	}
	g.t.Fatalf("no project %q", name)
}
