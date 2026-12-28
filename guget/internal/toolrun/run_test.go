package toolrun

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/history"
	"github.com/nulifyer/guget/internal/logging"
)

// The test binary doubles as the fake tool: with GUGET_TOOLRUN_FAKE set it
// runs the mode named there instead of the tests.
func TestMain(m *testing.M) {
	if mode := os.Getenv("GUGET_TOOLRUN_FAKE"); mode != "" {
		os.Exit(fakeTool(mode))
	}
	os.Exit(m.Run())
}

func fakeTool(mode string) int {
	switch mode {
	case "lines":
		for i := 1; i <= 100; i++ {
			fmt.Printf("line %d\n", i)
		}
		fmt.Fprintln(os.Stderr, "token=hunter22 on stderr")
		return 3
	case "ok":
		fmt.Print("first\r\nsecond\rthird")
		return 0
	case "split":
		fmt.Print("a b\nc d\n")
		fmt.Fprintln(os.Stderr, "go: downloading example.com/m v1.0.0")
		return 0
	case "env":
		fmt.Printf("shown %s\n", os.Getenv("GUGET_TOOLRUN_SHOWN"))
		return 0
	case "pwd":
		fmt.Printf("%s no=%s\n", os.Getenv("PWD"), os.Getenv("NO_COLOR"))
		return 0
	case "stdin":
		data, err := io.ReadAll(os.Stdin)
		fmt.Printf("read %d bytes, err %v\n", len(data), err)
		return 0
	case "hang":
		fmt.Println("waiting forever")
		time.Sleep(time.Hour)
	case "detached":
		// Start a process outside this one's process group that keeps
		// the output open, as a daemon would, then wait to be stopped.
		return startDetached()
	case "injob":
		fmt.Printf("in job %v\n", inJob())
		return 0
	case "terminal":
		fmt.Printf("shares the terminal %v\n", sharesTerminal())
		return 0
	case "title":
		if !setTitle("npm install") {
			return 1
		}
		return 0
	case "parent":
		// Start a child that outlives this process unless the whole tree
		// is stopped, and say its process ID.
		child := exec.Command(os.Args[0])
		child.Env = append(os.Environ(), "GUGET_TOOLRUN_FAKE=hang")
		if err := child.Start(); err != nil {
			fmt.Println("error", err)
			return 1
		}
		fmt.Printf("child %d\n", child.Process.Pid)
		time.Sleep(time.Hour)
	}
	return 2
}

