package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/history"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// syncBuffer is a log file the logger and the event loop write together.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// newHistoryApp is the golden npm workspace with npm faked in mode, its log
// captured as the TUI captures it and its log file in a buffer.
func newHistoryApp(t *testing.T, mode string) (*goldenApp, *fakeClock, *syncBuffer) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "golden-npm")
	writeGoldenNPMWorkspace(t, root)
	installFakeTool(t, "npm", mode)
	if mode == "record" {
		t.Setenv("GUGET_FAKE_TOOL_LOG", filepath.Join(t.TempDir(), "runs.log"))
	}
	g := newGoldenApp(t, root, 120, 40)
	captureAppLog(t, g)
	file := &syncBuffer{}
	g.m.logFile = file
	g.selectProject("@golden/web")
	clock := &fakeClock{}
	g.m.clock = clock.now
	return g, clock, file
}

// actionEntries are the actions of the log, oldest first.
func actionEntries(m *App) []history.View {
	var views []history.View
	for _, entry := range m.ctx.Log {
		if entry.action != nil {
			views = append(views, entry.action.View())
		}
	}
	return views
}

// R with a failing command is one entry of the history: R, what it does,
// the command nested under it with its exit status and the tool's last
// output, and the status row's summary without its pointer to the log.
// The log file gets the same entry.
func TestRWithAFailureIsOneHistoryEntry(t *testing.T) {
	g, _, file := newHistoryApp(t, "fail")
	g.handleKey("R")
	g.pumpUntil("the failure", 15*time.Second, func() bool { return g.m.refreshJob == nil })
	actions := actionEntries(g.m)
	if len(actions) != 1 {
		t.Fatalf("%d actions:\n%s", len(actions), g.logged())
	}
	a := actions[0]
	if a.Key != "R" || a.Title != "restore all" || a.Outcome != history.Failed || a.Running() {
		t.Fatalf("action %+v", a)
	}
	var step *history.Step
	for _, item := range a.Items {
		if item.Step != nil {
			step = item.Step
		}
	}
	if step == nil || step.Command != "npm install --no-audit --no-fund" || step.Outcome != history.Failed || step.Exit != "exit 1" || len(step.Tail) == 0 || step.Tail[len(step.Tail)-1] != "npm error line 60" {
		t.Fatalf("step %+v", step)
	}
	g.handleKey("l")
	g.m.refreshLogView()
	panel := text.Strip(g.m.log.vp.GetContent())
	for _, want := range []string{
		history.Clock(fakeClockBase) + "  R      restore all",
		"   ✗ npm install",
		"       npm error line 60",
		"   ✗ Restoring golden-npm failed",
	} {
		if !strings.Contains(panel, want) {
			t.Errorf("the panel lacks %q:\n%s", want, panel)
		}
	}
	if header := firstLineWith(panel, "restore all"); !regexp.MustCompile(`restore all +0ms  ✗$`).MatchString(header) {
		t.Errorf("header %q does not end with its duration and outcome", header)
	}
	if strings.Contains(g.logged(), "l for logs") {
		t.Errorf("the log repeats the status row's hint:\n%s", g.logged())
	}
	if strings.Contains(g.logged(), "started npm install") {
		t.Errorf("the run is logged beside its action:\n%s", g.logged())
	}
	logFile := file.String()
	for _, want := range []string{"[ERROR] " + history.FileClock(fakeClockBase) + "  R      restore all", "   ✗ npm install", "exit 1", "npm error line 60"} {
		if !strings.Contains(logFile, want) {
			t.Errorf("the log file lacks %q:\n%s", want, logFile)
		}
	}
}

func firstLineWith(s, sub string) string {
	for _, line := range strings.Split(s, "\n") {
		if strings.Contains(line, sub) {
			return strings.TrimRight(line, " ")
		}
	}
	return ""
}

