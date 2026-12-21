// Package history records what guget does in a TUI session as actions: a
// key the user pressed, or a job guget started on its own, with the
// commands it ran (steps) and notes about it. The TUI's log panel shows
// actions as a history, and --log-file gets their plain-text form.
//
// The code that runs a command does not format log lines: it finds its
// action in the context (FromContext) and reports the step's start,
// output and end to it. Every method of a nil *Action or *StepRef does
// nothing, so a run outside any action, such as a CLI command, needs no
// checks.
package history

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/timing"
)

// Outcome is how an action or a step ended.
type Outcome int

const (
	Running Outcome = iota
	Succeeded
	Failed
	Stopped
	TimedOut
)

// Glyph is the outcome's mark in the log: ✓, ✗, ■ (stopped), ⏱ (timed
// out), or … while it runs.
func (o Outcome) Glyph() string {
	switch o {
	case Succeeded:
		return "✓"
	case Failed:
		return "✗"
	case Stopped:
		return "■"
	case TimedOut:
		return "⏱"
	}
	return "…"
}

// Level is the log level an action that ended this way is written at:
// error for a failure or a timeout, info otherwise.
func (o Outcome) Level() logging.Level {
	if o == Failed || o == TimedOut {
		return logging.LevelError
	}
	return logging.LevelInfo
}

// Step is one command an action ran.
type Step struct {
	Command string
	// Dir is the folder the command ran in; empty is guget's own.
	Dir        string
	Start, End time.Time
	// LastOutput is when the command last wrote a line; zero when it has
	// written none.
	LastOutput time.Time
	Outcome    Outcome
	// Exit says how a command that did not succeed ended: "exit 1", "not
	// installed or not on PATH", "timed out after 8s".
	Exit string
	// Tail is the command's last output lines when it did not succeed.
	Tail []string
}

// Note is a line about an action that is not a command: why a project
// was restored, the summary the status row showed.
type Note struct {
	Level logging.Level
	Text  string
}

// Item is a step or a note, in the order they happened.
type Item struct {
	Step *Step
	Note *Note
}

// Action is one entry of the history. It is safe for concurrent use: the
// TUI starts and ends it on its event loop while tool runs report steps
// from their own goroutines.
type Action struct {
	mu         sync.Mutex
	key, title string
	start, end time.Time
	outcome    Outcome
	items      []Item
	holds      int
	onStep     func(Step)
	now        func() time.Time
	version    atomic.Uint64
	span       timing.Span
}

// New starts an action that key (the key pressed, or "" for a job guget
// started) began, described by title, such as "restore all". now is the
// clock; nil is time.Now.
func New(key, title string, now func() time.Time) *Action {
	if now == nil {
		now = time.Now
	}
	a := &Action{key: key, title: title, now: now, span: timing.Begin(timing.UI, "action", title)}
	a.start = now()
	return a
}

// Hold counts one more job of the action as running. An action with jobs
// ends when the last one releases it.
func (a *Action) Hold() {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.holds++
	a.mu.Unlock()
}

// Release ends one job of the action, and the action when it was the
// last. It reports whether the action ended.
func (a *Action) Release() bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	a.holds--
	last := a.holds <= 0
	a.mu.Unlock()
	if last {
		a.Finish(Running)
	}
	return last
}

// Finish ends the action with outcome, or, given Running, with the
// outcome its steps add up to: failed when one failed, else timed out,
// else stopped, else succeeded. Finishing twice keeps the first end.
func (a *Action) Finish(outcome Outcome) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.end.IsZero() {
		return
	}
	if outcome == Running {
		outcome = a.stepsOutcome()
	}
	a.end, a.outcome = a.now(), outcome
	a.version.Add(1)
	a.span.Int("outcome", int64(outcome))
	a.span.End()
}

// Settle ends the action as an expected state that its notes explain, not
// as a failure: a step that failed keeps its exit status but not its
// output, and the action ends succeeded. T reads the graph of a project
// that is not restored with a command that fails; the note saying to
// restore is the whole story, and the command's output only repeats it.
func (a *Action) Settle() {
	if a == nil {
		return
	}
	a.mu.Lock()
	for _, item := range a.items {
		if item.Step != nil && item.Step.Outcome == Failed {
			item.Step.Tail = nil
		}
	}
	a.mu.Unlock()
	a.version.Add(1)
	a.Finish(Succeeded)
}

