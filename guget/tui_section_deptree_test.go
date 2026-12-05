package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"
)

func TestDependencyViewCancelsOnlyItsOwnWork(t *testing.T) {
	for _, action := range []string{"escape", "replace", "disconnect"} {
		t.Run(action, func(t *testing.T) {
			m, _, _ := newActionTestApp(t, "")
			m.openEcoGraph(m.selectedEco())
			prior := m.depTree.ctx
			if prior == nil || prior.Err() != nil {
				t.Fatal("dependency request has no live context")
			}
			switch action {
			case "escape":
				m.depTree.HandleKey(ui.KeyPress(ui.Key{Code: ui.KeyEscape}))
			case "replace":
				m.openEcoGraph(m.selectedEco())
			case "disconnect":
				m.Disconnect()
			}
			if prior.Err() != context.Canceled {
				t.Fatal("abandoned dependency request remains active")
			}
			if m.lifecycle.Err() != nil {
				t.Fatal("dependency cancellation canceled the application")
			}
			if action != "replace" {
				m.openEcoGraph(m.selectedEco())
			}
			if m.depTree.ctx.Err() != nil || !m.depTree.active {
				t.Fatal("a new dependency request cannot start after cancellation")
			}
			m.depTree.closeOverlay()
		})
	}
}

// T's dotnet commands (the SDK check, then dotnet list) end at the
// tool-timeout setting, which reaches them through the overlay's context,
// and the tree says it timed out.
func TestTransitiveTreeStopsAtTheToolTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the hanging dotnet is a shell script")
	}
	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, "dotnet"), "#!/bin/sh\nexec sleep 30\n")
	if err := os.Chmod(filepath.Join(dir, "dotnet"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	m, messages, _ := newActionTestApp(t, "")
	m.toolTimeout = 200 * time.Millisecond
	clock := &fakeClock{}
	m.clock = clock.now
	m.selectProjectIndex(1)
	effect := m.openEcoGraph(m.selectedEco())
	if effect == nil || !m.depTree.loading {
		t.Fatalf("T: effect %v loading %v status %q", effect != nil, m.depTree.loading, m.ctx.StatusLine)
	}
	if frame := text.Strip(m.Render().Content); !strings.Contains(frame, "Loading dependency tree · App.csproj · esc to stop") {
		t.Errorf("no loading state:\n%s", frame)
	}
	start := time.Now()
	done := make(chan ui.Event, 1)
	go func() { done <- effect() }()
	// The loading line names the command once it starts, as a restore's
	// running line does, with the elapsed time.
	deadline := time.After(10 * time.Second)
	for m.depTree.command == "" {
		select {
		case e := <-messages:
			m.HandleEvent(e)
		case <-deadline:
			t.Fatal("the tree did not say which command runs")
		}
	}
	clock.advance(3 * time.Second)
	if frame := text.Strip(m.Render().Content); !strings.Contains(frame, "dotnet ") || !strings.Contains(frame, "· App.csproj · 3s · esc to stop") {
		t.Errorf("the loading line lacks the command or the time:\n%s", frame)
	}
	m.HandleEvent(<-done)
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("dotnet ran %v past a 200ms limit", elapsed)
	}
	if m.depTree.err == nil || !strings.Contains(m.depTree.err.Error(), "did not finish within 200ms") {
		t.Fatalf("err = %v", m.depTree.err)
	}
	// The message wraps; its end, the limit, must still show.
	if frame := text.Strip(m.Render().Content); !strings.Contains(frame, "Error: ") || !strings.Contains(frame, "200ms") {
		t.Errorf("the tree does not say it timed out:\n%s", frame)
	}
}
