package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/toolrun"
	ui "github.com/nulifyer/guget/internal/ui"
	spinner "github.com/nulifyer/guget/internal/ui/spinner"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// The test binary doubles as a fake package manager: installed on PATH
// under a tool's name, it runs the mode GUGET_FAKE_TOOL names instead of
// the tests.
func init() {
	switch os.Getenv("GUGET_FAKE_TOOL") {
	case "":
		return
	case "hang":
		fmt.Println("resolving the dependency tree...")
		if ready := os.Getenv("GUGET_FAKE_TOOL_READY"); ready != "" {
			os.WriteFile(ready, nil, 0o644)
		}
		time.Sleep(time.Hour)
	case "fail":
		for i := 1; i <= 60; i++ {
			fmt.Fprintf(os.Stderr, "npm error line %d\n", i)
		}
		os.Exit(1)
	case "touch-lockfile":
		// Rewrite package-lock.json in the working directory, as npm
		// install does: a new revision of the same JSON.
		data, err := os.ReadFile("package-lock.json")
		if err != nil || os.WriteFile("package-lock.json", append(data, '\n'), 0o644) != nil {
			os.Exit(2)
		}
	case "record":
		// One line per run in GUGET_FAKE_TOOL_LOG: the directory, a tab,
		// and the command line. A run in the folder GUGET_FAKE_TOOL_FAIL
		// names then fails; one in GUGET_FAKE_TOOL_HANG hangs. Any other
		// waits until the file GUGET_FAKE_TOOL_GATE names exists, fails
		// when it is run number GUGET_FAKE_TOOL_FAIL_FROM or later or its
		// line holds GUGET_FAKE_TOOL_REFUSE, and otherwise makes the
		// lockfile moves Cargo and uv are given, prints the file GUGET_FAKE_TOOL_OUTPUT names, a tool's
		// captured output, and succeeds.
		dir, _ := os.Getwd()
		line := dir + "\t" + strings.Join(append([]string{strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe")}, os.Args[1:]...), " ") + "\n"
		f, err := os.OpenFile(os.Getenv("GUGET_FAKE_TOOL_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			os.Exit(2)
		}
		f.WriteString(line)
		f.Close()
		switch filepath.Base(dir) {
		case os.Getenv("GUGET_FAKE_TOOL_FAIL"):
			fmt.Fprintln(os.Stderr, "npm error code E500")
			os.Exit(1)
		case os.Getenv("GUGET_FAKE_TOOL_HANG"):
			time.Sleep(time.Hour)
		}
		if gate := os.Getenv("GUGET_FAKE_TOOL_GATE"); gate != "" {
			for range 24000 { // two minutes, should the test die first
				if _, err := os.Stat(gate); err == nil {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
		if from, err := strconv.Atoi(os.Getenv("GUGET_FAKE_TOOL_FAIL_FROM")); err == nil {
			if data, _ := os.ReadFile(os.Getenv("GUGET_FAKE_TOOL_LOG")); strings.Count(string(data), "\n") >= from {
				fmt.Fprintln(os.Stderr, "npm error code ERESOLVE")
				os.Exit(1)
			}
		}
		if refuse := os.Getenv("GUGET_FAKE_TOOL_REFUSE"); refuse != "" && strings.Contains(line, refuse) {
			fmt.Fprintln(os.Stderr, "error: no solution found")
			os.Exit(1)
		}
		fakeLockfileMoves(os.Args[1:])
		if output := os.Getenv("GUGET_FAKE_TOOL_OUTPUT"); output != "" {
			data, _ := os.ReadFile(output)
			os.Stderr.Write(data)
		}
	}
	os.Exit(0)
}

// fakeLockfileMoves writes the exact versions args ask for into the
// lockfile in the working directory: cargo update -p name@old --precise
// new, and uv's --upgrade-package name==new.
func fakeLockfileMoves(args []string) {
	for i, arg := range args {
		file, name, version := "", "", ""
		if arg == "--precise" && i > 0 && i+1 < len(args) {
			file, version = "Cargo.lock", args[i+1]
			name, _, _ = strings.Cut(args[i-1], "@")
		} else if arg == "--upgrade-package" && i+1 < len(args) {
			file = "uv.lock"
			name, version, _ = strings.Cut(args[i+1], "==")
		}
		data, err := os.ReadFile(file)
		if err != nil || version == "" {
			continue
		}
		entry := regexp.MustCompile(`(name = "` + regexp.QuoteMeta(name) + `"\nversion = )"[^"]*"`)
		os.WriteFile(file, entry.ReplaceAll(data, []byte(`${1}"`+version+`"`)), 0o644)
	}
}

// installFakeTool puts the test binary on PATH as name, running mode.
func installFakeTool(t *testing.T, name, mode string) {
	t.Helper()
	dir := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, name)
	if runtime.GOOS == "windows" {
		target += ".exe"
		data, err := os.ReadFile(self)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, data, 0o755); err != nil {
			t.Fatal(err)
		}
	} else if err := os.Symlink(self, target); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GUGET_FAKE_TOOL", mode)
}

// fakeClock is a clock tests move by hand.
type fakeClock struct{ offset atomic.Int64 }

var fakeClockBase = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

func (c *fakeClock) now() time.Time          { return fakeClockBase.Add(time.Duration(c.offset.Load())) }
func (c *fakeClock) advance(d time.Duration) { c.offset.Add(int64(d)) }
func footerText(m *App) string               { return text.Strip(m.renderFooter()) }
func statusRow(m *App) string                { return strings.TrimRight(strings.Split(footerText(m), "\n")[1], " ") }
func (g *goldenApp) logged() string          { return g.m.logPlainText() }
func (g *goldenApp) statusRow() string       { return statusRow(g.m) }
func (g *goldenApp) handleKey(key string)    { g.handle(ui.KeyPress(goldenKey(key))) }
func (g *goldenApp) pumpUntil(what string, within time.Duration, done func() bool) {
	g.t.Helper()
	deadline := time.After(within)
	for !done() {
		select {
		case e := <-g.events:
			g.handle(e)
		case <-time.After(20 * time.Millisecond):
		case <-deadline:
			g.t.Fatalf("%s did not happen within %s; status row %q; log:\n%s", what, within, g.statusRow(), g.logged())
		}
	}
}

// captureAppLog sends the log to the app's log panel, at info level as the
// TUI does, for the rest of the test.
func captureAppLog(t *testing.T, g *goldenApp) {
	t.Helper()
	saved := logging.Current()
	t.Cleanup(func() { logging.Restore(saved) })
	buf := &logBuffer{mirror: io.Discard}
	buf.send = func(e ui.Event) {
		select {
		case g.events <- e:
		case <-g.m.lifecycle.Done():
		}
	}
	logging.SetOutput(buf)
	logging.SetLevel(logging.LevelInfo)
}

// A restore (npm install) that hangs must leave the TUI usable: the footer says
// what runs, for how long, and how to stop it; the keys still move the
// selection; esc stops the tool and says so; a run past the time limit ends
// with a timeout and a log entry. A failure's output tail reaches the log
// panel.
func TestLongLockfileUpdateStaysResponsiveAndCanBeStopped(t *testing.T) {
	newApp := func(t *testing.T, mode string) (*goldenApp, *fakeClock) {
		root := filepath.Join(t.TempDir(), "golden-npm")
		writeGoldenNPMWorkspace(t, root)
		installFakeTool(t, "npm", mode)
		g := newGoldenApp(t, root, 100, 30)
		captureAppLog(t, g)
		g.selectProject("@golden/web")
		clock := &fakeClock{}
		g.m.clock = clock.now
		return g, clock
	}

	t.Run("stop", func(t *testing.T) {
		g, clock := newApp(t, "hang")
		// The tool marks when it has started, and esc waits for that, as
		// a user who watches it run does. Pressed at once, esc stops the
		// run before the tool starts: the run lasts no measurable time
		// (none at all on Windows, whose clock moves in steps of up to
		// 16ms), and the status then names no time.
		ready := filepath.Join(t.TempDir(), "ready")
		t.Setenv("GUGET_FAKE_TOOL_READY", ready)
		g.handleKey("R")
		status := g.statusRow()
		if !strings.Contains(status, "npm install --no-audit --no-fund · package.json") {
			t.Fatalf("the footer does not say what runs: %q", status)
		}
		clock.advance(12 * time.Second)
		status = g.statusRow()
		hint := strings.Contains(status, "esc to stop · l for logs") || strings.Contains(status, "esc stop · l logs")
		if !strings.Contains(status, "npm install") || !strings.Contains(status, "12s") || !hint {
			t.Fatalf("the footer lacks the elapsed time or the hint: %q", status)
		}

		// Navigation works while the tool runs.
		before := g.m.packages.cursor
		g.handleKey("down")
		if g.m.packages.cursor == before {
			t.Fatal("down did not move the selection while the tool ran")
		}
		g.handleKey("up")
		if g.m.packages.cursor != before {
			t.Fatal("up did not move the selection back")
		}

		g.pumpUntil("npm to start", 15*time.Second, func() bool {
			_, err := os.Stat(ready)
			return err == nil
		})
		g.handleKey("esc")
		if !strings.Contains(g.statusRow(), "stopping…") {
			t.Fatalf("the footer does not show the stop: %q", g.statusRow())
		}
		g.pumpUntil("the stop", 15*time.Second, func() bool { return g.m.refreshJob == nil })
		if g.m.ctx.StatusIsErr || !strings.HasPrefix(g.m.ctx.StatusLine, "■ Stopped npm install (package.json) after ") {
			t.Fatalf("status %q", g.m.ctx.StatusLine)
		}
		logged := g.logged()
		for _, want := range []string{"R      restore all", "■ npm install", "stopped", "esc: stopping npm install --no-audit --no-fund (package.json)"} {
			if !strings.Contains(logged, want) {
				t.Fatalf("the log lacks %q:\n%s", want, logged)
			}
		}
		if header := strings.Split(logged, "\n")[0]; !strings.HasSuffix(header, "■") {
			t.Fatalf("the action does not end as stopped: %q", header)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		g, _ := newApp(t, "hang")
		// The tool marks when it has printed. A copy of the test binary
		// takes longer than 300ms to start on Windows, so the limit there
		// is longer; the output check is skipped when a slow start still
		// used up the limit before the tool said anything.
		ready := filepath.Join(t.TempDir(), "ready")
		t.Setenv("GUGET_FAKE_TOOL_READY", ready)
		limit := 300 * time.Millisecond
		if runtime.GOOS == "windows" {
			limit = 3 * time.Second
		}
		timedOut := "Restoring golden-npm timed out after " + toolrun.FormatDuration(limit) + " (tool-timeout setting)"
		g.m.toolTimeout = limit
		g.handleKey("R")
		g.pumpUntil("the timeout", 15*time.Second, func() bool { return g.m.refreshJob == nil })
		if !g.m.ctx.StatusIsErr || g.m.ctx.StatusLine != "✗ "+timedOut+"; l for logs" {
			t.Fatalf("status %q", g.m.ctx.StatusLine)
		}
		logged := g.logged()
		if !strings.Contains(logged, "⏱ npm install") || !strings.Contains(logged, timedOut) || strings.Contains(logged, "l for logs") {
			t.Fatalf("log:\n%s", logged)
		}
		// What the tool printed before the limit reaches the log.
		if _, err := os.Stat(ready); err != nil {
			t.Logf("the tool printed nothing within the limit; not checking its output")
		} else if !strings.Contains(logged, "resolving the dependency tree...") {
			t.Fatalf("the log lacks the tool's output:\n%s", logged)
		}
	})

	t.Run("failure", func(t *testing.T) {
		g, _ := newApp(t, "fail")
		g.handleKey("R")
		g.pumpUntil("the failure", 15*time.Second, func() bool { return g.m.refreshJob == nil })
		// The status names the first line of the output that reports the
		// error.
		if g.m.ctx.StatusLine != "✗ Restoring golden-npm failed (line 21); l for logs" {
			t.Fatalf("status %q", g.m.ctx.StatusLine)
		}
		g.pumpUntil("the log entry", 5*time.Second, func() bool { return strings.Contains(g.logged(), "npm error line 60") })
		g.handleKey("l")
		g.m.refreshLogView()
		panel := text.Strip(g.m.log.vp.GetContent())
		for _, want := range []string{"✗ npm install", "exit 1", "npm error line 21", "npm error line 60"} {
			if !strings.Contains(panel, want) {
				t.Errorf("the log panel lacks %q:\n%s", want, panel)
			}
		}
		if strings.Contains(panel, "npm error line 20\n") {
			t.Errorf("the log panel shows more than the last %d lines:\n%s", toolrun.TailLines, panel)
		}
	})
}

// The footer while commands run, at 80 columns.
func TestToolJobFooter(t *testing.T) {
	initTheme("auto-dark", false)
	m, _, _ := newActionTestApp(t, "")
	m.HandleEvent(ui.ResizeEvent{Width: 80, Height: 24})
	clock := &fakeClock{}
	m.clock = clock.now
	job, _, _ := m.startToolJob("restore", 1, "dotnet restore", "App.csproj")
	m.restoreJob, m.ctx.Restoring = job, true
	clock.advance(time.Second)
	if got := statusRow(m); got != "  ⠋ dotnet restore · App.csproj" {
		t.Errorf("1 step at 1s: %q", got)
	}
	endToolJob(&m.restoreJob)
	m.ctx.Restoring = false

	job, _, _ = m.startToolJob("restore", 3, "npm install --package-lock-only --ignore-scripts --no-audit --no-fund", "web/package-lock.json")
	m.refreshJob, m.eco.refreshing = job, 3
	m.handleToolStep(toolStepMsg{job: job.id, step: 2, command: "npm install --package-lock-only --ignore-scripts --no-audit --no-fund", target: "web/package-lock.json"})
	clock.advance(12 * time.Second)
	got := statusRow(m)
	if got != "  ⠋ 2/3 npm install · web/package-lock.json · 12s · esc to stop · l for logs" {
		t.Errorf("3 steps at 12s: %q", got)
	}
	for _, line := range strings.Split(footerText(m), "\n") {
		if text.StringWidth(line) > 80 {
			t.Errorf("footer row is %d cells: %q", text.StringWidth(line), line)
		}
	}
	m.ctx.Width = 140
	if got := statusRow(m); !strings.Contains(got, "2/3 npm install --package-lock-only --ignore-scripts --no-audit --no-fund · web/package-lock.json · 12s · esc to stop · l for logs") {
		t.Errorf("wide footer: %q", got)
	}
	m.ctx.Width = 80
	m.stopToolJobs()
	if got := statusRow(m); got != "  ⠋ 2/3 npm install · web/package-lock.json · stopping…" {
		t.Errorf("stopping: %q", got)
	}

	for _, test := range []struct {
		name  string
		got   func() (string, bool)
		want  string
		isErr bool
	}{
		{"stopped", func() (string, bool) {
			return lockfileRefreshSummary(lockfilesRefreshedMsg{planned: 3, runs: 1, done: 1, stopped: true, stoppedCommand: "npm install --package-lock-only", stoppedTarget: "web/package-lock.json", stoppedAfter: 12400 * time.Millisecond})
		}, "■ Stopped npm install (web/package-lock.json) after 12s; 1 of 3 done", false},
		{"timed out", func() (string, bool) {
			return lockfileRefreshSummary(lockfilesRefreshedMsg{runs: 1, failed: 1, only: "package-lock.json", err: errors.New("x"), timedOut: "package-lock.json", timeout: 10 * time.Minute})
		}, "✗ Updating package-lock.json timed out after 10m (tool-timeout setting); l for logs", true},
		{"failed", func() (string, bool) {
			return lockfileRefreshSummary(lockfilesRefreshedMsg{runs: 1, failed: 1, only: "package-lock.json", err: errors.New("exit status 1")})
		}, "✗ Updating package-lock.json failed; l for logs", true},
		{"restore stopped", func() (string, bool) {
			return restoreSummary(restoreResultMsg{planned: 3, projects: 2, done: 1, stopped: true, stoppedCommand: "dotnet restore", stoppedTarget: "Api.csproj", stoppedAfter: 3 * time.Second})
		}, "■ Stopped dotnet restore (Api.csproj) after 3s; 1 of 3 projects restored", false},
		{"restore stopped within a second", func() (string, bool) {
			return restoreSummary(restoreResultMsg{planned: 1, projects: 1, stopped: true, stoppedCommand: "dotnet restore", stoppedTarget: "Api.csproj", stoppedAfter: 850 * time.Millisecond})
		}, "■ Stopped dotnet restore (Api.csproj) after 850ms", false},
		{"restore timed out", func() (string, bool) {
			return restoreSummary(restoreResultMsg{projects: 1, failed: 1, err: errors.New("x"), timedOut: "Api.csproj", timeout: 10 * time.Minute})
		}, "✗ Restore of Api.csproj timed out after 10m (tool-timeout setting); l for logs", true},
	} {
		if got, isErr := test.got(); got != test.want || isErr != test.isErr {
			t.Errorf("%s: %q, %v; want %q, %v", test.name, got, isErr, test.want, test.isErr)
		}
	}
}

// The spinner says something is happening, so it turns in every busy state,
// whatever the motion settings.
func TestSpinnerTurnsInEveryBusyState(t *testing.T) {
	initTheme("auto-dark", false)
	for _, state := range []struct {
		name    string
		prepare func(m *App)
		overlay bool
	}{
		{"restore", func(m *App) {
			m.restoreJob, _, _ = m.startToolJob("restore", 1, "dotnet restore", "App.csproj")
			m.ctx.Restoring = true
		}, false},
		{"lockfile update", func(m *App) {
			m.refreshJob, _, _ = m.startToolJob("restore", 2, "npm install", "package-lock.json")
			m.eco.refreshing = 2
		}, false},
		{"restore without a job", func(m *App) { m.ctx.Restoring, m.restoringProjects = true, 2 }, false},
		{"lockfile update without a job", func(m *App) { m.eco.refreshing = 1 }, false},
		{"save", func(m *App) { m.ctx.Saving, m.savingSince = true, m.timeNow().Add(-time.Minute) }, false},
		{"reload", func(m *App) { m.ctx.Reloading = true }, false},
		{"settle", func(m *App) {
			m.HandleEvent(uKey)
			m.settles.since = m.timeNow().Add(-time.Minute)
		}, false},
		{"package metadata", func(m *App) { m.ctx.StatusLine, m.ctx.LoadingTotal, m.ctx.LoadingDone = "", 4, 1 }, false},
		{"dependency tree", func(m *App) { m.depTree = newDepTreeOverlay(m, "Tree", true) }, true},
		// The detail panel's text is built when the selection changes;
		// its spinner must still turn while the row's data loads.
		{"package detail", func(m *App) {
			m.packages.rows[m.packages.cursor].loading = true
			m.ctx.StatusLine = "✓ ready"
			m.refreshDetail()
		}, true},
		{"transitive vulnerability check", func(m *App) {
			m.depTree = newDepTreeOverlay(m, "Tree", true)
			m.handleEcoTreeReady(ecoTreeReadyMsg{
				requestID: m.depTree.requestID,
				render:    func(int) string { return m.transitiveCheckingLine() + "\n\ntree" },
				next:      func() ui.Event { return nil },
			})
		}, true},
		{"search", func(m *App) {
			m.openSearch()
			m.search.loading = true
		}, true},
	} {
		t.Run(state.name, bubble(func(t *testing.T) {
			m, _, _ := newActionTestApp(t, "")
			m.HandleEvent(ui.ResizeEvent{Width: 120, Height: 30})
			state.prepare(m)
			view := func() string {
				if state.overlay {
					return text.Strip(m.Render().Content)
				}
				return statusRow(m)
			}
			seen := map[string]bool{}
			for range len(spinner.Dot) {
				frame := view()
				if !strings.ContainsAny(frame, strings.Join(spinner.Dot, "")) {
					t.Fatalf("no spinner in %q", frame)
				}
				seen[frame] = true
				m.HandleEvent(spinner.TickMsg{})
			}
			if len(seen) != len(spinner.Dot) {
				t.Fatalf("%d different frames over %d ticks", len(seen), len(spinner.Dot))
			}
		}))
	}
}

// Esc quits when nothing runs, and stops what runs otherwise.
func TestEscStopsRunningCommandsBeforeQuitting(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m.lifecycle = ctx
	job, jobCtx, _ := m.startToolJob("restore", 1, "dotnet restore", "App.csproj")
	m.restoreJob, m.ctx.Restoring = job, true
	m.queuedRestore = m.nugetProjects()
	if effect := m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEscape})); effect != nil {
		t.Fatal("esc returned an effect while a restore ran")
	}
	if jobCtx.Err() == nil || !job.stopping || m.queuedRestore != nil {
		t.Fatal("esc did not stop the restore and drop the queued one")
	}
	// A second esc while it stops does not quit.
	if effect := m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEscape})); effect != nil {
		t.Fatal("esc quit while the restore was stopping")
	}
	m.HandleEvent(restoreResultMsg{stopped: true, planned: 1, projects: 1, stoppedCommand: "dotnet restore", stoppedTarget: "App.csproj"})
	if m.restoreJob != nil || m.ctx.Restoring || m.ctx.StatusLine != "■ Stopped dotnet restore (App.csproj)" {
		t.Fatalf("after the stop: job %v status %q", m.restoreJob, m.ctx.StatusLine)
	}
	// Esc never quits: once nothing runs it clears the status row.
	if effect := m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEscape})); effect != nil || m.ctx.StatusLine != "" {
		t.Fatalf("esc after the stop: effect %v, status %q", effect != nil, m.ctx.StatusLine)
	}
	if effect := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'q'})); effect == nil {
		t.Fatal("q did not quit")
	} else if _, ok := effect().(ui.QuitEvent); !ok {
		t.Fatal("q did not quit")
	}
}