// While a command runs, the panel pins a block above the history that
// says what runs, where, for how long, and how long it has been silent.
// Esc stops it; the block goes, and the reload that follows does not claim
// a lockfile was updated.
func TestRunningBlockShowsTheHungCommandUntilEscStopsIt(t *testing.T) {
	g, clock, file := newHistoryApp(t, "hang")
	g.handleKey("l")
	g.handleKey("R")
	g.pumpUntil("the command's output", 10*time.Second, func() bool {
		for _, a := range actionEntries(g.m) {
			for _, item := range a.Items {
				if item.Step != nil && !item.Step.LastOutput.IsZero() {
					return true
				}
			}
		}
		return false
	})
	clock.advance(22 * time.Second)
	g.m.refreshLogView()
	rows := g.m.runningRows(g.m.log.vp.Width())
	if len(rows) != 1 {
		t.Fatalf("running rows %q", rows)
	}
	row := text.Strip(rows[0])
	if !strings.HasPrefix(row, "RUNNING  22s  npm install ") || !strings.HasSuffix(strings.TrimRight(row, " "), "no output for 22s") {
		t.Fatalf("running row %q", row)
	}
	if panel := text.Strip(g.m.log.Draw(ui.Rect{W: 120, H: g.m.logOuterHeight()})); !strings.Contains(panel, "RUNNING  22s") {
		t.Fatalf("the panel does not pin the running block:\n%s", panel)
	}
	g.handleKey("esc")
	g.pumpUntil("the stop", 15*time.Second, func() bool { return g.m.refreshJob == nil })
	if rows := g.m.runningRows(120); rows != nil {
		t.Fatalf("the running block stayed after the stop: %q", rows)
	}
	g.pumpUntil("the reload line", 10*time.Second, func() bool { return strings.Contains(g.logged(), "reloaded (") })
	// R restores: its stop is a restore's, not a lockfile command's.
	if logged := g.logged(); strings.Contains(logged, "lockfiles updated") || !strings.Contains(logged, "reloaded (restore stopped)") {
		t.Fatalf("the reload after a stop:\n%s", logged)
	}
	if a := actionEntries(g.m)[0]; a.Outcome != history.Stopped {
		t.Fatalf("outcome %v", a.Outcome)
	}
	if !strings.Contains(file.String(), "[INFO] "+history.FileClock(fakeClockBase)+"  R      restore all") || !regexp.MustCompile(`(?m)^\[INFO\] [\d:.]+  R +restore all +\d+s  ■$`).MatchString(file.String()) {
		t.Fatalf("log file:\n%s", file.String())
	}
}

// A reload is one line that counts every ecosystem's projects and
// packages; the scan's steps are debug entries.
func TestReloadIsOneLogLine(t *testing.T) {
	g, _, _ := newHistoryApp(t, "record")
	g.handle(ui.KeyPress(ui.Key{Code: 'r', Mod: ui.ModCtrl}))
	g.pumpUntil("the reload line", 10*time.Second, func() bool { return strings.Contains(g.logged(), "reloaded (ctrl+r)") })
	logged := g.logged()
	if !regexp.MustCompile(`\[INFO\] \d\d:\d\d:\d\d\.\d{3} reloaded \(ctrl\+r\): 3 projects, 5 packages\n?`).MatchString(logged) {
		t.Fatalf("reload line:\n%s", logged)
	}
	for _, noise := range []string{"Scanning workspace", "Found ", "Detected ", "Reload requested"} {
		if strings.Contains(logged, noise) {
			t.Fatalf("the log has the scan line %q at info level:\n%s", noise, logged)
		}
	}
	if n := strings.Count(logged, "reloaded (ctrl+r)"); n != 1 {
		t.Fatalf("the reload is logged %d times:\n%s", n, logged)
	}
	g.handleKey("R")
	g.pumpUntil("the lockfile reload", 15*time.Second, func() bool { return strings.Contains(g.logged(), "reloaded (projects restored): 3 projects") })
}

