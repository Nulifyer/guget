package main

import (
	"context"
	"crypto/sha256"
	"maps"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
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

// guardAdapter is catalogAdapter whose updates also read config.
type guardAdapter struct {
	catalogAdapter
	config string
	digest [sha256.Size]byte
}

func (a guardAdapter) UpdateVersion(ctx context.Context, pending []edit.Change, p ecosystem.Project, i int, version string) (ecosystem.Update, error) {
	update, err := a.catalogAdapter.UpdateVersion(ctx, pending, p, i, version)
	if p.Dependencies[i].VersionOwner != a.config {
		update.Changes = append(update.Changes, edit.Guard(a.config, a.digest))
	}
	return update, err
}

// A file two projects only read does not make them one transaction; one
// the batch writes does, or its reader would find it changed.
func TestBatchJoinsProjectsByWhatItWrites(t *testing.T) {
	const text = "\na: 1.0.0\n"
	for _, tc := range []struct {
		name         string
		writesConfig bool
		transactions int
	}{{"read only", false, 2}, {"written", true, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			one, two, config := filepath.Join(dir, "one"), filepath.Join(dir, "two"), filepath.Join(dir, "config")
			adapter := guardAdapter{config: config, digest: sha256.Sum256([]byte(text))}
			var projects []*ecoProject
			var ups []ecoUpdate
			files := []string{one, two}
			if tc.writesConfig {
				files = append([]string{config}, files...)
			}
			mustWriteFile(t, config, text)
			for _, file := range files {
				mustWriteFile(t, file, text)
				p := catalogProject(file, filepath.Base(file)+".gradle", adapter, "a")
				projects = append(projects, p)
				ups = append(ups, ecoUpdate{edited: []ecoRef{{p, 0}}, versions: []string{"2.0.0"}})
			}
			batch := writeUpdateBatch(t.Context(), ups, projects, flushedApply)
			if len(batch.transactions) != tc.transactions || len(batch.refused)+len(batch.failed) != 0 {
				t.Errorf("%d transactions, refused %v, failed %v", len(batch.transactions), batch.refused, batch.failed)
			}
			for _, file := range files {
				if got := readFile(t, file); got != "\na: 2.0.0\n" {
					t.Errorf("%s: %s", filepath.Base(file), got)
				}
			}
		})
	}
}