// While a command runs, the key row says esc stops and q quits from the
// first second, at 80 columns too, in every panel.
func TestKeyRowSaysEscStopsWhileCommandsRun(t *testing.T) {
	initTheme("auto-dark", true)
	for _, width := range []int{80, 120} {
		m, _, _ := newActionTestApp(t, "")
		m.ctx.Width, m.ctx.Height = width, 24
		m.relayout()
		idle := text.Strip(m.renderFooter())
		if !strings.Contains(idle, "q quit") || strings.Contains(idle, "esc") {
			t.Fatalf("%d columns idle footer:\n%s", width, idle)
		}
		height := len(strings.Split(idle, "\n"))
		job, _, _ := m.startToolJob("restore", 1, "dotnet restore", "App.csproj")
		m.restoreJob, m.ctx.Restoring = job, true
		for _, focus := range []focusPanel{focusProjects, focusPackages, focusDetail} {
			m.focus = focus
			footer := text.Strip(m.renderFooter())
			if !strings.Contains(footer, "esc stop · q quit") || len(strings.Split(footer, "\n")) != height {
				t.Fatalf("%d columns, focus %d, footer while running:\n%s", width, focus, footer)
			}
		}
	}
}

// User actions leave a history in the log panel at info level whatever the
// verbosity, while --log-file keeps the verbosity's level.
func TestLogPanelKeepsInfoWhileTheLogFileKeepsTheVerbosity(t *testing.T) {
	saved := logging.Current()
	defer logging.Restore(saved)
	var panel, file safeBuffer
	verbosity := logging.LevelWarn
	logging.SetLevel(max(verbosity, logging.LevelInfo))
	logging.SetOutput(io.MultiWriter(&panel, logging.LevelFilter(&file, verbosity)))
	logging.Info("Updating A to 2.0.0 (2 projects)")
	logging.Warn("Not updated: something")
	if got := panel.String(); !strings.Contains(got, "[INFO]") || !strings.Contains(got, "Updating A to 2.0.0 (2 projects)") || !strings.Contains(got, "[WARN]") {
		t.Fatalf("panel %q", got)
	}
	if got := file.String(); strings.Contains(got, "[INFO]") || !strings.Contains(got, "[WARN]") {
		t.Fatalf("log file %q", got)
	}
}

type safeBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *safeBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *safeBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// r runs dotnet restore through the same runner: the footer names it, and
// esc stops it.
func TestRestoreShowsItsCommandAndStopsOnEsc(t *testing.T) {
	initTheme("auto-dark", false)
	installFakeTool(t, "dotnet", "hang")
	ready := filepath.Join(t.TempDir(), "ready")
	t.Setenv("GUGET_FAKE_TOOL_READY", ready)
	m, _, _ := newActionTestApp(t, "")
	m.HandleEvent(ui.ResizeEvent{Width: 100, Height: 30})
	effect := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'r', Text: "r"}))
	if got := statusRow(m); !strings.Contains(got, "dotnet restore · App.csproj") {
		t.Fatalf("status row %q", got)
	}
	done := make(chan ui.Event, 1)
	go func() { done <- effect() }()
	for start := time.Now(); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Since(start) > hangLimit {
			t.Fatal("the tool did not start")
		}
	}
	m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEscape}))
	select {
	case result := <-done:
		m.HandleEvent(result)
	case <-time.After(hangLimit):
		t.Fatal("the restore did not stop")
	}
	if m.ctx.Restoring || m.restoreJob != nil || !strings.HasPrefix(m.ctx.StatusLine, "■ Stopped dotnet restore (App.csproj)") {
		t.Fatalf("restoring %v status %q", m.ctx.Restoring, m.ctx.StatusLine)
	}
}

