//go:build shot

package main

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ui"
)

// TestShot drives the real app headlessly over SHOT_DIR, waits for every
// load to settle, presses SHOT_KEYS, and writes the ANSI frame to SHOT_OUT.
//
//	SHOT_DIR=... SHOT_OUT=... SHOT_SIZE=140x40 SHOT_KEYS=tab,down go test -tags shot -run TestShot .
func TestShot(t *testing.T) {
	dir, out := os.Getenv("SHOT_DIR"), os.Getenv("SHOT_OUT")
	if dir == "" || out == "" {
		t.Skip("SHOT_DIR and SHOT_OUT are required")
	}
	width, height := 140, 40
	if size := os.Getenv("SHOT_SIZE"); size != "" {
		w, h, _ := strings.Cut(size, "x")
		width, _ = strconv.Atoi(w)
		height, _ = strconv.Atoi(h)
	}
	initTheme(os.Getenv("SHOT_THEME"), false)
	rebuildStyles()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan ui.Event, 1024)
	send := func(e ui.Event) {
		select {
		case events <- e:
		case <-ctx.Done():
		}
	}
	m := NewApp(dir, &workspaceSnapshot{}, nil, BuiltFlags{NoUpdateCheck: true, NoMouse: true})
	m.lifecycle = ctx
	m.SetSender(send)
	m.watchInputs = &workspaceWatchInputs{}

	var run func(effect ui.Effect)
	run = func(effect ui.Effect) {
		if effect == nil {
			return
		}
		go func() {
			result := effect()
			switch r := result.(type) {
			case nil:
			case ui.Effects:
				for _, e := range r {
					run(e)
				}
			default:
				send(r)
			}
		}()
	}
	handle := func(e ui.Event) { run(m.HandleEvent(e)) }

	handle(ui.ResizeEvent{Width: width, Height: height})
	m.requestReload(reloadRequestedMsg{reason: "initial load"})

	settled := func() bool {
		if m.ctx.Reloading || m.ctx.Loading || m.ctx.Saving || m.ctx.PendingPackages.Len() > 0 || len(m.projects.items) == 0 {
			return false
		}
		for _, p := range m.eco.projects {
			if p.assessments == nil {
				return false
			}
		}
		return true
	}
	pump := func(limit time.Duration, idle time.Duration) {
		deadline := time.After(limit)
		quiet := time.NewTimer(idle)
		for {
			select {
			case e := <-events:
				if _, tick := e.(interface{ isSpinnerTick() }); tick {
					continue
				}
				handle(e)
				if settled() {
					quiet.Reset(min(idle, 400*time.Millisecond))
				}
			case <-quiet.C:
				if settled() {
					return
				}
			case <-deadline:
				unassessed := 0
				for _, p := range m.eco.projects {
					if p.assessments == nil {
						unassessed++
					}
				}
				t.Logf("timed out waiting for loads to settle: reloading %v loading %v saving %v pending %v items %d unassessed %d",
					m.ctx.Reloading, m.ctx.Loading, m.ctx.Saving, m.ctx.PendingPackages.ToSlice(), len(m.projects.items), unassessed)
				return
			}
		}
	}
	pump(60*time.Second, time.Hour)

	for _, key := range strings.Split(os.Getenv("SHOT_KEYS"), ",") {
		if key == "" {
			continue
		}
		handle(ui.KeyPress(shotKey(key)))
		pump(2*time.Second, 20*time.Millisecond)
	}
	frame := m.Render()
	if err := os.WriteFile(out, []byte(frame.Content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func shotKey(name string) ui.Key {
	switch name {
	case "tab":
		return ui.Key{Code: ui.KeyTab}
	case "down":
		return ui.Key{Code: ui.KeyDown}
	case "up":
		return ui.Key{Code: ui.KeyUp}
	case "enter":
		return ui.Key{Code: ui.KeyEnter}
	}
	return ui.Key{Code: []rune(name)[0]} // any other key is one rune
}