func (a *Action) stepsOutcome() Outcome {
	seen := map[Outcome]bool{}
	for _, item := range a.items {
		if item.Step != nil {
			seen[item.Step.Outcome] = true
		}
		if item.Note != nil && item.Note.Level == logging.LevelError {
			seen[Failed] = true
		}
	}
	for _, o := range []Outcome{Failed, TimedOut, Stopped} {
		if seen[o] {
			return o
		}
	}
	return Succeeded
}

// Note adds a line to the action.
func (a *Action) Note(level logging.Level, text string) {
	if a == nil || strings.TrimSpace(text) == "" {
		return
	}
	a.mu.Lock()
	a.items = append(a.items, Item{Note: &Note{Level: level, Text: logging.RedactMessage(text)}})
	a.mu.Unlock()
	a.version.Add(1)
}

// Running reports whether the action has not ended.
func (a *Action) Running() bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.end.IsZero()
}

// Version changes whenever the action does, so a view of it can tell it
// is out of date without copying it.
func (a *Action) Version() uint64 {
	if a == nil {
		return 0
	}
	return a.version.Load()
}

// StepRef is a running step, for the code that runs its command.
type StepRef struct {
	a    *Action
	step *Step
}

// OnStepStart has fn called with each step as it starts, on the
// goroutine that starts it, so a log file can record a command while it
// runs.
func (a *Action) OnStepStart(fn func(Step)) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.onStep = fn
	a.mu.Unlock()
}

// StartStep records that command started in dir.
func (a *Action) StartStep(command, dir string) *StepRef {
	if a == nil {
		return nil
	}
	step := &Step{Command: logging.RedactMessage(command), Dir: dir, Start: a.now()}
	a.mu.Lock()
	a.items = append(a.items, Item{Step: step})
	onStep, started := a.onStep, *step
	a.mu.Unlock()
	a.version.Add(1)
	if onStep != nil {
		onStep(started)
	}
	return &StepRef{a: a, step: step}
}

// Output records that the command wrote a line. The running block uses it
// to say how long a command has been silent.
func (r *StepRef) Output() {
	if r == nil {
		return
	}
	r.a.mu.Lock()
	r.step.LastOutput = r.a.now()
	r.a.mu.Unlock()
}

// End records how the command ended. exit and tail are for a command that
// did not succeed.
func (r *StepRef) End(outcome Outcome, exit string, tail []string) {
	if r == nil {
		return
	}
	kept := make([]string, len(tail))
	for i, line := range tail {
		kept[i] = logging.RedactMessage(line)
	}
	r.a.mu.Lock()
	r.step.End, r.step.Outcome, r.step.Exit, r.step.Tail = r.a.now(), outcome, exit, kept
	r.a.mu.Unlock()
	r.a.version.Add(1)
}

// View is a copy of an action at one moment, for drawing it.
type View struct {
	Key, Title string
	Start, End time.Time
	Outcome    Outcome
	Items      []Item
	Version    uint64
}

// Running reports whether the action had not ended when the view was
// taken.
func (v View) Running() bool { return v.End.IsZero() }

// View copies the action.
func (a *Action) View() View {
	if a == nil {
		return View{}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	v := View{Key: a.key, Title: a.title, Start: a.start, End: a.end, Outcome: a.outcome, Version: a.version.Load()}
	v.Items = make([]Item, len(a.items))
	for i, item := range a.items {
		if item.Step != nil {
			step := *item.Step
			v.Items[i].Step = &step
		}
		if item.Note != nil {
			note := *item.Note
			v.Items[i].Note = &note
		}
	}
	return v
}

type actionKey struct{}

// WithAction makes a the action of every step run under ctx.
func WithAction(ctx context.Context, a *Action) context.Context {
	return context.WithValue(ctx, actionKey{}, a)
}

// FromContext is the action of ctx, or nil.
func FromContext(ctx context.Context) *Action {
	if ctx == nil {
		return nil
	}
	a, _ := ctx.Value(actionKey{}).(*Action)
	return a
}

// Infof adds a note to ctx's action, or logs it at info level when ctx
// has none.
func Infof(ctx context.Context, format string, args ...any) {
	text := fmt.Sprintf(format, args...)
	if a := FromContext(ctx); a != nil {
		a.Note(logging.LevelInfo, text)
		return
	}
	logging.Info("%s", text)
}

// FormatDuration writes d the way guget shows elapsed time: 850ms, 12s,
// 2m05s, 10m, 1h02m.
func FormatDuration(d time.Duration) string {
	switch {
	case d < time.Second:
		return fmt.Sprintf("%dms", d.Milliseconds())
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour && int(d.Seconds())%60 == 0:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < time.Hour:
		return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	case int(d.Minutes())%60 == 0:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
}
