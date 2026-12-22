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
// fake, each run sleeping for slow. It returns the app on web's packages
// and the recording.
func quickWorkspace(t *testing.T, slow time.Duration) (*goldenApp, string) {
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
	t.Setenv("GUGET_FAKE_TOOL_SLEEP", slow.String())
	g := newGoldenAppWith(t, root, 140, 40, nil, BuiltFlags{NoUpdateCheck: true, NoMouse: true, UpdateTarget: string(UpdateTargetStable)})
	captureAppLog(t, g)
	g.selectProject("web")
	g.m.focus = focusPackages
	return g, calls
}

// instantLimit is how soon an edit must be on disk after its key: 100ms,
// longer under the race detector, which slows everything several times.
func instantLimit() time.Duration {
	if raceDetector {
		return 500 * time.Millisecond
	}
	return 100 * time.Millisecond
}

// pumpInstant waits instantLimit for a save to reach the disk. On Windows
// the file system itself stalls 40-500ms on about 1-3% of file creates
// (measured on a Windows 11 VM with Defender on and off, while guget's own
// work stayed under 5ms), so one save per test may take up to a second and
// is logged; a second slow one fails, as any slow save fails elsewhere.
// The macOS Intel CI runner stalls the same way now and then, so the one
// allowance holds on every system. The save after a stalled one waits for
// that one's reload, so it gets the same allowance.
func (g *goldenApp) pumpInstant(what string, done func() bool) time.Duration {
	g.t.Helper()
	if g.stalled > 1 {
		return g.pumpFor(what, instantLimit(), done)
	}
	took := g.pumpFor(what, time.Second, done)
	if g.stalled > 0 {
		g.stalled++
	} else if took > instantLimit() {
		g.stalled = 1
		g.t.Logf("%s took %s: a file-system stall, allowed once per test", what, took.Round(time.Millisecond))
	}
	return took
}