// countingAdapter counts the edits an adapter plans.
type countingAdapter struct {
	ecosystem.Adapter
	updates atomic.Int32
}

func (a *countingAdapter) UpdateVersion(ctx context.Context, pending []edit.Change, project ecosystem.Project, index int, version string) (ecosystem.Update, error) {
	a.updates.Add(1)
	return a.Adapter.UpdateVersion(ctx, pending, project, index, version)
}

// An adapter reads the manifest to plan an edit, and LibMan's can ask its
// provider for a file list: the key handler leaves that to the effect, so
// a slow disk or network cannot freeze the TUI.
func TestEcosystemUpdatePlansOffTheEventLoop(t *testing.T) {
	m, root := newMixedEcosystemApp(t)
	counting := &countingAdapter{}
	for _, p := range m.eco.projects {
		if p.project.Ecosystem == ecosystem.NPM {
			counting.Adapter = p.adapter
			p.adapter = counting
		}
	}
	m.packages.cursor = rowNamed(t, m, "react")
	effect := afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'})))
	if effect == nil || !m.ctx.Saving || counting.updates.Load() != 0 {
		t.Fatalf("effect %v saving %v: the key handler planned %d edits", effect != nil, m.ctx.Saving, counting.updates.Load())
	}
	if again := afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'}))); again != nil {
		t.Fatal("a second update started while the first was planned")
	}
	result, ok := effect().(writeResultMsg)
	if !ok || result.err != nil || result.written != 1 || counting.updates.Load() != 1 {
		t.Fatalf("result %+v, %d edits planned", result, counting.updates.Load())
	}
	m.HandleEvent(result)
	if m.ctx.Saving || !strings.HasPrefix(m.ctx.StatusLine, "✓ Updated react to 19.0.0") {
		t.Fatalf("saving %v status %q", m.ctx.Saving, m.ctx.StatusLine)
	}
	if data, _ := os.ReadFile(filepath.Join(root, "ClientApp", "package.json")); !strings.Contains(string(data), `"react": "^19.0.0"`) {
		t.Fatalf("package.json:\n%s", data)
	}

	// A refusal found while planning arrives as a status, and nothing is
	// written.
	m.HandleEvent(writeResultMsg{refused: "Not updated", problem: "libman.json names a file 3.7.1 does not have"})
	if !m.ctx.StatusIsErr || m.ctx.StatusLine != "▲ Not updated: libman.json names a file 3.7.1 does not have" {
		t.Fatalf("refusal status %q", m.ctx.StatusLine)
	}
}

