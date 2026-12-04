package ecosystem_test

import (
	"slices"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// PerProject plans only the requested projects, passes each its pending
// edits, drops projects with nothing to do, and merges projects whose
// commands are the same (workspace members sharing a lockfile).
func TestPerProjectMergesSharedLockfiles(t *testing.T) {
	projects := []ecosystem.Project{
		{Manifest: "/ws/Cargo.toml", Lockfile: "/ws/Cargo.lock", Tool: "cargo"},
		{Manifest: "/ws/a/Cargo.toml", Lockfile: "/ws/Cargo.lock", Tool: "cargo"},
		{Manifest: "/other/Cargo.toml", Tool: "cargo"},
		{Manifest: "/none/Cargo.toml", Tool: "cargo"},
		{Manifest: "/skipped/Cargo.toml", Lockfile: "/skipped/Cargo.lock", Tool: "cargo"},
	}
	var seen [][]int
	refresh := func(p ecosystem.Project, edited []int) ([]ecosystem.Command, bool) {
		seen = append(seen, edited)
		switch p.Manifest {
		case "/none/Cargo.toml":
			return nil, false
		case "/other/Cargo.toml":
			return []ecosystem.Command{{Dir: "/other", Argv: []string{"cargo", "generate-lockfile"}}}, true
		}
		return []ecosystem.Command{{Dir: "/ws", Argv: []string{"cargo", "update", "--workspace"}}}, true
	}
	steps := ecosystem.RestoreLockfiles(ecosystem.RestoreRequest{
		Projects:  projects,
		Requested: []int{0, 1, 2, 3, 9},
		Edited:    map[int][]int{1: {2}},
	}, refresh)
	if len(steps) != 2 {
		t.Fatalf("steps = %+v", steps)
	}
	if s := steps[0]; s.Label != "Cargo.lock" || !slices.Equal(s.Manifests, []string{"/ws/Cargo.toml", "/ws/a/Cargo.toml"}) || s.Files {
		t.Errorf("workspace step = %+v", s)
	}
	if s := steps[1]; s.Label != "cargo lockfile" || !slices.Equal(s.Manifests, []string{"/other/Cargo.toml"}) {
		t.Errorf("unlocked step = %+v", s)
	}
	if len(seen) != 4 || seen[0] != nil || !slices.Equal(seen[1], []int{2}) {
		t.Errorf("edited passed = %v", seen)
	}
}
