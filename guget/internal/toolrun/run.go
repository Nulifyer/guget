// Package toolrun runs the external tools guget starts on the user's
// request: dotnet restore, the package managers that update lockfiles, and
// libman restore. Every run goes through Run,
// so each one is logged the same way, ends within a time limit, and can be
// stopped together with every process it started.
package toolrun

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nulifyer/guget/internal/history"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/timing"
)

// DefaultTimeout is the time limit of a run when the tool-timeout setting
// does not give one. Restores on a slow machine with real-time virus
// scanning can take minutes; a run past this limit has almost certainly
// hung on a prompt or a lock.
const DefaultTimeout = 10 * time.Minute

// TailLines is how many of the last output lines a failure keeps.
const TailLines = 40

// waitDelay bounds how long Run waits for the output pipes after the tool
// exits or is stopped. A tool that leaves a daemon running can hand the
// daemon those pipes: Gradle does on Windows. It matches
// ecosystem.ToolWaitDelay.
const waitDelay = 10 * time.Second

// killGrace is how long a stopped tool has to exit after the polite signal
// before every process it started is killed; quitGrace replaces it when
// guget itself is quitting (WithQuit), which must not keep the user
// waiting.
const (
	killGrace = 3 * time.Second
	quitGrace = 500 * time.Millisecond
)

// stopDrain is how long a stopped run waits for the output still in its
// pipes before it returns. A process the tool left running can hold the
// pipes open; the run then ends without it and the pipes drain in the
// background.
const stopDrain = 200 * time.Millisecond

// Command is one program run.
type Command struct {
	Argv []string
	Dir  string
	// Env is added to guget's own environment. It is never logged, because
	// it can hold credentials.
	Env []string
	// ShownEnv is added to the environment too, and is written before
	// the command wherever the run is logged, as a shell would take it:
	// variables that change what the tool does, which the user needs to
	// run the same command. Never a credential.
	ShownEnv []string
	// Or are other tools that would do instead of Argv[0], named when none
	// is found: "neither npm nor bun is installed or on PATH".
	Or []string
}

// String is the command as logged: ShownEnv, then Argv.
func (c Command) String() string {
	return strings.Join(append(append([]string(nil), c.ShownEnv...), c.Argv...), " ")
}

// Options are how one run is logged, limited and reported.
type Options struct {
	// Label says what the run is for in log lines, such as "Updating
	// web/package-lock.json". Empty logs the command alone.
	Label string
	// Timeout limits the run. Zero is DefaultTimeout; a negative value
	// means no limit.
	Timeout time.Duration
	// Output, when set, also receives the tool's output as it arrives (the
	// CLI shows it on stderr). An *os.File is handed to the tool directly,
	// so a terminal stays a terminal for it; the output is then neither
	// logged nor kept.
	Output io.Writer
	// Capture keeps the whole output in Result.Output, for callers that
	// parse it.
	Capture bool
	// Stdout keeps the tool's standard output apart, whole and unlogged, in
	// Result.Stdout, for callers that parse it (go mod graph). Only
	// standard error is then logged, shown and kept in Tail.
	Stdout bool
	// Stdin is the tool's input, only for an interactive sign-in the user
	// asked for (restore --interactive). Nil gives the null device, so a
	// prompt fails instead of waiting. An *os.File, here or as Output,
	// leaves the tool guget's terminal; any other run has none.
	Stdin io.Reader
}

// Result is how a run ended.
type Result struct {
	// Err is nil when the tool exited with status 0. Otherwise it is a
	// *TimeoutError, the context's error when the caller stopped the run,
	// an error matching exec.ErrNotFound when the tool is missing, or the
	// tool's *exec.ExitError.
	Err      error
	Duration time.Duration
	// Tail is the last TailLines lines of output.
	Tail []string
	// Output is the whole output when Options.Capture is set.
	Output []byte
	// Stdout is the standard output when Options.Stdout is set.
	Stdout []byte
}