// pumpFor handles the app's events until done holds, failing the test
// after within. Unlike settle, it does not wait for the running tool.
func (g *goldenApp) pumpFor(what string, within time.Duration, done func() bool) time.Duration {
	g.t.Helper()
	start := time.Now()
	for !done() {
		if time.Since(start) > within {
			g.t.Fatalf("%s did not happen within %s; status %q; log:\n%s", what, within, g.statusRow(), g.logged())
		}
		select {
		case e := <-g.events:
			g.handle(e)
		case <-time.After(time.Millisecond):
		}
	}
	return time.Since(start)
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

// pressU presses u on name and waits for its edit to reach dir's
// package.json, returning how long that took.
func (g *goldenApp) pressU(dir, name string) time.Duration {
	g.t.Helper()
	g.moveTo(name)
	manifest := filepath.Join(g.root, dir, "package.json")
	start := time.Now()
	g.handleKey("u")
	g.pumpInstant(name+"'s edit", func() bool {
		return strings.Contains(readFile(g.t, manifest), fmt.Sprintf("%q: \"^2.0.0\"", name))
	})
	return time.Since(start)
}

// lockfilesIdle reports whether no tool runs and nothing is being saved.
func lockfilesIdle(m *App) bool {
	return m.refreshJob == nil && !m.ctx.Saving && !m.ctx.Reloading
}

// Five quick u presses on one npm project write each edit within 100ms of
// its key and run no tool: package-lock.json is behind until r.
func TestQuickUpdatesAreWrittenAtOnceAndRunNoTool(t *testing.T) {
	g, calls := quickWorkspace(t, 2*time.Second)
	for _, name := range quickPackages {
		took := g.pressU("web", name)
		t.Logf("u %s: written after %s", name, took.Round(time.Millisecond))
	}
	g.pumpFor("the saves", 10*time.Second, func() bool { return lockfilesIdle(g.m) })
	g.settle()
	if runs := runsIn(t, calls); len(runs) > 0 {
		t.Fatalf("npm ran %q", runs)
	}
	if g.m.refreshJob != nil || g.m.eco.refreshing != 0 {
		t.Fatal("a tool job started")
	}
	if hint := ecoLockfileHint([]*ecoProject{g.m.selectedEco()}); hint != "; lockfile behind, r restores" {
		t.Errorf("hint = %q", hint)
	}
}

// u inside the declared range runs no tool: the row says the lockfile is
// behind and that r makes the move, and r then runs npm once, a single
// command that makes the move as it installs.
func TestAnInRangeUpdateWaitsForOneRestoreCommand(t *testing.T) {
	g, calls := quickWorkspace(t, 0)
	g.pressU("web", "alpha")
	g.moveTo(quickMove)
	g.handleKey("u")
	g.pumpInstant("the move to wait", func() bool { return len(g.m.eco.moves) == 1 })
	g.pumpFor("the saves", 10*time.Second, func() bool { return lockfilesIdle(g.m) })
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
	g.pumpFor("the log", 5*time.Second, func() bool {
		logged := g.logged()
		return strings.Contains(logged, quickMove+" 1.5.0 waits for r") && strings.Contains(logged, "nothing ran yet")
	})

	g.handleKey("r")
	g.pumpFor("the restore", 20*time.Second, func() bool { return lockfilesIdle(g.m) })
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
	g, calls := quickWorkspace(t, 0)
	t.Setenv("GUGET_FAKE_TOOL_FAIL", "web")
	g.moveTo(quickMove)
	g.handleKey("u")
	g.pumpInstant("the move to wait", func() bool { return len(g.m.eco.moves) == 1 })
	g.handleKey("r")
	g.pumpFor("the restore", 20*time.Second, func() bool { return lockfilesIdle(g.m) })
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
	const npmTakes = 2 * time.Second
	g, _ := quickWorkspace(t, npmTakes)
	g.handleKey("r")
	g.pumpFor("npm to start", instantLimit(), func() bool { return g.m.refreshJob != nil })
	// A key that waits for npm takes about as long as npm. The limit is far
	// from that and leaves a busy machine room.
	const limit = npmTakes / 4
	timed := func(what string, key ui.Key) ui.Effect {
		t.Helper()
		start := time.Now()
		effect := g.m.HandleEvent(ui.KeyPress(key))
		if took := time.Since(start); took > limit {
			t.Errorf("%s took %s while npm ran", what, took)
		}
		return effect
	}
	before := g.m.packages.cursor
	g.run(timed("down", ui.Key{Code: ui.KeyDown}))
	if g.m.packages.cursor == before {
		t.Error("down did not move the cursor while npm ran")
	}
	g.run(timed("?", ui.Key{Code: '?', Text: "?"}))
	if !g.m.help.active {
		t.Error("? did not open help while npm ran")
	}
	g.run(timed("esc", ui.Key{Code: ui.KeyEscape}))
	if g.m.help.active || g.m.refreshJob == nil || g.m.refreshJob.stopping {
		t.Error("esc in help did not close it, or stopped npm")
	}
	if effect := timed("q", ui.Key{Code: 'q', Text: "q"}); effect == nil {
		t.Error("q did nothing while npm ran")
	} else if _, quit := effect().(ui.QuitEvent); !quit {
		t.Error("q did not quit while npm ran")
	}
	g.run(timed("esc", ui.Key{Code: ui.KeyEscape}))
	if g.m.refreshJob == nil || !g.m.refreshJob.stopping {
		t.Fatal("esc did not stop npm")
	}
	g.pumpFor("the stop", 10*time.Second, func() bool { return g.m.refreshJob == nil })
	if !strings.HasPrefix(g.m.ctx.StatusLine, "■ Stopped") {
		t.Errorf("status %q", g.m.ctx.StatusLine)
	}
}

// An edit to another project does not wait for the first project's
// restore: it is written at once, and runs nothing.
func TestAnotherProjectsEditDoesNotWaitForTheRestore(t *testing.T) {
	g, calls := quickWorkspace(t, 2*time.Second)
	g.handleKey("r")
	g.pumpFor("npm to start", instantLimit(), func() bool { return g.m.refreshJob != nil })
	g.selectProjectFast("api")
	took := g.pressU("api", "alpha")
	t.Logf("api's edit written after %s", took.Round(time.Millisecond))
	if g.m.refreshJob == nil {
		t.Fatal("web's npm run ended before api's edit; the test proves nothing")
	}
	g.pumpFor("the restore", 20*time.Second, func() bool { return lockfilesIdle(g.m) })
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
