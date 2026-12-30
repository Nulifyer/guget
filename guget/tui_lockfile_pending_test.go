package main

import (
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/cargo"
	"github.com/nulifyer/guget/internal/logging"
	ui "github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// quits reports whether effect quits the app.
func quits(effect ui.Effect) bool {
	if effect == nil {
		return false
	}
	_, quit := effect().(ui.QuitEvent)
	return quit
}

// q quits at once when no lockfile move waits. While moves wait, q asks
// first with Cancel focused, since quitting drops them: enter, esc, and q
// keep guget open, y quits and logs what it dropped. Ctrl+C quits at once.
func TestQuitAsksWhileLockfileMovesWait(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	if !quits(m.HandleEvent(ui.KeyPress(ui.Key{Code: 'q', Text: "q"}))) {
		t.Fatal("q with nothing waiting did not quit")
	}

	m, _, _ = newActionTestApp(t, "")
	m.ctx.Width, m.ctx.Height = 120, 40
	saved := logging.Current()
	t.Cleanup(func() { logging.Restore(saved) })
	var out syncBuffer
	logging.SetOutput(&out)
	logging.SetLevel(logging.LevelInfo)
	m.eco.moves = pendingMoves{{eco: ecosystem.NPM, name: "react", version: "19.3.1", lockfile: m.projectDir + "/web/package-lock.json", manifests: []string{m.projectDir + "/web/package.json"}}}

	for _, cancel := range []ui.Key{{Code: ui.KeyEnter}, {Code: ui.KeyEscape}, {Code: 'q', Text: "q"}} {
		if quits(m.HandleEvent(ui.KeyPress(ui.Key{Code: 'q', Text: "q"}))) || !m.confirmQuit.active {
			t.Fatal("q with a move waiting did not ask")
		}
		frame := text.Strip(m.confirmQuit.Render())
		for _, want := range []string{"Quit with 1 lockfile move not made?", "react 19.3.1", "r or R makes them"} {
			if !strings.Contains(frame, want) {
				t.Errorf("the question lacks %q:\n%s", want, frame)
			}
		}
		// A move also waits after a restore that failed.
		if strings.Contains(frame, "Nothing ran") {
			t.Errorf("the question says nothing ran:\n%s", frame)
		}
		if quits(m.HandleEvent(ui.KeyPress(cancel))) || m.confirmQuit.active {
			t.Fatalf("%v did not cancel", cancel)
		}
		if len(m.eco.moves) != 1 {
			t.Fatal("cancel dropped the move")
		}
	}

	// Moving to Quit and pressing enter quits; so does y.
	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'q', Text: "q"}))
	m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyRight}))
	if !quits(m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEnter}))) {
		t.Fatal("enter on Quit did not quit")
	}
	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'q', Text: "q"}))
	if !quits(m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y', Text: "y"}))) {
		t.Fatal("y did not quit")
	}
	if logged := out.String(); !strings.Contains(logged, "Quit with 1 lockfile move not made: react 19.3.1 (web/package-lock.json)") {
		t.Errorf("the log does not keep the dropped move:\n%s", logged)
	}

	if !quits(m.HandleEvent(ctrl('c'))) {
		t.Error("ctrl+c did not quit at once")
	}
}

// q asks too while changes wait behind a running command, which quitting
// drops.
func TestQuitAsksWhileChangesAreQueued(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	m.ctx.Width, m.ctx.Height = 120, 40
	held := func(*App) bool { return true }
	m.actionQueue = []queuedAction{{key: "u", name: "vite", label: "vite", waits: held}, {key: "d", name: "react", label: "remove react", waits: held}}
	if quits(m.HandleEvent(ui.KeyPress(ui.Key{Code: 'q', Text: "q"}))) || !m.confirmQuit.active {
		t.Fatal("q with changes queued did not ask")
	}
	frame := text.Strip(m.confirmQuit.Render())
	for _, want := range []string{"2 queued changes", "vite", "remove react"} {
		if !strings.Contains(frame, want) {
			t.Errorf("the question lacks %q:\n%s", want, frame)
		}
	}
	if quits(m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEnter}))) || m.confirmQuit.active {
		t.Fatal("enter did not cancel")
	}
	if len(m.actionQueue) != 2 {
		t.Fatal("cancel dropped the queue")
	}
	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'q', Text: "q"}))
	if !quits(m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y', Text: "y"}))) {
		t.Fatal("y did not quit")
	}
}

// A move stops waiting once the reload shows the lockfile has it, or the
// package or its range is gone.
func TestReloadDropsMovesThatNoLongerWait(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	a := versioningAdapter{v: cargo.New(cargo.Options{}).Versioning()}
	p := &ecoProject{adapter: a, project: ecosystem.Project{Ecosystem: ecosystem.Cargo, Manifest: "/w/Cargo.toml", Lockfile: "/w/Cargo.lock",
		Dependencies: []ecosystem.Dependency{{Name: "serde", Spec: "1.0.190", EffectiveSpec: "1.0.190", Resolved: "1.0.193"}, {Name: "regex", Spec: "1", EffectiveSpec: "1", Resolved: "1.5.0"}}}}
	m.eco.projects = []*ecoProject{p}
	move := func(name, version string) pendingMove {
		return pendingMove{eco: ecosystem.Cargo, name: name, version: version, lockfile: "/w/Cargo.lock", manifests: []string{"/w/Cargo.toml"}}
	}
	m.eco.moves = pendingMoves{move("serde", "1.0.200"), move("regex", "1.5.0"), move("gone", "1.0.0"), move("serde", "2.0.0")}
	m.keepMoves()
	if len(m.eco.moves) != 1 || m.eco.moves[0].name != "serde" || m.eco.moves[0].version != "1.0.200" {
		t.Errorf("moves = %+v, want serde 1.0.200 alone", m.eco.moves)
	}
}
