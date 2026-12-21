package main

import (
	"path/filepath"
	"testing"
)

// A CLI note names the lockfile it is about by its path from the
// workspace, so fuzz/Cargo.lock reads apart from Cargo.lock.
func TestLockNotesAtNameTheLockfileByItsPath(t *testing.T) {
	root := t.TempDir()
	got := lockNotesAt(root,
		[]string{"Cargo.lock is left to restore: the workspace has a [patch] table", "Cargo.lock is left to restore", "something else"},
		[]string{filepath.Join(root, "fuzz", "Cargo.lock"), filepath.Join(root, "Cargo.lock"), filepath.Join(root, "x", "Cargo.lock")})
	want := []string{"fuzz/Cargo.lock is left to restore: the workspace has a [patch] table", "Cargo.lock is left to restore", "something else"}
	for i := range want {
		if got[i] != filepath.FromSlash(want[i]) && got[i] != want[i] {
			t.Errorf("note %d = %q, want %q", i, got[i], want[i])
		}
	}
}
