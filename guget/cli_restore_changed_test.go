package main

import (
	"context"
	"io"
	"slices"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// changedRecorder is a restorer that records the files each restore
// request says guget wrote.
type changedRecorder struct {
	ecosystem.Adapter
	changed *[][]string
}

func (changedRecorder) ID() ecosystem.ID { return ecosystem.PyPI }

func (a changedRecorder) Restore(req ecosystem.RestoreRequest) []ecosystem.RestoreStep {
	*a.changed = append(*a.changed, slices.Clone(req.Changed))
	return ecosystem.RestoreLockfiles(req, func(ecosystem.Project, []int) ([]ecosystem.Command, bool) {
		return []ecosystem.Command{{Dir: "/w", Argv: []string{"tool", "lock"}}}, true
	})
}

// --restore after an add, remove or update made through the adapters plans
// the restore with the files the write changed, as the NuGet pipeline's
// does, so NuGet restores the projects reading a written file.
func TestEcoMutationRestoreIsToldTheWrittenFiles(t *testing.T) {
	var requests [][]string
	p := &ecoProject{adapter: changedRecorder{changed: &requests}, project: ecosystem.Project{Manifest: "/w/manifest", Lockfile: "/w/lockfile", Tool: "tool"}}
	projects := []*ecoProject{p}
	steps := planEcoRestore(projects, projects, nil)
	if len(steps) != 1 {
		t.Fatalf("steps = %+v", steps)
	}
	var commands []string
	r := &cliRuntime{stdout: io.Discard, stderr: io.Discard, refresh: func(_ context.Context, step lockfileRefresh, _ io.Writer) error {
		commands = append(commands, step.String())
		return nil
	}}
	plan := r.ecoMutationPlan(nil, nil, steps, projects, projects, false)
	if plan.restore == nil {
		t.Fatal("the plan has no restore")
	}
	written := []string{"/w/manifest", "/w/Directory.Packages.props"}
	if _, code := plan.restore(context.Background(), written); code != ExitSuccess {
		t.Fatalf("restore code = %d", code)
	}
	if len(requests) != 2 || !slices.Equal(requests[1], written) {
		t.Fatalf("restore requests = %q, want the written files last", requests)
	}
	if len(commands) != 1 {
		t.Fatalf("commands = %q", commands)
	}
}
