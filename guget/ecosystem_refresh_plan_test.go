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

// The restore is planned once when the project loads; the hints the
// detail panel and footer draw every frame reuse it, and only a pending
// change asks the adapter again.
func TestLockfileCommandIsPlannedOnceAtLoad(t *testing.T) {
	calls := 0
	p := &ecoProject{adapter: countingRefresher{calls: &calls}, project: ecosystem.Project{Manifest: "/w/pyproject.toml", Lockfile: "/w/poetry.lock", Tool: "poetry"}}
	p.planRefresh()
	for range 3 {
		if steps := restoreRefreshes([]*ecoProject{p}, nil, nil); len(steps) != 1 || steps[0].String() != "poetry lock" {
			t.Fatalf("steps = %v", steps)
		}
		refreshHint(p)
		ecoRefreshRefusal(p)
	}
	if calls != 1 {
		t.Fatalf("Restore ran %d times, want 1", calls)
	}
	p.project.Dependencies = []ecosystem.Dependency{{Name: "requests"}}
	pending := pendingChanges{}
	pending.add(p, 0)
	restoreRefreshes([]*ecoProject{p}, pending, nil)
	if calls != 2 {
		t.Fatalf("a pending change did not ask the adapter: %d calls", calls)
	}
}

// The command the CLI reports for a restore has the variables that change
// its result before it, so that it can be run as reported: Cargo's
// rust-version fallback.
func TestRefreshCommandShowsItsEnvironment(t *testing.T) {
	step := lockfileRefresh{commands: []ecosystem.Command{
		{Argv: []string{"cargo", "update", "--workspace"}, ShownEnv: []string{"CARGO_RESOLVER_INCOMPATIBLE_RUST_VERSIONS=fallback"}, Env: []string{"SECRET=1"}},
		{Argv: []string{"cargo", "fetch"}},
	}}
	want := "CARGO_RESOLVER_INCOMPATIBLE_RUST_VERSIONS=fallback cargo update --workspace && cargo fetch"
	if got := step.String(); got != want {
		t.Errorf("String() = %q, want %q", got, want)
	}
}