type limitKey struct{}

type quitKey struct{}

// WithQuit marks the runs under ctx as guget's own: when quitting ends,
// a run it stops gets quitGrace, not killGrace, to exit before its
// processes are killed.
func WithQuit(ctx, quitting context.Context) context.Context {
	return context.WithValue(ctx, quitKey{}, quitting)
}

type startKey struct{}

// WithStart has every run under ctx call starting with its command as it
// starts, so a caller that does not build the command line itself (one
// that hands the work to an adapter) can still say what runs.
func WithStart(ctx context.Context, starting func(Command)) context.Context {
	return context.WithValue(ctx, startKey{}, starting)
}

type outputKey struct{}

// WithOutput has every run under ctx call output, from the goroutine that
// reads the tool's output, each time the tool writes a line, so a caller
// can tell a silent tool from a busy one.
func WithOutput(ctx context.Context, output func()) context.Context {
	return context.WithValue(ctx, outputKey{}, output)
}

type noColorKey struct{}

// WithNoColor asks the tools run under ctx for output without color, by
// https://no-color.org. force also overrides FORCE_COLOR in guget's own
// environment; without it, a FORCE_COLOR the user set wins.
func WithNoColor(ctx context.Context, force bool) context.Context {
	return context.WithValue(ctx, noColorKey{}, force)
}

// noColorEnv is what WithNoColor adds to a tool's environment.
func noColorEnv(ctx context.Context) []string {
	force, ok := ctx.Value(noColorKey{}).(bool)
	_, forced := os.LookupEnv("FORCE_COLOR")
	switch {
	case !ok || forced && !force:
		return nil
	case forced:
		return []string{"NO_COLOR=1", "FORCE_COLOR=0"}
	}
	return []string{"NO_COLOR=1"}
}

// quitting reports whether ctx's quit context, if any, has ended.
func quitting(ctx context.Context) bool {
	q, ok := ctx.Value(quitKey{}).(context.Context)
	return ok && q.Err() != nil
}

// WithLimit makes d the time limit of every run under ctx whose
// Options.Timeout is zero: how the tool-timeout setting reaches the tools
// an adapter starts. Zero leaves DefaultTimeout; a negative d means no
// limit.
func WithLimit(ctx context.Context, d time.Duration) context.Context {
	return context.WithValue(ctx, limitKey{}, d)
}

// Stopped reports whether the caller's context stopped the run.
func (r Result) Stopped() bool {
	return r.Err != nil && (errors.Is(r.Err, context.Canceled) || errors.Is(r.Err, context.DeadlineExceeded)) && !r.TimedOut()
}

// TimedOut reports whether the run passed its time limit.
func (r Result) TimedOut() bool {
	var timeout *TimeoutError
	return errors.As(r.Err, &timeout)
}

// TimeoutError is a run stopped at its time limit.
type TimeoutError struct {
	Command string
	Limit   time.Duration
}

func (e *TimeoutError) Error() string {
	return fmt.Sprintf("%s did not finish within %s and was stopped (the tool-timeout setting sets the limit)", e.Command, FormatDuration(e.Limit))
}

// NotFoundError is a tool that is not installed or not on PATH, nor any
// of the tools Or names, which would do instead.
type NotFoundError struct {
	Tool string
	Or   []string
}

func (e *NotFoundError) Error() string {
	switch len(e.Or) {
	case 0:
		return e.Tool + " is not installed or not on PATH"
	case 1:
		return "neither " + e.Tool + " nor " + e.Or[0] + " is installed or on PATH"
	}
	return "none of " + strings.Join(append([]string{e.Tool}, e.Or...), ", ") + " is installed or on PATH"
}
func (e *NotFoundError) Unwrap() error { return exec.ErrNotFound }