// Esc's stop drops the queued changes too; the stop's summary says so and
// names them when they fit, not only the log.
func TestEscStopSaysWhichQueuedChangesItDropped(t *testing.T) {
	for _, tc := range []struct {
		width int
		want  string
	}{
		{140, "■ Stopped dotnet restore (App.csproj) · 1 queued change dropped (A)"},
		{60, "■ Stopped dotnet restore (App.csproj) · 1 queued change dropped"},
	} {
		m, _, _ := newActionTestApp(t, "")
		m.HandleEvent(ui.ResizeEvent{Width: 140, Height: 40})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		m.lifecycle = ctx
		job, _, _ := m.startToolJob("restore", 1, "dotnet restore", "App.csproj")
		m.restoreJob, m.ctx.Restoring = job, true
		m.selectPackageByName("A")
		m.queueUpdate(selectedRow(m), scopeSelected)
		if got := m.queuedNames(); len(got) != 1 {
			t.Fatalf("queue %v, want A", got)
		}
		m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEscape}))
		m.HandleEvent(ui.ResizeEvent{Width: tc.width, Height: 40})
		m.HandleEvent(restoreResultMsg{stopped: true, planned: 1, projects: 1, stoppedCommand: "dotnet restore", stoppedTarget: "App.csproj"})
		if m.ctx.StatusLine != tc.want {
			t.Errorf("%d columns: status %q, want %q", tc.width, m.ctx.StatusLine, tc.want)
		}
		if m.droppedOnStop != nil {
			t.Errorf("the dropped changes outlive the summary: %v", m.droppedOnStop)
		}
	}
}

