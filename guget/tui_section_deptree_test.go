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

// T reads the restore's project.assets.json and runs no dotnet, so a
// dotnet that never answers cannot hold it up: on a project that was never
// restored it says so at once, naming no command.
func TestTransitiveTreeDoesNotWaitForDotnet(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the hanging dotnet is a shell script")
	}
	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, "dotnet"), "#!/bin/sh\nexec sleep 30\n")
	if err := os.Chmod(filepath.Join(dir, "dotnet"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	m, _, _ := newActionTestApp(t, "")
	m.selectProjectIndex(1)
	effect := m.openEcoGraph(m.selectedEco())
	if effect == nil || !m.depTree.loading {
		t.Fatalf("T: effect %v loading %v status %q", effect != nil, m.depTree.loading, m.ctx.StatusLine)
	}
	start := time.Now()
	m.HandleEvent(effect())
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("T waited %v", elapsed)
	}
	if m.depTree.command != "" {
		t.Fatalf("T ran %q", m.depTree.command)
	}
	if m.depTree.err == nil || !m.depTree.notice || !strings.Contains(m.depTree.err.Error(), "Press r to restore it, then T again.") {
		t.Fatalf("err = %v notice %v", m.depTree.err, m.depTree.notice)
	}
}