// Run runs c to completion, its time limit, or the end of ctx. The tool
// reads no input unless o.Stdin gives it some. Each output line is logged
// at debug level as it arrives. Under a history action (history.WithAction)
// the run is a step of that action, which records its start, end, exit
// status and, when it did not succeed, the output's last lines; the log
// then gets those only at debug level. Otherwise the start and the end are
// logged at info level with the folder, the duration and the exit status,
// and a failure is logged at error level with the output's last lines. A
// time limit or the end of ctx stops the tool and every process it
// started.
func Run(ctx context.Context, c Command, o Options) Result {
	if len(c.Argv) == 0 {
		return Result{Err: errors.New("no command to run")}
	}
	name := c.String()
	ctx, sp := timing.Start(ctx, timing.Process, c.Argv[0], name)
	defer sp.End()
	prefix := ""
	if o.Label != "" {
		prefix = o.Label + ": "
	}
	limit := o.Timeout
	if limit == 0 {
		limit = DefaultTimeout
		if d, ok := ctx.Value(limitKey{}).(time.Duration); ok && d != 0 {
			limit = d
		}
	}
	if starting, ok := ctx.Value(startKey{}).(func(Command)); ok && starting != nil {
		starting(c)
	}
	// The step exists before the output pipes' readers start, which read it.
	step := history.FromContext(ctx).StartStep(name, c.Dir)

	// The limit starts after the step does, so a timed-out step lasts at
	// least its limit.
	runCtx, cancel := ctx, context.CancelFunc(func() {})
	if limit > 0 {
		runCtx, cancel = context.WithTimeout(ctx, limit)
	}
	defer cancel()

	cmd := exec.CommandContext(runCtx, c.Argv[0], c.Argv[1:]...)
	cmd.Dir = c.Dir
	if extra := slices.Concat(noColorEnv(ctx), c.Env, c.ShownEnv); len(extra) > 0 {
		// cmd.Environ, not os.Environ: it sets PWD to c.Dir.
		cmd.Env = append(cmd.Environ(), extra...)
	}
	cmd.Stdin = o.Stdin // nil is the null device: a prompt fails instead of waiting
	cmd.WaitDelay = waitDelay

	info, failure := logging.Info, logging.Error
	if step != nil {
		// The action shows the run; the log keeps the detail for debugging.
		info, failure = logging.Debug, logging.Debug
	}

	file, direct := o.Output.(*os.File)
	_, terminalInput := o.Stdin.(*os.File)
	var lines *lineLog
	var stdout bytes.Buffer
	// guget reads the output through pipes of its own rather than
	// exec.Cmd's, so a stopped run can return once the tool has exited even
	// when a process the tool started still holds them open.
	var outputs pipes
	if !direct {
		notify, _ := ctx.Value(outputKey{}).(func())
		lines = &lineLog{tool: toolName(c.Argv[0]), capture: o.Capture, also: o.Output, step: step, notify: notify}
		var err error
		if o.Stdout {
			cmd.Stdout, err = outputs.add(&stdout)
			if err == nil {
				cmd.Stderr, err = outputs.add(lines)
			}
		} else {
			cmd.Stdout, err = outputs.add(lines)
			cmd.Stderr = cmd.Stdout
		}
		if err != nil {
			outputs.abandon()
			step.End(history.Failed, "could not start", nil)
			return Result{Err: fmt.Errorf("starting %s: %w", name, err)}
		}
	} else {
		cmd.Stdout, cmd.Stderr = file, file
		if o.Stdout {
			cmd.Stdout = &stdout
		}
	}
	group := newProcessTree(cmd, !direct && !terminalInput)
	cmd.Cancel = func() error { return group.stop(quitting(ctx)) }

	if c.Dir != "" {
		info("%sstarted %s (in %s)", prefix, name, c.Dir)
	} else {
		info("%sstarted %s", prefix, name)
	}
	start := time.Now()
	releaseTitle := holdConsoleTitle()
	defer releaseTitle()
	err := cmd.Start()
	outputs.started()
	if err == nil {
		group.started()
		err = cmd.Wait()
	}
	group.release()
	releaseTitle()
	if runCtx.Err() != nil {
		// Stopped: what the tool wrote before it exited is wanted, a
		// leftover process's output is not worth waiting for.
		outputs.wait(stopDrain)
	} else if !outputs.wait(waitDelay) {
		// The tool exited and left its pipes to a daemon (Gradle does on
		// Windows); its own output was complete when it exited.
		logging.Debug("%s%s left its output open after it exited", prefix, name)
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}
	if lines != nil {
		lines.flush()
	}
	result := Result{Duration: time.Since(start)}
	if o.Stdout {
		result.Stdout = outputs.snapshot(&stdout)
	}
	if lines != nil {
		result.Tail = lines.tail()
		if o.Capture {
			result.Output = lines.captured()
		}
	}
	took := FormatDuration(result.Duration)
	switch {
	case err == nil:
		info("%sfinished %s in %s (exit status 0)", prefix, name, took)
		step.End(history.Succeeded, "", nil)
		return result
	case errors.Is(err, exec.ErrNotFound):
		result.Err = &NotFoundError{Tool: c.Argv[0], Or: c.Or}
		failure("%scould not run %s: %v", prefix, name, result.Err)
		step.End(history.Failed, "not installed or not on PATH", nil)
		return result
	case ctx.Err() != nil:
		result.Err = ctx.Err()
		info("%sstopped %s after %s%s", prefix, name, took, tailText(result.Tail, "; its last output:"))
		step.End(history.Stopped, "stopped", result.Tail)
		return result
	case runCtx.Err() != nil:
		result.Err = &TimeoutError{Command: name, Limit: limit}
		failure("%s%s timed out after %s; stopped it and the processes it started%s", prefix, name, took, tailText(result.Tail, "; its last output:"))
		step.End(history.TimedOut, "timed out after "+FormatDuration(limit), result.Tail)
		return result
	}
	result.Err = err
	failure("%s%s failed after %s (%s)%s", prefix, name, took, exitText(err), tailText(result.Tail, "; its last output:"))
	step.End(history.Failed, shortExitText(err), result.Tail)
	return result
}

