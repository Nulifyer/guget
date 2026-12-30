package main

import (
	"strings"
	"testing"
	"time"

	ui "github.com/nulifyer/guget/internal/ui"
)

const followTestProject = `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0"/><PackageReference Include="B" Version="1.0.0"/><PackageReference Include="C" Version="1.0.0"/></ItemGroup></Project>`

// drainActions runs effect and every event the work sends until nothing
// runs, waits, or loads.
func drainActions(t *testing.T, m *App, messages <-chan ui.Event, effect ui.Effect) {
	t.Helper()
	effects := []ui.Effect{effect}
	deadline := time.After(10 * time.Second)
	for {
		for len(effects) > 0 {
			e := effects[0]
			effects = effects[1:]
			if e == nil {
				continue
			}
			msg := e()
			if batch, ok := msg.(ui.Effects); ok {
				effects = append(effects, batch...)
				continue
			}
			effects = append(effects, m.HandleEvent(msg))
		}
		if !m.actionBusy() && len(m.actionQueue) == 0 && m.ctx.PendingPackages.Len() == 0 {
			return
		}
		select {
		case msg := <-messages:
			effects = append(effects, m.HandleEvent(msg))
		case <-deadline:
			t.Fatalf("the work did not end: queue %v status %q", m.queuedNames(), m.ctx.StatusLine)
		}
	}
}

// An update pressed on the row under the cursor keeps the row, so the next
// package comes under it (a held u walks the list). A queued update that
// runs while the cursor is on another package leaves the cursor on that
// package however the list re-sorts.
func TestQueuedUpdateLeavesTheCursorOnItsPackage(t *testing.T) {
	m, messages, _ := newActionTestApp(t, followTestProject)
	m.HandleEvent(ui.ResizeEvent{Width: 180, Height: 40})
	if got := m.packages.rows[0].name; got != "A" {
		t.Fatalf("first row %s, want A", got)
	}
	save := afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"})))
	if !m.ctx.Saving {
		t.Fatalf("u on A did not start: %q", m.ctx.StatusLine)
	}
	m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyDown}))
	afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"})))
	m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyDown}))
	if selectedActionPackage(m) != "C" || strings.Join(m.queuedNames(), ",") != "B" {
		t.Fatalf("selected %s, queue %v", selectedActionPackage(m), m.queuedNames())
	}
	// A moves to the bottom, then B: C ends on top, and the cursor with it.
	drainActions(t, m, messages, save)
	if !strings.Contains(m.ctx.StatusLine, "Updated B to 2.0.0") {
		t.Fatalf("status %q", m.ctx.StatusLine)
	}
	if got := selectedActionPackage(m); got != "C" {
		t.Fatalf("after A and B updated, the cursor is on %s, want C, where it was", got)
	}
}

// A lockfile command's reload comes a second or more after the key: the
// cursor stays on the package it is on, unless a held u (repeats, or
// presses again on the package being updated) asks to walk on.
func TestLockfileReloadKeepsTheCursorOnItsPackage(t *testing.T) {
	m, _, _ := newActionTestApp(t, followTestProject)
	m.HandleEvent(ui.ResizeEvent{Width: 180, Height: 40})
	m.selectPackageByName("A")
	m.updating = &updatingPackage{name: "A", ecosystem: m.packages.rows[m.packages.cursor].eco.project().project.Ecosystem}

	if s := m.asyncReloadSelection(); s.keepRow || s.name != "A" {
		t.Errorf("one press: selection %+v, want to follow A", s)
	}
	// A save is at once: pressed on the cursor's row it keeps the row; run
	// from the queue for another package it follows the cursor's.
	if s := m.changeReloadSelection("A"); !s.keepRow {
		t.Errorf("save of A on A's row: selection %+v, want the row kept", s)
	}
	if s := m.changeReloadSelection("C"); s.keepRow || s.name != "A" {
		t.Errorf("queued save of C with the cursor on A: selection %+v, want to follow A", s)
	}
	m.selectPackageByName("B")
	if s := m.asyncReloadSelection(); s.keepRow || s.name != "B" {
		t.Errorf("cursor moved to B: selection %+v, want to follow B", s)
	}

	// u again on A while it is being updated: a held key, in a terminal
	// that does not mark repeats.
	m.ctx.Saving = true
	m.selectPackageByName("A")
	if effect := afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"}))); effect != nil || len(m.actionQueue) != 0 {
		t.Fatalf("u on the package being updated was queued: %v", m.queuedNames())
	}
	if s := m.asyncReloadSelection(); !s.keepRow {
		t.Errorf("held u: selection %+v, want the row kept", s)
	}
	// Any other key ends the hold.
	m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyDown}))
	m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyUp}))
	if s := m.asyncReloadSelection(); s.keepRow {
		t.Errorf("after down and up: selection %+v, want to follow A", s)
	}
	// A marked repeat holds it too.
	afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u", IsRepeat: true})))
	if s := m.asyncReloadSelection(); !s.keepRow {
		t.Errorf("repeat: selection %+v, want the row kept", s)
	}
}