// l shows the panel, then the full screen, then hides the log; on a
// terminal too short for the panel it goes straight to the full screen.
// [ and ] resize the focused panel within the room the terminal leaves.
func TestLogKeyCyclesPanelFullScreenHiddenAndBracketsResize(t *testing.T) {
	initTheme("auto-dark", false)
	m, _, _ := newActionTestApp(t, "")
	m.HandleEvent(ui.ResizeEvent{Width: 120, Height: 40})
	press := func(key rune) { afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: key, Text: string(key)}))) }
	press('l')
	if !m.ctx.ShowLogs || m.compactLogs() {
		t.Fatal("l did not open the panel")
	}
	press('l')
	if !m.compactLogs() || m.focus != focusLog {
		t.Fatal("l did not make the log full screen")
	}
	if !strings.Contains(text.Strip(m.Render().Content), "Logs") || strings.Contains(text.Strip(m.Render().Content), "App.csproj  1.0.0 → 2.0.0") {
		t.Fatal("the full-screen log still shows the panels")
	}
	press('l')
	if m.ctx.ShowLogs || m.ctx.LogFull || m.focus == focusLog {
		t.Fatal("l did not hide the log")
	}

	m.HandleEvent(ui.ResizeEvent{Width: 100, Height: 16})
	press('l')
	if !m.compactLogs() {
		t.Fatal("a short terminal did not show the log full screen")
	}
	press('l')
	if m.ctx.ShowLogs {
		t.Fatal("the second l on a short terminal did not hide the log")
	}

	m.HandleEvent(ui.ResizeEvent{Width: 120, Height: 40})
	press('l')
	m.focus = focusLog
	base := m.logOuterHeight()
	press(']')
	if got := m.logOuterHeight(); got != base+2 {
		t.Fatalf("] made the log %d rows, want %d", got, base+2)
	}
	if got := m.log.vp.Height(); got != m.logContentHeight() {
		t.Fatalf("the history shows %d rows of the panel's %d", got, m.logContentHeight())
	}
	for range 40 {
		press(']')
	}
	if m.bodyOuterHeight() < minBodyOuterHeight {
		t.Fatalf("] left the panels %d rows", m.bodyOuterHeight())
	}
	for range 40 {
		press('[')
	}
	if got := m.logContentHeight(); got != minLogPanelLines {
		t.Fatalf("[ left the log %d rows, want %d", got, minLogPanelLines)
	}
	// One ] after many [ grows the panel at once.
	press(']')
	if got := m.logContentHeight(); got != minLogPanelLines+2 {
		t.Fatalf("] after [ left the log %d rows", got)
	}
	if !strings.Contains(footerText(m), "[ ] size") || !strings.Contains(footerText(m), "l full screen") {
		t.Fatalf("footer %q", footerText(m))
	}
}