// A tool has no terminal unless guget gives it its own: a program that
// asks there would take the TUI's keys.
func TestRunGivesTheTerminalOnlyToToolsHandedIt(t *testing.T) {
	captureLog(t, logging.LevelNone)
	result := Run(context.Background(), fake("terminal"), Options{Capture: true})
	if got := strings.TrimSpace(string(result.Output)); result.Err != nil || got != "shares the terminal false" {
		t.Errorf("captured: the tool says %q, err %v", got, result.Err)
	}

	file, err := os.Create(filepath.Join(t.TempDir(), "output"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	result = Run(context.Background(), fake("terminal"), Options{Output: file})
	out, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(out)); result.Err != nil || got != "shares the terminal true" {
		t.Errorf("direct: the tool says %q, err %v", got, result.Err)
	}
}

func fake(mode string) Command {
	return Command{Argv: []string{os.Args[0]}, Env: []string{"GUGET_TOOLRUN_FAKE=" + mode}}
}

// captureLog sends the logger's output at level to a buffer for the test.
func captureLog(t *testing.T, level logging.Level) *syncBuffer {
	t.Helper()
	saved := logging.Current()
	t.Cleanup(func() { logging.Restore(saved) })
	buf := &syncBuffer{}
	logging.SetOutput(buf)
	logging.SetLevel(level)
	return buf
}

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

func TestRunLogsEachLineAndTheOutcome(t *testing.T) {
	log := captureLog(t, logging.LevelDebug)
	ok := fake("ok")
	ok.Dir = t.TempDir()
	result := Run(context.Background(), ok, Options{Label: "Updating x.lock", Capture: true})
	if result.Err != nil {
		t.Fatal(result.Err)
	}
	if got := strings.Join(result.Tail, "|"); got != "first|second|third" {
		t.Fatalf("tail %q", got)
	}
	if string(result.Output) != "first\r\nsecond\rthird" {
		t.Fatalf("output %q", result.Output)
	}
	text := log.String()
	for _, want := range []string{"[INFO]", "Updating x.lock: started " + os.Args[0], "(in " + ok.Dir + ")", ": first", ": second", ": third", "Updating x.lock: finished", "(exit status 0)"} {
		if !strings.Contains(text, want) {
			t.Errorf("log lacks %q:\n%s", want, text)
		}
	}
}

func TestRunKeepsTheLastLinesOfAFailureAndRedactsThem(t *testing.T) {
	log := captureLog(t, logging.LevelWarn)
	var shown bytes.Buffer
	result := Run(context.Background(), fake("lines"), Options{Output: &shown})
	var exit *exec.ExitError
	if !errors.As(result.Err, &exit) || exit.ExitCode() != 3 {
		t.Fatalf("err %v", result.Err)
	}
	if len(result.Tail) != TailLines || result.Tail[0] != "line 62" || result.Tail[TailLines-1] != "token=hunter22 on stderr" {
		t.Fatalf("tail %q", result.Tail)
	}
	if !strings.Contains(shown.String(), "line 1\n") {
		t.Fatal("Output did not receive the tool's output")
	}
	text := log.String()
	if !strings.Contains(text, "[ERROR]") || !strings.Contains(text, "failed after") || !strings.Contains(text, "(exit status 3)") || !strings.Contains(text, "line 99\nline 100\n") {
		t.Fatalf("warning:\n%s", text)
	}
	if strings.Contains(text, "hunter22") || strings.Contains(text, "line 61\n") {
		t.Fatalf("warning shows a secret or more than the tail:\n%s", text)
	}
}

func TestRunGivesTheToolNoInput(t *testing.T) {
	captureLog(t, logging.LevelNone)
	result := Run(context.Background(), fake("stdin"), Options{Timeout: 10 * time.Second})
	if result.Err != nil || len(result.Tail) != 1 || result.Tail[0] != "read 0 bytes, err <nil>" {
		t.Fatalf("%v %q", result.Err, result.Tail)
	}
}

func TestRunGivesTheToolStdinWhenAsked(t *testing.T) {
	captureLog(t, logging.LevelNone)
	result := Run(context.Background(), fake("stdin"), Options{Timeout: 10 * time.Second, Stdin: strings.NewReader("code")})
	if result.Err != nil || len(result.Tail) != 1 || result.Tail[0] != "read 4 bytes, err <nil>" {
		t.Fatalf("%v %q", result.Err, result.Tail)
	}
}

func TestRunKeepsStdoutApartWhenAsked(t *testing.T) {
	log := captureLog(t, logging.LevelDebug)
	result := Run(context.Background(), fake("split"), Options{Timeout: 10 * time.Second, Stdout: true})
	if result.Err != nil || string(result.Stdout) != "a b\nc d\n" {
		t.Fatalf("%v %q", result.Err, result.Stdout)
	}
	if len(result.Tail) != 1 || !strings.Contains(result.Tail[0], "downloading") {
		t.Fatalf("tail %q", result.Tail)
	}
	if text := log.String(); strings.Contains(text, "c d") || !strings.Contains(text, "downloading") {
		t.Fatalf("log:\n%s", text)
	}
}

func TestRunTakesItsLimitFromTheContext(t *testing.T) {
	captureLog(t, logging.LevelNone)
	ctx := WithLimit(context.Background(), 200*time.Millisecond)
	result := Run(ctx, fake("hang"), Options{})
	var timeout *TimeoutError
	if !errors.As(result.Err, &timeout) || timeout.Limit != 200*time.Millisecond {
		t.Fatalf("%v", result.Err)
	}
	// An explicit Timeout wins over the context's.
	result = Run(WithLimit(context.Background(), time.Hour), fake("hang"), Options{Timeout: 200 * time.Millisecond})
	if !errors.As(result.Err, &timeout) || timeout.Limit != 200*time.Millisecond {
		t.Fatalf("%v", result.Err)
	}
}

func TestRunStopsAToolPastItsTimeLimit(t *testing.T) {
	log := captureLog(t, logging.LevelWarn)
	start := time.Now()
	// Long enough for the tool to start and print on a busy machine.
	result := Run(context.Background(), fake("hang"), Options{Label: "Restoring", Timeout: 2 * time.Second})
	if !result.TimedOut() || result.Stopped() {
		t.Fatalf("err %v", result.Err)
	}
	if took := time.Since(start); took > 30*time.Second {
		t.Fatalf("stopping took %s", took)
	}
	if !strings.Contains(result.Err.Error(), "did not finish within 2s") {
		t.Fatalf("message %q", result.Err)
	}
	if text := log.String(); !strings.Contains(text, "[ERROR]") || !strings.Contains(text, "timed out after") || !strings.Contains(text, "waiting forever") {
		t.Fatalf("log:\n%s", text)
	}
}

// A timed-out step lasts at least its limit: the time limit starts with
// the step, so the log panel never reads "19s  timed out after 20s"
// (Windows review).
func TestTimedOutStepLastsItsLimit(t *testing.T) {
	captureLog(t, logging.LevelNone)
	action := history.New("R", "restore all", nil)
	ctx := history.WithAction(context.Background(), action)
	// Work before the command starts, such as the caller's own report of
	// it, does not count against the command's limit.
	ctx = WithStart(ctx, func(Command) { time.Sleep(150 * time.Millisecond) })
	const limit = 300 * time.Millisecond
	if result := Run(ctx, fake("hang"), Options{Timeout: limit}); !result.TimedOut() {
		t.Fatalf("err %v", result.Err)
	}
	step := action.View().Items[0].Step
	if took := step.End.Sub(step.Start); step.Outcome != history.TimedOut || took < limit {
		t.Fatalf("step %v after %s, limit %s", step.Outcome, took, limit)
	}
}

func TestRunStopsWhenTheCallerCancels(t *testing.T) {
	log := captureLog(t, logging.LevelInfo)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	result := Run(ctx, fake("hang"), Options{})
	if !result.Stopped() || result.TimedOut() || !errors.Is(result.Err, context.Canceled) {
		t.Fatalf("err %v", result.Err)
	}
	if text := log.String(); !strings.Contains(text, "stopped "+os.Args[0]) {
		t.Fatalf("log:\n%s", text)
	}
}

func TestRunStopsEveryProcessTheToolStarted(t *testing.T) {
	captureLog(t, logging.LevelNone)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pids := make(chan int, 1)
	reader, writer := io.Pipe()
	go func() {
		buf := make([]byte, 256)
		var seen string
		for {
			n, err := reader.Read(buf)
			seen += string(buf[:n])
			if i := strings.Index(seen, "child "); i >= 0 {
				if end := strings.IndexByte(seen[i:], '\n'); end > 0 {
					pid, _ := strconv.Atoi(seen[i+len("child ") : i+end])
					pids <- pid
					io.Copy(io.Discard, reader)
					return
				}
			}
			if err != nil {
				pids <- 0
				return
			}
		}
	}()
	done := make(chan Result, 1)
	go func() { done <- Run(ctx, fake("parent"), Options{Output: writer}) }()
	var pid int
	select {
	case pid = <-pids:
	case <-time.After(10 * time.Second):
		t.Fatal("the fake tool did not start its child")
	}
	if pid == 0 {
		t.Fatal("no child process ID")
	}
	cancel()
	select {
	case result := <-done:
		if !result.Stopped() {
			t.Fatalf("err %v", result.Err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not return after the cancel")
	}
	writer.Close()
	deadline := time.Now().Add(10 * time.Second)
	for processAlive(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("child process %d outlived the stopped tool", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestRunNamesAMissingTool(t *testing.T) {
	log := captureLog(t, logging.LevelWarn)
	result := Run(context.Background(), Command{Argv: []string{"guget-no-such-tool"}}, Options{})
	var missing *NotFoundError
	if !errors.As(result.Err, &missing) || !errors.Is(result.Err, exec.ErrNotFound) || result.Err.Error() != "guget-no-such-tool is not installed or not on PATH" {
		t.Fatalf("err %v", result.Err)
	}
	if !strings.Contains(log.String(), "could not run guget-no-such-tool") {
		t.Fatalf("log:\n%s", log)
	}
}

func TestFormatDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		850 * time.Millisecond:         "850ms",
		12 * time.Second:               "12s",
		125 * time.Second:              "2m05s",
		10 * time.Minute:               "10m",
		2 * time.Hour:                  "2h",
		time.Hour + 2*time.Minute + 59: "1h02m",
	} {
		if got := FormatDuration(d); got != want {
			t.Errorf("FormatDuration(%s) = %q, want %q", d, got, want)
		}
	}
}

func TestToolName(t *testing.T) {
	for in, want := range map[string]string{"npm": "npm", `C:\Program Files\nodejs\npm.cmd`: "npm", "/usr/bin/dotnet": "dotnet", "gradlew.bat": "gradlew", "x.y": "x.y"} {
		if got := toolName(in); got != want {
			t.Errorf("toolName(%q) = %q, want %q", in, got, want)
		}
	}
}

// Under a history action, a run is one of its steps: the action records
// the command, its folder, the exit status and the last output, and the
// ShownEnv reaches the tool like Env, and the log and the action's step
// write it before the command, so that the line can be run as it is. Env
// stays out of both.
// A tool gets its folder in PWD also when its environment is added to: it
// reports paths as the user wrote them, not through a symlink (macOS's
// /var), and never guget's own folder.
func TestRunSetsPWDWithAnAddedEnvironment(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no PWD")
	}
	dir := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(t.TempDir(), dir); err != nil {
		t.Fatal(err)
	}
	tool := fake("pwd")
	tool.Dir = dir
	result := Run(WithNoColor(context.Background(), true), tool, Options{Capture: true})
	if got := strings.Join(result.Tail, "|"); result.Err != nil || got != dir+" no=1" {
		t.Fatalf("tail %q, want %q; err %v", got, dir+" no=1", result.Err)
	}
}

func TestRunShowsTheEnvironmentThatChangesTheResult(t *testing.T) {
	log := captureLog(t, logging.LevelDebug)
	tool := fake("env")
	tool.ShownEnv = []string{"GUGET_TOOLRUN_SHOWN=fallback"}
	command := "GUGET_TOOLRUN_SHOWN=fallback " + os.Args[0]
	if tool.String() != command {
		t.Fatalf("String() = %q, want %q", tool.String(), command)
	}
	result := Run(context.Background(), tool, Options{Capture: true})
	if result.Err != nil || strings.Join(result.Tail, "|") != "shown fallback" {
		t.Fatalf("tail %q, err %v", result.Tail, result.Err)
	}
	if text := log.String(); !strings.Contains(text, "started "+command) || strings.Contains(text, "GUGET_TOOLRUN_FAKE") {
		t.Errorf("log:\n%s", text)
	}
	action := history.New("R", "restore all", nil)
	if result := Run(history.WithAction(context.Background(), action), tool, Options{}); result.Err != nil {
		t.Fatal(result.Err)
	}
	if step := action.View().Items[0].Step; step.Command != command {
		t.Errorf("step command %q, want %q", step.Command, command)
	}
}

// log gets the run only at debug level, so the panel does not show it
// twice.
func TestRunUnderAnActionRecordsAStep(t *testing.T) {
	log := captureLog(t, logging.LevelInfo)
	action := history.New("R", "restore all", nil)
	ctx := history.WithAction(context.Background(), action)
	ok := fake("ok")
	ok.Dir = t.TempDir()
	if result := Run(ctx, ok, Options{Label: "Updating x.lock"}); result.Err != nil {
		t.Fatal(result.Err)
	}
	failed := Run(ctx, fake("lines"), Options{})
	if failed.Err == nil {
		t.Fatal("the failing tool succeeded")
	}
	if text := log.String(); text != "" {
		t.Fatalf("info log under an action:\n%s", text)
	}
	view := action.View()
	if len(view.Items) != 2 {
		t.Fatalf("items %+v", view.Items)
	}
	first, second := view.Items[0].Step, view.Items[1].Step
	if first.Outcome != history.Succeeded || first.Dir != ok.Dir || !strings.HasPrefix(first.Command, os.Args[0]) || first.LastOutput.IsZero() || len(first.Tail) != 0 {
		t.Fatalf("first step %+v", first)
	}
	if second.Outcome != history.Failed || second.Exit != "exit 3" || len(second.Tail) != TailLines || second.Tail[TailLines-1] != "token=*** on stderr" {
		t.Fatalf("second step %+v", second)
	}
	if !action.Running() {
		t.Fatal("a run ended the action")
	}
}

// A negative Windows exit code reads as the tool set it (Windows review
// polish 6): npm's -4048, not 4294963248.
func TestSignedExitCode(t *testing.T) {
	for in, want := range map[int64]int{0: 0, 1: 1, 255: 255, 4294963248: -4048, 3221225477: -1073741819} {
		if got := signedExitCode(int(in)); got != want {
			t.Errorf("signedExitCode(%d) = %d, want %d", in, got, want)
		}
	}
}

// A missing tool names the tools that would do instead.
func TestNotFoundNamesTheOtherTools(t *testing.T) {
	for _, c := range []struct {
		err  NotFoundError
		want string
	}{
		{NotFoundError{Tool: "npm"}, "npm is not installed or not on PATH"},
		{NotFoundError{Tool: "npm", Or: []string{"bun"}}, "neither npm nor bun is installed or on PATH"},
		{NotFoundError{Tool: "a", Or: []string{"b", "c"}}, "none of a, b, c is installed or on PATH"},
	} {
		if got := c.err.Error(); got != c.want {
			t.Errorf("%q, want %q", got, c.want)
		}
	}
}
