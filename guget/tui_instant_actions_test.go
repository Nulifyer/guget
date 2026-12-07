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
// once, whatever the package manager is doing; the lockfile commands run in
// the background, one run per lockfile for all the edits made meanwhile.
// The package manager here is the recording fake, slowed to 2 seconds a
// run, as npm takes a second or two.

// quickPackages are web's dependencies, each declared at ^1.0.0 and locked
// at 1.0.0 on a registry whose latest is 2.0.0: u moves each range to
// ^2.0.0, a manifest edit.
var quickPackages = []string{"alpha", "bravo", "charlie", "delta", "echo"}

// quickMove is a dependency of web declared at ^1.0.0 and locked at 1.0.0
// whose latest is 1.5.0: u moves its lockfile alone, with npm update.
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
	g.pumpFor(name+"'s edit", instantLimit(), func() bool {
		return strings.Contains(readFile(g.t, manifest), fmt.Sprintf("%q: \"^2.0.0\"", name))
	})
	return time.Since(start)
}

// lockfilesIdle reports whether no lockfile command runs or waits.
func lockfilesIdle(m *App) bool {
	return m.refreshJob == nil && len(m.lockWaiting) == 0 && !m.ctx.Saving && !m.ctx.Reloading
}

// Five quick u presses on one npm project write each edit within 100ms of
// its key while npm takes 2 seconds a run, and npm runs at most twice: once
// for the first edit, and once for the four made while it ran. The log says
// which edits the second run brought along.
func TestQuickUpdatesAreWrittenAtOnceAndShareTheLockfileRun(t *testing.T) {
	g, calls := quickWorkspace(t, 2*time.Second)
	for _, name := range quickPackages {
		took := g.pressU("web", name)
		t.Logf("u %s: written after %s", name, took.Round(time.Millisecond))
	}
	if runs := runsIn(t, calls); len(runs) > 1 {
		t.Fatalf("npm ran %d times before the edits were written: %q", len(runs), runs)
	}
	g.pumpFor("the lockfile runs", 20*time.Second, func() bool { return lockfilesIdle(g.m) })
	runs := runsIn(t, calls)
	if len(runs) > 2 {
		t.Fatalf("npm ran %d times, want at most 2:\n%s", len(runs), strings.Join(runs, "\n"))
	}
	for _, run := range runs {
		if run != "web: npm install --package-lock-only --ignore-scripts --no-audit --no-fund" {
			t.Errorf("npm ran %q", run)
		}
	}
	logged := g.logged()
	if !strings.Contains(logged, "Brings the lockfile along for bravo, charlie, delta and echo") {
		t.Errorf("the log does not say which edits the second run covered:\n%s", logged)
	}
	if !strings.Contains(g.m.ctx.StatusLine, "Updated package-lock.json for bravo, charlie, delta and echo") {
		t.Errorf("status %q", g.m.ctx.StatusLine)
	}
}

// A lockfile-only move pressed while npm runs joins the next run with the
// edits, and the log names it by its package, as it names them.
func TestALockfileMoveJoinsTheNextRunByName(t *testing.T) {
	g, calls := quickWorkspace(t, time.Second)
	g.pressU("web", "alpha")
	g.pumpFor("npm to start", instantLimit(), func() bool { return g.m.refreshJob != nil })
	g.moveTo(quickMove)
	g.handleKey("u")
	g.pumpFor("the move to wait", instantLimit(), func() bool { return len(g.m.lockWaiting) == 1 })
	g.pressU("web", "bravo")
	g.pumpFor("the lockfile runs", 20*time.Second, func() bool { return lockfilesIdle(g.m) })
	runs := runsIn(t, calls)
	want := []string{
		"web: npm install --package-lock-only --ignore-scripts --no-audit --no-fund",
		"web: npm update " + quickMove + " --package-lock-only --ignore-scripts --no-save --no-audit --no-fund",
		"web: npm install --package-lock-only --ignore-scripts --no-audit --no-fund",
	}
	if !slices.Equal(runs, want) {
		t.Errorf("npm ran:\n%s\nwant:\n%s", strings.Join(runs, "\n"), strings.Join(want, "\n"))
	}
	if logged := g.logged(); !strings.Contains(logged, "Brings the lockfile along for "+quickMove+" and bravo\n") {
		t.Errorf("the log does not name the move by its package:\n%s", logged)
	}
	if want := "✓ Updated package-lock.json for " + quickMove + " and bravo"; !strings.HasPrefix(g.m.ctx.StatusLine, want) {
		t.Errorf("status %q, want %q", g.m.ctx.StatusLine, want)
	}
}