func TestSourceFailuresAreOneLinePerSource(t *testing.T) {
	deps := func(names ...string) []ecosystem.Dependency {
		var out []ecosystem.Dependency
		for _, name := range names {
			out = append(out, ecosystem.Dependency{Name: name, Source: "https://registry.npmjs.org/"})
		}
		return out
	}
	web := &ecoProject{project: ecosystem.Project{Ecosystem: ecosystem.NPM, Dependencies: deps("react", "lodash", "axios", "left-pad")}}
	web.assessments = []ecosystem.Assessment{
		{Err: `Get "https://registry.npmjs.org/react": dial tcp: connect: connection refused`},
		{Err: `Get "https://registry.npmjs.org/lodash": dial tcp: connect: connection refused`},
		{AdvisoryErr: "advisory service unavailable"},
		{AdvisoryErr: ecosystem.NotChecked + "private package"},
	}
	api := &ecoProject{project: ecosystem.Project{Ecosystem: ecosystem.NPM, Dependencies: []ecosystem.Dependency{
		{Name: "react", Source: "https://registry.npmjs.org/"},
		{Name: "@corp/ui", Source: "https://npm.corp.example/"},
		{Name: "chalk", Source: "https://registry.npmjs.org/"},
	}}}
	api.assessments = []ecosystem.Assessment{
		{Err: `Get "https://registry.npmjs.org/react": dial tcp: connect: connection refused`},
		{Err: "401 Unauthorized", SourceName: "corp"},
		{},
	}
	got := sourceFailures([]*ecoProject{web, api}, func(ecosystem.ID) string { return "npm" })
	var lines []string
	for _, f := range got {
		lines = append(lines, f.line)
	}
	want := []string{
		"npm registry.npmjs.org: 2 packages not checked: refused the connection",
		"npm: vulnerabilities not checked for 1 package: advisory service unavailable",
		"npm corp: 1 package not checked: refused the request as unauthorized (credentials missing or refused)",
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("lines\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
}

// A reason that starts with the source's own name does not say it twice
// (Windows review: "npm 10.255.255.1:4873: 16 packages not checked:
// 10.255.255.1:4873: no answer within 30s").
func TestSourceFailureNamesTheSourceOnce(t *testing.T) {
	p := &ecoProject{project: ecosystem.Project{Ecosystem: ecosystem.NPM, Dependencies: []ecosystem.Dependency{
		{Name: "react", Source: "http://10.255.255.1:4873/"},
		{Name: "vite", Source: "http://10.255.255.1:4873/"},
	}}}
	p.assessments = []ecosystem.Assessment{
		{Err: "10.255.255.1:4873: no answer within 30s"},
		{Err: "10.255.255.1:4873: no answer within 30s"},
	}
	got := sourceFailures([]*ecoProject{p}, func(ecosystem.ID) string { return "npm" })
	if want := "npm 10.255.255.1:4873: 2 packages not checked: did not answer within 30s"; len(got) != 1 || got[0].line != want {
		t.Fatalf("got %+v, want %q", got, want)
	}
}

// Every ecosystem logs the sources that could not answer, as an error,
// once until the source answers again. Of the packages it names only the
// selected one, whose own lookup for the detail panel fails too.
func TestUnreachableRegistryIsLoggedOncePerSource(t *testing.T) {
	bubble(func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "golden-npm")
		writeGoldenNPMWorkspace(t, root)
		dead := serveHTTP(nil)
		dead.Close()
		// It keeps its address, so nothing else can answer there.
		l := dead.Listener.(*memListener)
		memListeners.Store(l.addr, l)
		t.Cleanup(func() { memListeners.Delete(l.addr) })
		t.Setenv("npm_config_registry", dead.URL+"/")
		g := newGoldenApp(t, root, 120, 40)
		captureAppLog(t, g)
		g.handle(ui.KeyPress(ui.Key{Code: 'r', Mod: ui.ModCtrl}))
		g.settle()
		line := regexp.MustCompile(`\[ERROR\] [0-9:.]+ npm ` + regexp.QuoteMeta(l.addr) + `: 4 packages not checked: .+`)
		logged := g.logged()
		if n := len(line.FindAllString(logged, -1)); n != 1 {
			t.Fatalf("%d lines for one source:\n%s", n, logged)
		}
		selected := "package data for " + selectedRow(g.m).name + " "
		if strings.Count(logged, "package data for") != 1 || !strings.Contains(logged, selected) {
			t.Fatalf("want one package's line, %q:\n%s", selected, logged)
		}
		// An automatic reload finds the same failure: it is not news.
		g.m.logSourceFailures(g.m.eco.projects)
		if n := len(line.FindAllString(g.logged(), -1)); n != 1 {
			t.Fatalf("the same failure was logged again:\n%s", g.logged())
		}
	})(t)
}

// --log-file gets the info history whatever the verbosity, while the
// verbosity still decides what more it gets.
func TestLogFileGetsTheInfoHistoryAtTheDefaultVerbosity(t *testing.T) {
	saved := logging.Current()
	t.Cleanup(func() { logging.Restore(saved) })
	for _, tc := range []struct {
		verbosity logging.Level
		debug     bool
	}{{logging.LevelWarn, false}, {logging.LevelNone, false}, {logging.LevelDebug, true}} {
		file := &syncBuffer{}
		out := setTUILogOutput(tc.verbosity, &logBuffer{mirror: io.Discard}, file)
		logging.Info("restored App.csproj")
		logging.Debug("Scanning workspace")
		got := file.String()
		if !strings.Contains(got, "[INFO]") || !strings.Contains(got, "restored App.csproj") {
			t.Fatalf("verbosity %v: the file lacks the info entry:\n%s", tc.verbosity, got)
		}
		if strings.Contains(got, "Scanning workspace") != tc.debug {
			t.Fatalf("verbosity %v: debug entry present %v:\n%s", tc.verbosity, !tc.debug, got)
		}
		if out == nil {
			t.Fatal("no writer for the file")
		}
	}
	if setTUILogOutput(logging.LevelWarn, &logBuffer{mirror: io.Discard}, nil) != nil {
		t.Fatal("a writer without a file")
	}
}

