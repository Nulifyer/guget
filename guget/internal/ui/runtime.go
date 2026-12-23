package ui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nulifyer/guget/internal/ui/term"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// frameInterval is the shortest time between two drawn frames.
const frameInterval = 16 * time.Millisecond

// Runtime serializes component mutations, runs effects asynchronously, and
// commits bounded frames. Send applies backpressure without spawning goroutines.
type Runtime struct {
	ctx     context.Context
	cancel  context.CancelFunc
	root    Component
	events  chan Event
	effects sync.WaitGroup
	// asksBackground is set by AskBackground.
	asksBackground bool
}

func NewRuntime(parent context.Context, root Component) *Runtime {
	ctx, cancel := context.WithCancel(parent)
	return &Runtime{ctx: ctx, cancel: cancel, root: root, events: make(chan Event, 256)}
}

// AskBackground makes Run ask the terminal for its background color as it
// starts. A terminal that answers sends the root a BackgroundEvent, after the
// first frame or later on a slow connection. Call it before Run.
func (r *Runtime) AskBackground() { r.asksBackground = true }

// Context belongs to this runtime, including a user-requested quit. Components
// use it for background work so shutdown can cancel and drain file recovery.
func (r *Runtime) Context() context.Context { return r.ctx }

func (r *Runtime) shutdown() {
	r.cancel()
	r.root.Disconnect()
	r.effects.Wait()
}
func (r *Runtime) Send(e Event) {
	if e == nil {
		return
	}
	select {
	case r.events <- e:
	case <-r.ctx.Done():
	}
}
func (r *Runtime) schedule(effect Effect) {
	if effect == nil || r.ctx.Err() != nil {
		return
	}
	r.effects.Add(1)
	go func() {
		defer r.effects.Done()
		defer func() {
			if p := recover(); p != nil {
				r.Send(effectFailed{fmt.Errorf("background operation: %v", p)})
			}
		}()
		select {
		case <-r.ctx.Done():
			return
		default:
		}
		result := effect()
		switch e := result.(type) {
		case Effects:
			for _, effect := range e {
				r.schedule(effect)
			}

		default:
			r.Send(result)
		}
	}()
}
func (r *Runtime) Run() (err error) {
	terminal, err := term.OpenTerminal()
	if err != nil {
		r.cancel()
		return err
	}
	defer func() { err = errors.Join(err, terminal.Restore()) }()
	defer r.shutdown()
	enter := enterTerminalScreen
	if r.asksBackground {
		enter += askTerminalBackground
	}
	output, err := newTerminalOutput(r.ctx, enter)
	if err != nil {
		return err
	}
	defer output.Close()
	resize, stopResize := term.WatchResize()
	defer stopResize()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	input, closeInput, err := openInput()
	if err != nil {
		return err
	}
	inputDone := make(chan struct{})
	// answered is closed once the terminal said what its background is.
	answered, asked := make(chan struct{}), time.Now()
	defer func() {
		if r.asksBackground {
			r.awaitAnswer(answered, inputDone, asked)
		}
		r.cancel()
		closeInput()
		<-inputDone
	}()
	reader := term.NewKeyReader(input)
	reader.AwaitBackground(r.asksBackground)
	go func() {
		defer close(inputDone)
		waiting := true
		for {
			e, err := reader.Read()
			if err != nil {
				r.Send(inputClosed{err})
				return
			}
			if r.asksBackground && waiting && !reader.AwaitsBackground() {
				waiting = false
				close(answered)
			}
			if e := decodeInput(e); e != nil {
				if probe != nil {
					r.Send(stampedEvent{e, time.Now()})
				} else {
					r.Send(e)
				}
			}
			select {
			case <-r.ctx.Done():
				return
			default:
			}
		}
	}()
	r.schedule(r.root.HandleEvent(ResizeEvent{terminal.Width, terminal.Height}))
	r.schedule(r.root.Connect())
	var frame Frame
	// draw reports whether the frame differs from the one before it.
	shown, drawn := "", false
	// keysAt are when the keys handled since the last frame were read,
	// while a probe measures latency.
	var keysAt []time.Time
	draw := func() bool {
		var started time.Time
		if probe != nil {
			started = time.Now()
		}
		next := r.root.Render()
		if probe != nil {
			now := time.Now()
			keys := make([]time.Duration, len(keysAt))
			for i, at := range keysAt {
				keys[i] = now.Sub(at)
			}
			keysAt = keysAt[:0]
			probe.Drawn(now.Sub(started), keys)
		}
		changed := !drawn || next.Content != shown
		shown, drawn = next.Content, true
		output.Submit(next, terminal.Width, terminal.Height)
		return changed
	}
	draw()
	// A frame is committed at most every 16ms while input and result events keep
	// flowing. Continuous metadata or log events cannot starve keyboard handling.
	pacer := framePacer{interval: frameInterval, last: time.Now()}
	frameTimer := time.NewTimer(frameInterval)
	frameTimer.Stop()
	defer frameTimer.Stop()
	scheduleDraw := func() {
		if ready, wait := pacer.next(time.Now()); ready {
			if !draw() {
				pacer.unchanged()
			}
		} else if wait > 0 {
			frameTimer.Reset(wait)
		}
	}
	resizePending := false
	for {
		select {
		case <-r.ctx.Done():
			return nil
		case <-signals:
			return nil
		case commit := <-output.Committed():
			if commit.err != nil {
				return commit.err
			}
			frame = commit.frame
		case <-resize:
			if !resizePending {
				resizePending = true
				r.schedule(func() Event {
					width, height, sizeErr := terminal.Size()
					return terminalSizeResult{width, height, sizeErr}
				})
			}
		case e := <-r.events:
			var handled time.Time
			var waited time.Duration
			if probe != nil {
				handled = time.Now()
				if stamped, ok := e.(stampedEvent); ok {
					e, waited = stamped.event, handled.Sub(stamped.at)
					keysAt = append(keysAt, stamped.at)
				}
			}
			switch e := e.(type) {
			case terminalSizeResult:
				resizePending = false
				if e.err != nil || e.width == terminal.Width && e.height == terminal.Height {
					continue
				}
				terminal.Width, terminal.Height = e.width, e.height
				output.Invalidate()
				r.schedule(r.root.HandleEvent(ResizeEvent{e.width, e.height}))
			case QuitEvent:
				return nil
			case effectFailed:
				return e.err
			case inputClosed:
				if e.err == io.EOF {
					return nil
				}
				return e.err
			case MouseEvent:
				effect, mouseErr := dispatchCommittedMouse(&frame, output.Committed(), e)
				if mouseErr != nil {
					return mouseErr
				}
				r.schedule(effect)
			default:
				r.schedule(r.root.HandleEvent(e))
			}
			if probe != nil {
				probe.Handled(e, waited, time.Since(handled))
			}
			pacer.dirty = true
			scheduleDraw()
		case <-frameTimer.C:
			pacer.armed = false
			scheduleDraw()
		}
	}
}