// While npm runs, the keys answer at once: the cursor moves, help opens and
// esc closes it, the log opens, q quits; esc on the main view stops npm.
func TestKeysAnswerWhileTheLockfileUpdates(t *testing.T) {
	g, _ := quickWorkspace(t, 2*time.Second)
	g.pressU("web", "alpha")
	g.pumpFor("npm to start", instantLimit(), func() bool { return g.m.refreshJob != nil })
	timed := func(what string, key ui.Key) ui.Effect {
		t.Helper()
		start := time.Now()
		effect := g.m.HandleEvent(ui.KeyPress(key))
		if took := time.Since(start); took > instantLimit() {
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
	if !strings.HasPrefix(g.m.ctx.StatusLine, "■ Stopped npm install") {
		t.Errorf("status %q", g.m.ctx.StatusLine)
	}
}

// An edit to another project does not wait for the first project's npm:
// it is written at once, and its lockfile follows.
func TestAnotherProjectsEditDoesNotWaitForTheLockfile(t *testing.T) {
	g, calls := quickWorkspace(t, 2*time.Second)
	g.pressU("web", "alpha")
	g.pumpFor("npm to start", instantLimit(), func() bool { return g.m.refreshJob != nil })
	g.selectProjectFast("api")
	took := g.pressU("api", "alpha")
	t.Logf("api's edit written after %s", took.Round(time.Millisecond))
	if g.m.refreshJob == nil {
		t.Fatal("web's npm run ended before api's edit; the test proves nothing")
	}
	g.pumpFor("the lockfile runs", 20*time.Second, func() bool { return lockfilesIdle(g.m) })
	want := "web: npm install --package-lock-only --ignore-scripts --no-audit --no-fund\napi: npm install --package-lock-only --ignore-scripts --no-audit --no-fund"
	if runs := strings.Join(runsIn(t, calls), "\n"); runs != want {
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

// A lockfile run that brought several edits along and failed names each
// package it included, and the edits stay saved.
func TestACoalescedLockfileFailureNamesEveryPackage(t *testing.T) {
	g, calls := quickWorkspace(t, time.Second)
	t.Setenv("GUGET_FAKE_TOOL_FAIL_FROM", "2") // the second run fails
	g.pressU("web", "alpha")
	g.pumpFor("npm to start", instantLimit(), func() bool { return g.m.refreshJob != nil })
	g.pressU("web", "bravo")
	g.pressU("web", "charlie")
	g.pumpFor("the lockfile runs", 20*time.Second, func() bool { return lockfilesIdle(g.m) })
	if runs := runsIn(t, calls); len(runs) != 2 {
		t.Fatalf("npm ran %q", runs)
	}
	status := g.m.ctx.StatusLine
	if !g.m.ctx.StatusIsErr || !strings.HasPrefix(status, "✗ bravo and charlie saved, lockfile not updated: npm install failed") {
		t.Errorf("status %q", status)
	}
	manifest := readFile(t, filepath.Join(g.root, "web", "package.json"))
	for _, name := range []string{"alpha", "bravo", "charlie"} {
		if !strings.Contains(manifest, fmt.Sprintf("%q: \"^2.0.0\"", name)) {
			t.Errorf("%s's edit did not stay:\n%s", name, manifest)
		}
	}
	if logged := g.logged(); !strings.Contains(logged, "bravo and charlie saved, lockfile not updated") {
		t.Errorf("the log does not name the packages:\n%s", logged)
	}
}