// The log file gets an action's start line and each command's start line
// as they start, so a guget killed mid-action leaves a record of what it
// was running, and the file stays in time order: the ended action follows,
// stamped with when it ended.
func TestLogFileRecordsActionsAndCommandsAsTheyStart(t *testing.T) {
	clock := &fakeClock{}
	m := &App{ctx: &AppContext{}, clock: clock.now}
	file := &syncBuffer{}
	m.logFile = file
	m.actionKey = "R"
	a := m.actionFor("restore all")
	a.Hold()
	m.endEvent()
	if got := file.String(); !regexp.MustCompile(`^\[INFO\] \d\d:\d\d:\d\d\.\d{3}  R +restore all +started\n$`).MatchString(got) {
		t.Fatalf("after the action started, the file is:\n%s", got)
	}
	clock.advance(2 * time.Second)
	step := a.StartStep("npm install --package-lock-only", "web")
	lines := strings.Split(strings.TrimSuffix(file.String(), "\n"), "\n")
	if len(lines) != 2 || !strings.Contains(lines[1], history.FileClock(fakeClockBase.Add(2*time.Second))+"  R        npm install --package-lock-only   web") || !strings.HasSuffix(lines[1], "started") {
		t.Fatalf("after the command started, the file is:\n%s", file.String())
	}
	clock.advance(time.Minute)
	step.End(history.Stopped, "stopped", nil)
	m.logActionEnd(a, "■ Stopped npm install after 1m", false)
	got := file.String()
	end := strings.Index(got, history.FileClock(fakeClockBase.Add(time.Minute+2*time.Second))+"  R      restore all")
	if end < 0 || end < strings.Index(got, "started") || !strings.Contains(got[end:], "■ npm install") {
		t.Fatalf("the ended action is not last, stamped when it ended:\n%s", got)
	}
}

// A command that hangs when the TUI exits is still written to the file.
func TestFlushHistoryWritesRunningActions(t *testing.T) {
	m := &App{ctx: &AppContext{}}
	file := &syncBuffer{}
	m.logFile = file
	a := m.actionFor("restore App.csproj")
	a.Hold()
	a.StartStep("dotnet restore App.csproj", "")
	m.endEvent()
	m.FlushHistory()
	if got := file.String(); !strings.Contains(got, "restore App.csproj") || !strings.Contains(got, "… dotnet restore App.csproj") {
		t.Fatalf("file:\n%s", got)
	}
}

