package main

import (
	"context"
	"maps"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/edit"
)

func flushedApply(ctx context.Context, plan edit.Plan) (edit.Result, error) {
	return plan.ApplyContext(ctx)
}

func bufferedApply(ctx context.Context, plan edit.Plan) (edit.Result, error) {
	return plan.ApplyContextBuffered(ctx)
}

// Ctrl+U's buffered writes and the CLI's flushed ones leave the same bytes,
// and a dry run plans those bytes and writes nothing.
func TestBatchWritesWhatItsDryRunPlans(t *testing.T) {
	root, lock, _ := stopWorkspace(t)
	files := []string{filepath.Join(root, "package.json"), filepath.Join(root, "packages", "cli", "package.json"), lock}
	projects := newGoldenApp(t, root, 140, 40).m.eco.projects
	var ups []ecoUpdate
	for _, name := range []string{"alpha", "beta", "gamma"} {
		refs := ecoDeclarations(projects, name)
		if len(refs) != 1 {
			t.Fatalf("%s is declared %d times", name, len(refs))
		}
		ups = append(ups, ecoUpdate{edited: refs, versions: []string{"2.0.0"}})
	}
	read := func() map[string]string {
		out := map[string]string{}
		for _, file := range files {
			out[file] = readFile(t, file)
		}
		return out
	}
	before := read()

	dry := writeUpdateBatch(t.Context(), ups, projects, nil)
	if len(dry.refused)+len(dry.failed)+len(dry.changed)+len(dry.paths) != 0 || len(dry.transactions) != 1 {
		t.Fatalf("dry run: %+v", dry)
	}
	if !maps.Equal(read(), before) {
		t.Fatal("the dry run wrote")
	}
	planned := map[string]string{}
	for _, change := range dry.transactions[0].changes {
		if !change.ReadOnly {
			planned[change.Path] = string(change.After)
		}
	}
	if len(planned) != len(files) || !strings.Contains(planned[lock], "gamma-2.0.0.tgz") {
		t.Fatalf("planned %v", planned)
	}

	for name, apply := range map[string]func(context.Context, edit.Plan) (edit.Result, error){"buffered": bufferedApply, "flushed": flushedApply} {
		for file, text := range before {
			mustWriteFile(t, file, text)
		}
		batch := writeUpdateBatch(t.Context(), ups, projects, apply)
		if len(batch.refused)+len(batch.failed) != 0 || len(batch.changed) != len(files) {
			t.Errorf("%s: refused %v, failed %v, changed %v", name, batch.refused, batch.failed, batch.changed)
		}
		if got := read(); !maps.Equal(got, planned) {
			t.Errorf("%s wrote %v, want %v", name, got, planned)
		}
	}
}