// shortExitText is how a failed tool ended, for a history step: "exit 1".
func shortExitText(err error) string {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if code := exit.ExitCode(); code >= 0 {
			return fmt.Sprintf("exit %d", signedExitCode(code))
		}
	}
	return err.Error()
}

// exitText describes how a failed tool ended.
func exitText(err error) string {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if code := exit.ExitCode(); code >= 0 {
			return fmt.Sprintf("exit status %d", signedExitCode(code))
		}
	}
	return err.Error()
}

// signedExitCode is an exit status as the tool set it. Windows keeps a
// process's exit code as 32 unsigned bits and Go reports them unsigned, so
// npm's -4048 (a libuv error) reads 4294963248; the code is read back as
// the signed number the tool returned. Other codes are unchanged.
func signedExitCode(code int) int {
	if c := int64(code); c > math.MaxInt32 && c <= math.MaxUint32 {
		return int(int32(uint32(c)))
	}
	return code
}

// tailText is the output lines after a heading, one per line, or "" when
// there are none.
func tailText(lines []string, heading string) string {
	if len(lines) == 0 {
		return ""
	}
	return heading + "\n" + strings.Join(lines, "\n")
}

// FormatDuration writes d the way the TUI shows elapsed time: 850ms, 12s,
// 2m05s, 10m, 1h02m.
func FormatDuration(d time.Duration) string { return history.FormatDuration(d) }

