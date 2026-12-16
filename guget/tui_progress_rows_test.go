package main

import (
	"testing"
	"time"
)

// While a load's answers arrive, the list is rebuilt at once when that is
// quick, and otherwise only after a multiple of the last rebuild's own
// length, so keys always get their turn.
func TestProgressRebuildsLeaveTimeForKeys(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name string
		rows progressRows
		want time.Duration
	}{
		{"first", progressRows{}, 0},
		{"slow, just done", progressRows{cost: 100 * time.Millisecond, done: now}, 400 * time.Millisecond},
		{"slow, done a while ago", progressRows{cost: 100 * time.Millisecond, done: now.Add(-time.Second)}, 0},
	} {
		if got := tc.rows.wait(now); got != tc.want {
			t.Errorf("%s: wait %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Answers that arrive too soon after a slow rebuild wait for one message,
// and the end of the load shows them all without it.
func TestProgressWaitsForOneRebuild(t *testing.T) {
	m := &App{}
	m.eco.progress = progressRows{cost: time.Minute, done: time.Now()}
	if m.handleEcosystemProgress(ecosystemProgressMsg{}) == nil || !m.eco.progress.waiting {
		t.Fatal("no rebuild was scheduled")
	}
	if m.handleEcosystemProgress(ecosystemProgressMsg{}) != nil {
		t.Fatal("a second rebuild was scheduled while one waits")
	}
	m.eco.progress.waiting = false // as handleEcosystemAssessed leaves it
	done := m.eco.progress.done
	m.showProgress()
	if m.eco.progress.done != done {
		t.Fatal("the late message rebuilt rows the end of the load had shown")
	}
}