func TestLogStatusTextDropsIconsAndPanelHints(t *testing.T) {
	for in, want := range map[string]string{
		"✗ Restore failed for 1 of 2 projects; l for logs":                        "Restore failed for 1 of 2 projects",
		"▲ Not updated (l for logs): read-only":                                   "Not updated: read-only",
		"✓ Restored App.csproj":                                                   "Restored App.csproj",
		"■ Stopped npm install (web) after 3s; 0 of 2 done, 1 failed; l for logs": "Stopped npm install (web) after 3s; 0 of 2 done, 1 failed",
	} {
		if got := logStatusText(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// Before the TUI starts only warnings and errors reach the terminal: a
// line printed then stays there after guget quits.
func TestStartupPrintsOnlyProblemsToTheTerminal(t *testing.T) {
	for verbosity, want := range map[logging.Level]logging.Level{
		logging.LevelTrace: logging.LevelWarn,
		logging.LevelInfo:  logging.LevelWarn,
		logging.LevelWarn:  logging.LevelWarn,
		logging.LevelError: logging.LevelError,
		logging.LevelNone:  logging.LevelNone,
	} {
		if got := startupMirrorLevel(verbosity); got != want {
			t.Errorf("verbosity %v: %v, want %v", verbosity, got, want)
		}
	}
}

// The reloads a Ctrl+U run causes, its writes', its lockfile moves', and
// the watcher's just after it, log the same line, which the log panel
// shows once with a count, not one line each.
func TestCtrlUReloadsAreOneLogLine(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	saved := logging.Current()
	t.Cleanup(func() { logging.Restore(saved) })
	var out syncBuffer
	logging.SetOutput(&out)
	logging.SetLevel(logging.LevelInfo)
	clock := &fakeClock{}
	m.clock = clock.now
	m.shown = &shownUpdate{}
	for _, req := range []reloadRequestedMsg{
		{reason: "package files changed"},
		{reason: "lockfiles updated"},
		{reason: "package files changed"},
	} {
		m.noteReloaded(req)
	}
	m.lastShownUntil, m.shown = clock.now().Add(shownReloadAfter), nil
	clock.advance(2 * time.Second)
	m.noteReloaded(reloadRequestedMsg{reason: "disk changes detected", automatic: true, paths: []string{"Cargo.lock"}})
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if i := strings.Index(line, "reloaded ("); i >= 0 {
			lines = append(lines, line[i:])
		}
	}
	if len(lines) != 4 || len(slices.Compact(slices.Clone(lines))) != 1 || !strings.HasPrefix(lines[0], "reloaded (ctrl+u changes)") {
		t.Fatalf("reload lines %q, want four of the same", lines)
	}
	if !sameLogMessage(lines[0], lines[3]) {
		t.Fatalf("the log panel would not collapse %q and %q", lines[0], lines[3])
	}
	// Later reloads are the watcher's own again.
	clock.advance(shownReloadAfter)
	m.noteReloaded(reloadRequestedMsg{reason: "disk changes detected", automatic: true, paths: []string{"Cargo.lock"}})
	if !strings.Contains(out.String(), "reloaded (Cargo.lock changed)") {
		t.Fatalf("a later reload:\n%s", out.String())
	}
}

// A save logs a "Saved" line; a move inside the declared range, which
// writes nothing, logs that nothing ran yet and which key makes it, and no
// "Saved" line.
func TestAMoveThatWaitsLogsThatNothingRan(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	saved := logging.Current()
	t.Cleanup(func() { logging.Restore(saved) })
	var out syncBuffer
	logging.SetOutput(&out)
	logging.SetLevel(logging.LevelInfo)
	move := pendingMove{eco: ecosystem.NPM, name: "react", version: "19.3.1", lockfile: "/w/bun.lock", manifests: []string{"/w/package.json"},
		commands: []ecosystem.Command{{Argv: []string{"bun", "update", "react"}}}}
	m.HandleEvent(writeResultMsg{moves: []pendingMove{move}, movesDone: "react 19.3.1 waits for r: only bun.lock moves, the manifest stays; nothing ran yet"})
	if logged := out.String(); strings.Contains(logged, "Saved:") || !strings.Contains(logged, "react 19.3.1 waits for r") || !strings.Contains(logged, "nothing ran yet") {
		t.Fatalf("log:\n%s", logged)
	}
	if len(m.eco.moves) != 1 {
		t.Fatalf("moves = %+v", m.eco.moves)
	}
	m.HandleEvent(writeResultMsg{written: 1, summary: "✓ Updated requests to 2.34.2 (1 file)"})
	if !strings.Contains(out.String(), "Saved: Updated requests to 2.34.2 (1 file)") {
		t.Fatalf("a save:\n%s", out.String())
	}
}

// A removal confirmed with y is logged as what d did, not as the key that
// confirmed it (report P4), and runs no tool, so it has no history entry
// of its own.
func TestHistoryNamesTheRemovalNotTheConfirmingKey(t *testing.T) {
	g, _, _ := newHistoryApp(t, "record")
	g.selectPackage("lodash")
	g.handleKey("d")
	if !g.m.confirmRemove.active {
		t.Fatalf("d did not ask: %q", g.statusRow())
	}
	g.handleKey("y")
	g.pumpUntil("the removal", 15*time.Second, func() bool {
		return !g.m.ctx.Saving && !g.m.ctx.Reloading && strings.Contains(g.logged(), "Saved: Removed lodash")
	})
	for _, a := range actionEntries(g.m) {
		if a.Key == "y" {
			t.Fatalf("entry %q %q names the confirming key:\n%s", a.Key, a.Title, g.logged())
		}
	}
	if runs := recordedCalls(t, os.Getenv("GUGET_FAKE_TOOL_LOG")); len(runs) > 0 {
		t.Errorf("the removal ran %q", runs)
	}
}
