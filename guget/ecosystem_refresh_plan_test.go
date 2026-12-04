package main

import (
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// countingRefresher counts RefreshCommands calls, which can read the
// lockfile.
type countingRefresher struct {
	ecosystem.Adapter
	calls *int
}

func (a countingRefresher) RefreshCommands(p ecosystem.Project, _ []int) ([]ecosystem.Command, bool) {
	*a.calls++
	return []ecosystem.Command{{Dir: "/w", Argv: []string{"poetry", "lock"}}}, true
}

// The lockfile command is planned once when the project loads; the hints
// the detail panel and footer draw every frame reuse it, and only a pending
// change asks the adapter again.
func TestLockfileCommandIsPlannedOnceAtLoad(t *testing.T) {
	calls := 0
	p := &ecoProject{adapter: countingRefresher{calls: &calls}, project: ecosystem.Project{Manifest: "/w/pyproject.toml", Lockfile: "/w/poetry.lock", Tool: "poetry"}}
	p.planRefresh()
	for range 3 {
		if steps := lockfileRefreshes([]*ecoProject{p}, nil); len(steps) != 1 || steps[0].String() != "poetry lock" {
			t.Fatalf("steps = %v", steps)
		}
		refreshHint(p)
		ecoRefreshRefusal(p)
	}
	if calls != 1 {
		t.Fatalf("RefreshCommands ran %d times, want 1", calls)
	}
	p.project.Dependencies = []ecosystem.Dependency{{Name: "requests"}}
	pending := pendingChanges{}
	pending.add(p, 0)
	lockfileRefreshes([]*ecoProject{p}, pending)
	if calls != 2 {
		t.Fatalf("a pending change did not ask the adapter: %d calls", calls)
	}
}