// At 80 columns the stop summary of several jobs is cut in its middle; the
// dropped changes come right after what was stopped, so they stay.
func TestDroppedChangesSurviveANarrowStopSummary(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	m.HandleEvent(ui.ResizeEvent{Width: 80, Height: 24})
	failed := restoreOutcome(restoreResultMsg{projects: 2, done: 1, failed: 1, err: errors.New("exit status 1"), failedNames: []string{"Api.Tests.csproj"}})
	m.jobBatch = &jobBatch{since: m.timeNow(), outcomes: []jobOutcome{failed}}
	m.droppedOnStop = []string{"Newtonsoft.Json"}
	stopped := lockfileOutcome(lockfilesRefreshedMsg{runs: 3, planned: 3, stopped: true, stoppedCommand: "npm install", stoppedTarget: "src/client/package-lock.json", stoppedAfter: 11 * time.Second}, "■ Stopped npm install", false)
	m.finishJob(stopped)
	if !strings.Contains(m.ctx.StatusLine, "1 queued change dropped") || !strings.HasPrefix(m.ctx.StatusLine, "■ Stopped") {
		t.Errorf("status %q", m.ctx.StatusLine)
	}
}

// At 140 columns the stop summary with a dropped change fits whole: the
// summary makes room for the dropped note rather than the row cutting a
// word (Linux review N3: "0 of 3 projects resto…").
func TestStopSummaryMakesRoomForTheDroppedChange(t *testing.T) {
	m, _ := shownApp(t) // several ecosystems: the row shares its width with the filter
	m.HandleEvent(ui.ResizeEvent{Width: 140, Height: 40})
	failed := restoreOutcome(restoreResultMsg{projects: 2, done: 1, failed: 1, err: errors.New("exit status 1"), failedNames: []string{"Shop.Api.Tests.csproj"}})
	m.jobBatch = &jobBatch{since: m.timeNow(), outcomes: []jobOutcome{failed}}
	m.droppedOnStop = []string{"Newtonsoft.Json"}
	stopped := lockfileOutcome(lockfilesRefreshedMsg{runs: 3, planned: 3, allRestore: true, stopped: true, stoppedCommand: "npm install --no-audit --no-fund", stoppedTarget: "src/client/package-lock.json", stoppedAfter: 63 * time.Second}, "■ Stopped npm install", false)
	m.finishJob(stopped)
	status := m.ctx.StatusLine
	if strings.Contains(status, "…") || !strings.Contains(status, "1 queued change dropped") || !strings.HasSuffix(status, "l for logs") {
		t.Errorf("status %q", status)
	}
	if w := text.StringWidth(status); w > m.statusRoom() {
		t.Errorf("status is %d wide, room %d: %q", w, m.statusRoom(), status)
	}
}