// answerWait is how long after the question a quit waits for the terminal's
// answer. One that has not answered by then most likely never does.
const answerWait = time.Second

// awaitAnswer keeps reading the input after a quit until the terminal has
// answered: an answer that comes later would be typed into the shell.
func (r *Runtime) awaitAnswer(answered, inputDone <-chan struct{}, asked time.Time) {
	late := time.NewTimer(answerWait - time.Since(asked))
	defer late.Stop()
	for {
		select {
		case <-answered:
			return
		case <-inputDone:
			return
		case <-r.ctx.Done():
			return
		case <-late.C:
			return
		case <-r.events: // the reader must not wait to hand over a key
		}
	}
}

// framePacer draws at most one frame per interval. A change after an idle
// interval draws at once, so a key press does not wait for a ticker phase;
// changes within the interval share one frame at its end.
//
// A draw that showed nothing new does not hold back the next one. A key press
// often changes nothing itself and its result arrives a few milliseconds
// later; that result must not wait out an interval behind an identical frame.
// Only one such draw is free, so events that change nothing still cause at
// most two renders per interval.
type framePacer struct {
	interval time.Duration
	last     time.Time // when the last frame was drawn
	dirty    bool      // a change is not yet drawn
	armed    bool      // a wait for the end of the interval is pending
	free     bool      // the next draw need not wait: the last one showed nothing new
	wasFree  bool      // the last draw was a free one
}

// next reports whether to draw at now. Otherwise wait is how long until the
// interval ends; it is zero when nothing changed or a wait is pending.
func (p *framePacer) next(now time.Time) (draw bool, wait time.Duration) {
	if !p.dirty || p.armed {
		return false, 0
	}
	if wait := p.interval - now.Sub(p.last); wait > 0 && !p.free {
		p.armed = true
		return false, wait
	}
	p.last, p.dirty, p.wasFree, p.free = now, false, p.free, false
	return true, 0
}

// unchanged records that the draw next just allowed showed the same frame as
// the one before it.
func (p *framePacer) unchanged() { p.free = !p.wasFree }

func dispatchCommittedMouse(frame *Frame, commits <-chan outputCommit, event MouseEvent) (Effect, error) {
	// A select may choose input while a newer visible frame acknowledgement is
	// also ready. Bind the click to the newest committed geometry first.
	for {
		select {
		case commit := <-commits:
			if commit.err != nil {
				return nil, commit.err
			}
			*frame = commit.frame
		default:
			if frame.OnMouse != nil {
				return frame.OnMouse(event), nil
			}
			return nil, nil
		}
	}
}

