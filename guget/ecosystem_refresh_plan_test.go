package main

import (
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// countingRefresher counts Restore calls, which can read the lockfile.
type countingRefresher struct {
	ecosystem.Adapter
	calls *int
}

func (a countingRefresher) Restore(req ecosystem.RestoreRequest) []ecosystem.RestoreStep {
	*a.calls++
	return ecosystem.RestoreLockfiles(req, func(ecosystem.Project, []int) ([]ecosystem.Command, bool) {
		return []ecosystem.Command{{Dir: "/w", Argv: []string{"poetry", "lock"}}}, true
	})
}

// The lockfile command and the restore are planned once when the project
// loads; the hints the detail panel and footer draw every frame reuse them,
// and only a pending change asks the adapter again.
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
	if calls != 2 {
		t.Fatalf("Restore ran %d times, want 2 (the lockfile step and the restore)", calls)
	}
	p.project.Dependencies = []ecosystem.Dependency{{Name: "requests"}}
	pending := pendingChanges{}
	pending.add(p, 0)
	lockfileRefreshes([]*ecoProject{p}, pending)
	if calls != 3 {
		t.Fatalf("a pending change did not ask the adapter: %d calls", calls)
	}
}