// With two jobs, the running line names the other one when it fits, and
// counts it when it does not.
func TestRunningLineNamesTheOtherJob(t *testing.T) {
	initTheme("auto-dark", false)
	m, _, _ := newActionTestApp(t, "")
	m.HandleEvent(ui.ResizeEvent{Width: 140, Height: 24})
	clock := &fakeClock{}
	m.clock = clock.now
	m.beginJobBatch()
	m.restoreJob, _, _ = m.startToolJob("restore", 2, "dotnet restore Api.csproj", "Api.csproj")
	m.ctx.Restoring = true
	m.refreshJob, _, _ = m.startToolJob("restore", 1, "npm install --package-lock-only --ignore-scripts --no-audit --no-fund", "web/package-lock.json")
	m.eco.refreshing = 1
	if got := statusRow(m); !strings.Contains(got, "dotnet restore") || !strings.Contains(got, "+1 more running: npm install") {
		t.Errorf("140 columns: %q", got)
	}
	clock.advance(jobAlternate)
	if got := statusRow(m); !strings.Contains(got, "npm install") || !strings.Contains(got, "+1 more running: dotnet restore") {
		t.Errorf("140 columns, the other job's turn: %q", got)
	}
	m.HandleEvent(ui.ResizeEvent{Width: 70, Height: 24})
	if got := statusRow(m); !strings.Contains(got, "+1 more running") || strings.Contains(got, "running: ") {
		t.Errorf("70 columns: %q", got)
	}
}