// toolName is the program's name for log lines: npm for
// C:\Program Files\nodejs\npm.cmd.
func toolName(program string) string {
	base := filepath.Base(strings.ReplaceAll(program, `\`, "/"))
	switch ext := filepath.Ext(base); strings.ToLower(ext) {
	case ".exe", ".cmd", ".bat":
		base = strings.TrimSuffix(base, ext)
	}
	return base
}

// maxLine bounds a line kept in memory; a longer run without a line break
// is logged in pieces.
const maxLine = 8 << 10

// lineLog receives a tool's output, logs each line at debug level as it
// arrives, and keeps the last TailLines lines. A carriage return ends a
// line too, so a progress bar's updates are lines of their own. exec.Cmd
// writes to it from one goroutine at a time when stdout and stderr share
// it.
type lineLog struct {
	mu      sync.Mutex
	tool    string
	step    *history.StepRef
	notify  func()
	capture bool
	also    io.Writer
	all     bytes.Buffer
	partial []byte
	last    []string
	next    int
}

func (l *lineLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.also != nil {
		l.also.Write(p)
	}
	if l.capture {
		l.all.Write(p)
	}
	for _, b := range p {
		switch {
		case b == '\n' || b == '\r':
			l.end()
		default:
			l.partial = append(l.partial, b)
			if len(l.partial) >= maxLine {
				l.end()
			}
		}
	}
	return len(p), nil
}

// end finishes the line being read; an empty one is dropped.
func (l *lineLog) end() {
	line := strings.TrimRight(string(l.partial), " \t")
	l.partial = l.partial[:0]
	if strings.TrimSpace(line) == "" {
		return
	}
	logging.Debug("%s: %s", l.tool, line)
	l.step.Output()
	if l.notify != nil {
		l.notify()
	}
	if len(l.last) < TailLines {
		l.last = append(l.last, line)
		return
	}
	l.last[l.next] = line
	l.next = (l.next + 1) % TailLines
}

// captured is a copy of the whole output kept so far.
func (l *lineLog) captured() []byte {
	l.mu.Lock()
	defer l.mu.Unlock()
	return bytes.Clone(l.all.Bytes())
}

func (l *lineLog) flush() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.end()
}

// tail returns the kept lines, oldest first.
func (l *lineLog) tail() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]string, 0, len(l.last))
	out = append(out, l.last[l.next:]...)
	return append(out, l.last[:l.next]...)
}

// pipes are the output pipes of one run: each copies what the tool writes
// to a writer until every process holding the write end has closed it.
type pipes struct {
	writers []*os.File // the tool's ends, closed in guget once it started
	readers []*os.File
	done    []chan struct{}
	mu      sync.Mutex // guards the writers' buffers once abandoned
}

// add makes a pipe whose output goes to w and returns the tool's end.
func (p *pipes) add(w io.Writer) (*os.File, error) {
	r, wr, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer r.Close()
		buf := make([]byte, 32<<10)
		for {
			n, err := r.Read(buf)
			if n > 0 {
				p.mu.Lock()
				w.Write(buf[:n])
				p.mu.Unlock()
			}
			if err != nil {
				return
			}
		}
	}()
	p.writers = append(p.writers, wr)
	p.readers = append(p.readers, r)
	p.done = append(p.done, done)
	return wr, nil
}

// started closes guget's copies of the tool's ends, so the copies end
// once the tool and what it started have closed theirs.
func (p *pipes) started() {
	for _, w := range p.writers {
		w.Close()
	}
	p.writers = nil
}

// wait waits up to d for every copy to end, and reports whether they did.
// Copies still running go on in the background until the processes
// holding the pipes exit.
func (p *pipes) wait(d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	for _, done := range p.done {
		select {
		case <-done:
		case <-timer.C:
			return false
		}
	}
	return true
}

// abandon closes both ends of pipes a failed start leaves.
func (p *pipes) abandon() {
	p.started()
	for _, r := range p.readers {
		r.Close()
	}
}

// snapshot copies buf while a background copy may still write to it.
func (p *pipes) snapshot(buf *bytes.Buffer) []byte {
	p.mu.Lock()
	defer p.mu.Unlock()
	return bytes.Clone(buf.Bytes())
}
