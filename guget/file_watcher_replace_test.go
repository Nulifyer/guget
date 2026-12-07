package main

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/nulifyer/guget/internal/edit"
)

// The file watcher's scan and the end of a lockfile job read the manifests
// while a held u saves them one edit after another. On Windows the rename
// that replaces a manifest holds it open for deletion, and a read that does
// not share deletion failed with "The process cannot access the file
// because it is being used by another process": a scan failed and the
// revisions a lockfile job wrote were left unacknowledged. Neither the
// reads nor the saves may fail.
func TestWatchedFilesAreReadWhileASaveReplacesThem(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("LocalAppData", cache)
	dir := t.TempDir()
	manifest := filepath.Join(dir, "package.json")
	lockfile := filepath.Join(dir, "package-lock.json")
	mustWriteFile(t, manifest, `{"dependencies": {"alpha": "^1.0.0"}}`)
	mustWriteFile(t, lockfile, `{"lockfileVersion": 3}`)
	saved := make(chan error, 1)
	go func() {
		defer close(saved)
		for n := range 300 {
			change, err := edit.ReadChange(manifest, fmt.Appendf(nil, `{"dependencies": {"alpha": "^1.%d.0"}}`, n+1))
			if err == nil {
				var plan edit.Plan
				if plan, err = edit.NewPlan(change); err == nil {
					_, err = plan.ApplyContextBuffered(context.Background())
				}
			}
			if err != nil {
				saved <- fmt.Errorf("save %d: %w", n+1, err)
				return
			}
		}
	}()
	reads, failed := 0, 0
	var firstErr error
	for running := true; running; {
		select {
		case err, ok := <-saved:
			if ok {
				t.Error(err)
			}
			running = false
		default:
		}
		states, err := readWatchedFileStates(nil, []string{lockfile, manifest})
		reads++
		if err != nil {
			failed++
			firstErr = cmp.Or(firstErr, err)
			continue
		}
		if _, ok := states[manifest]; !ok {
			t.Fatalf("the scan lost %s", manifest)
		}
	}
	if failed > 0 {
		t.Errorf("%d of %d reads failed, the first: %v", failed, reads, firstErr)
	}
	if _, err := os.Stat(manifest); err != nil {
		t.Fatal(err)
	}
}
