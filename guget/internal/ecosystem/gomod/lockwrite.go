package gomod

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"

	"golang.org/x/mod/modfile"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

var _ ecosystem.LockWriter = (*Adapter)(nil)

// WritesLock reports whether guget writes lockfile itself: a module's
// go.sum. go.work.sum is left to the builds that add to it.
func (a *Adapter) WritesLock(lockfile string) bool { return filepath.Base(lockfile) == "go.sum" }

// WriteLock writes an existing go.sum as go mod tidy would after changes
// (tidysum.go), when tidy would leave the go.mod as changes write it. It
// never creates one. moves need nothing more: go.mod's requirements choose
// the versions, and go.sum only checks them.
func (a *Adapter) WriteLock(ctx context.Context, lockfile string, changes []edit.Change, moves []ecosystem.LockMove) (edit.Change, []string, bool, string, error) {
	if !a.WritesLock(lockfile) {
		return edit.Change{}, nil, false, filepath.Base(lockfile) + " is written by the go command", nil
	}
	for _, m := range moves {
		if m.Refresh {
			return edit.Change{}, nil, false, "go.sum chooses no versions", nil
		}
	}
	before, err := os.ReadFile(lockfile)
	if errors.Is(err, os.ErrNotExist) {
		return edit.Change{}, nil, false, "", nil
	}
	if err != nil {
		return edit.Change{}, nil, false, "", err
	}
	dir := filepath.Dir(lockfile)
	gomod := filepath.Join(dir, "go.mod")
	data, err := readThrough(changes, gomod)
	if err != nil {
		return edit.Change{}, nil, false, "", err
	}
	after, err := a.tidySum(ctx, dir, data, before, droppedRequires(changes, gomod, data))
	var refusal *tidyRefusal
	if errors.As(err, &refusal) {
		return edit.Change{}, nil, false, refusal.why, nil
	}
	if err != nil {
		return edit.Change{}, nil, false, "", err
	}
	if string(after) == string(before) {
		return edit.Change{}, nil, true, "", nil
	}
	change, err := edit.NewChange(lockfile, before, after)
	if err != nil {
		return edit.Change{}, nil, false, "", err
	}
	return change, nil, true, "", nil
}

// readThrough reads path as changes leave it, else from disk.
func readThrough(changes []edit.Change, path string) ([]byte, error) {
	for i := len(changes) - 1; i >= 0; i-- {
		if filepath.Clean(changes[i].Path) == filepath.Clean(path) && !changes[i].Delete {
			return changes[i].After, nil
		}
	}
	return os.ReadFile(path)
}

// droppedRequires are the module paths the go.mod at path required before
// changes and data no longer does.
func droppedRequires(changes []edit.Change, path string, data []byte) []string {
	old, err := edit.ReadBefore(changes, path)
	if err != nil {
		return nil
	}
	was, err1 := modfile.Parse(path, old, keepVersion)
	now, err2 := modfile.Parse(path, data, keepVersion)
	if err1 != nil || err2 != nil {
		return nil
	}
	kept := map[string]bool{}
	for _, r := range now.Require {
		kept[r.Mod.Path] = true
	}
	var out []string
	for _, r := range was.Require {
		if !kept[r.Mod.Path] && !slices.Contains(out, r.Mod.Path) {
			out = append(out, r.Mod.Path)
		}
	}
	return out
}