type inputClosed struct{ err error }
type effectFailed struct{ err error }
type terminalSizeResult struct {
	width, height int
	err           error
}

func decodeInput(event term.InputMsg) Event {
	switch e := event.(type) {
	case term.Key:
		codes := map[term.KeyKind]rune{term.KeyEnter: KeyEnter, term.KeyTab: KeyTab, term.KeyBackTab: KeyTab, term.KeyBackspace: KeyBackspace, term.KeyEsc: KeyEscape, term.KeyUp: KeyUp, term.KeyDown: KeyDown, term.KeyLeft: KeyLeft, term.KeyRight: KeyRight, term.KeyHome: KeyHome, term.KeyEnd: KeyEnd, term.KeyPgUp: KeyPgUp, term.KeyPgDn: KeyPgDown, term.KeyDelete: KeyDelete}
		k := Key{Code: e.Rune}
		if code, ok := codes[e.Kind]; ok {
			k.Code = code
		}
		if e.Ctrl {
			k.Mod |= ModCtrl
		}
		if e.Alt {
			k.Mod |= ModAlt
		}
		if e.Shift || e.Kind == term.KeyBackTab {
			k.Mod |= ModShift
		}
		return KeyPress(k)
	case term.PasteMsg:
		return PasteEvent{e.Text}
	case term.BackgroundMsg:
		return BackgroundEvent{Dark: e.Dark()}
	case term.MouseMsg:
		buttons := map[term.MouseButton]MouseButton{term.MouseButtonLeft: MouseLeft, term.MouseButtonMiddle: MouseMiddle, term.MouseButtonRight: MouseRight, term.MouseButtonWheelUp: MouseWheelUp, term.MouseButtonWheelDown: MouseWheelDown, term.MouseButtonWheelLeft: MouseWheelLeft, term.MouseButtonWheelRight: MouseWheelRight}
		button, ok := buttons[e.Button]
		m := Mouse{X: e.X - 1, Y: e.Y - 1, Button: button, Shift: e.Shift, Ctrl: e.Ctrl, Alt: e.Alt}
		switch e.Action {
		case term.MouseActionRelease:
			return MouseRelease(m)
		case term.MouseActionMotion:
			// Motion is reported only with a button held (mode 1002).
			if !ok {
				return nil
			}
			return MouseDrag(m)
		}
		if !ok {
			return nil
		}
		switch button {
		case MouseWheelUp, MouseWheelDown, MouseWheelLeft, MouseWheelRight:
			return MouseWheel(m)
		}
		return MouseClick(m)
	}
	return nil
}

// Screen diffs rendered rows, clears stale cells, and bounds every write to the
// terminal. A frame's final row never emits a newline, avoiding terminal scroll.
type Screen struct {
	out         io.Writer
	prev        []string
	w, h        int
	mouse       MouseMode
	initialized bool
}

func NewScreen(out io.Writer) *Screen { return &Screen{out: out} }
func (s *Screen) Invalidate()         { s.prev = nil }
func (s *Screen) Draw(frame Frame, w, h int) error {
	if w < 1 || h < 1 {
		return nil
	}
	if s.w != w || s.h != h {
		s.Invalidate()
		s.w = w
		s.h = h
	}
	lines := strings.Split(frame.Content, "\n")
	next := make([]string, h)
	var b strings.Builder
	if !s.initialized || frame.MouseMode != s.mouse {
		if frame.MouseMode == MouseModeNone {
			b.WriteString("\x1b[?1002;1006l")
		} else {
			b.WriteString("\x1b[?1002;1006h")
		}
		s.mouse = frame.MouseMode
		s.initialized = true
	}
	// Synchronized output keeps changed rows in one visible commit on terminals
	// supporting mode 2026. Other terminals ignore it.
	head := b.Len()
	b.WriteString("\x1b[?2026h")
	changed := false
	for i := range next {
		if i < len(lines) {
			next[i] = text.Truncate(lines[i], w, "")
		}
		if i < len(s.prev) && next[i] == s.prev[i] {
			continue
		}
		changed = true
		// Erase the old row before drawing. Erasing after a full row would
		// run with the cursor on the last column and a wrap pending, and the
		// Windows console then erases that column.
		fmt.Fprintf(&b, "\x1b[%d;1H\x1b[0m\x1b[K%s\x1b[0m\x1b]8;;\x1b\\", i+1, next[i])
	}
	b.WriteString("\x1b[?2026l")
	out := b.String()
	if !changed {
		// Nothing changed, as when the spinner ticks with no spinner on
		// screen: write only a mouse mode change, if any.
		out = out[:head]
	}
	if out == "" {
		s.prev = next
		return nil
	}
	if _, err := io.WriteString(s.out, out); err != nil {
		return err
	}
	s.prev = next
	return nil
}
