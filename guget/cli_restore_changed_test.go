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

// Wants and Load find nothing again, so the project stays as it was.
func (changedRecorder) Wants(string) bool { return false }

func (changedRecorder) Load(string, []string) ([]ecosystem.Project, []string) { return nil, nil }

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
	p := &ecoProject{adapter: changedRecorder{changed: &requests}, project: ecosystem.Project{Ecosystem: ecosystem.PyPI, Manifest: "/w/manifest", Lockfile: "/w/lockfile", Tool: "tool"}}
	projects := []*ecoProject{p}
	var commands []string
	r := &cliRuntime{stdout: io.Discard, stderr: io.Discard, refresh: func(_ context.Context, step lockfileRefresh, _ io.Writer) error {
		commands = append(commands, step.String())
		return nil
	}}
	doc := &planDocument{Workspace: "/w"}
	args := cliArgs{bools: map[string]bool{"restore": true}}
	plan, notes := r.ecoMutationPlan(doc, args, nil, nil, projects, projects, nil, nil, false)
	if plan.restore == nil || len(notes) > 0 {
		t.Fatalf("restore %v, notes %q", plan.restore != nil, notes)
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
