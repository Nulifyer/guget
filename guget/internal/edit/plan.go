package edit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nulifyer/guget/internal/atomicfile"
)

var ErrStale = errors.New("file changed after edit was planned")

type Change struct {
	Path   string
	Before []byte
	After  []byte
	Mode   os.FileMode
	// Delete removes the file at Path instead of writing After. A rollback
	// writes Before back. NewDeletion plans one.
	Delete bool
	// PruneUnder, for a deletion, is a folder above Path: the folders the
	// deletion leaves empty are removed too, up to but not including
	// PruneUnder. Empty removes no folder.
	PruneUnder string
	hash       [sha256.Size]byte
}

func NewChange(path string, before, after []byte) (Change, error) {
	info, err := os.Stat(path)
	if err != nil {
		return Change{}, fmt.Errorf("stat %s: %w", path, err)
	}
	return Change{
		Path: path, Before: append([]byte(nil), before...), After: append([]byte(nil), after...),
		Mode: info.Mode().Perm(), hash: sha256.Sum256(before),
	}, nil
}

// NewDeletion plans deleting the regular file at path, and then the folders
// that leaves empty up to pruneUnder (see Change.PruneUnder). The file's
// contents are kept for a rollback.
func NewDeletion(path, pruneUnder string) (Change, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return Change{}, fmt.Errorf("stat %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return Change{}, fmt.Errorf("%s is not a regular file", path)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		return Change{}, fmt.Errorf("read %s: %w", path, err)
	}
	change, err := NewChange(path, before, nil)
	if err != nil {
		return Change{}, err
	}
	change.Delete, change.PruneUnder = true, pruneUnder
	return change, nil
}

func ReadChange(path string, after []byte) (Change, error) {
	before, err := os.ReadFile(path)
	if err != nil {
		return Change{}, fmt.Errorf("read %s: %w", path, err)
	}
	return NewChange(path, before, after)
}

type Plan struct {
	changes []Change
}

func NewPlan(changes ...Change) (Plan, error) {
	seen := make(map[string]struct{}, len(changes))
	var owners []os.FileInfo
	filtered := make([]Change, 0, len(changes))
	for _, change := range changes {
		path, err := canonicalPath(change.Path)
		if err != nil {
			return Plan{}, fmt.Errorf("resolve %s: %w", change.Path, err)
		}
		key := path
		if _, ok := seen[key]; ok {
			return Plan{}, fmt.Errorf("duplicate edit target %s", path)
		}
		seen[key] = struct{}{}
		info, err := os.Stat(path)
		if err != nil {
			return Plan{}, fmt.Errorf("stat edit target %s: %w", path, err)
		}
		for _, owner := range owners {
			if os.SameFile(info, owner) {
				return Plan{}, fmt.Errorf("duplicate edit target %s", path)
			}
		}
		owners = append(owners, info)
		change.Path = path
		if change.Delete && change.PruneUnder != "" {
			if change.PruneUnder, err = canonicalPath(change.PruneUnder); err != nil {
				return Plan{}, fmt.Errorf("resolve %s: %w", change.PruneUnder, err)
			}
			// A symlinked folder in the project could point a deletion
			// elsewhere; delete only what resolves inside the folder.
			if rel, err := filepath.Rel(change.PruneUnder, path); err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
				return Plan{}, fmt.Errorf("not deleting %s: it resolves to %s, outside %s", change.Path, path, change.PruneUnder)
			}
		}
		if !change.Delete && bytes.Equal(change.Before, change.After) {
			continue
		}
		change.Before = append([]byte(nil), change.Before...)
		change.After = append([]byte(nil), change.After...)
		filtered = append(filtered, change)
	}
	return Plan{changes: filtered}, nil
}

func (p Plan) Paths() []string {
	paths := make([]string, len(p.changes))
	for i, change := range p.changes {
		paths[i] = change.Path
	}
	return paths
}

func (p Plan) Len() int { return len(p.changes) }

// Changes are the plan's file changes in order, as copies: changing them
// does not change the plan.
func (p Plan) Changes() []Change {
	changes := make([]Change, len(p.changes))
	for i, change := range p.changes {
		change.Before = append([]byte(nil), change.Before...)
		change.After = append([]byte(nil), change.After...)
		changes[i] = change
	}
	return changes
}

type Result struct {
	// Changed includes every path replaced during apply, even if rolled back.
	Changed    []string
	RolledBack []string
	// Conflicting paths changed outside this transaction and were preserved.
	Conflicting []string
	// Unrecovered paths were replaced but could not be rolled back. Their
	// contents must be inspected before retrying a failed transaction.
	Unrecovered []string
}

type writeFunc func(string, []byte, os.FileMode) error
type checkedWriteFunc func(string, []byte, os.FileMode, func() error) error

func (p Plan) Apply() (Result, error) {
	return p.ApplyContext(context.Background())
}

// ApplyContext serializes overlapping Guget transactions, then checks the
// planned revisions before each replacement and every rollback attempt.
// Cancellation stops waiting for owner locks or beginning another write;
// recovery of writes already committed is still attempted after cancellation.
func (p Plan) ApplyContext(ctx context.Context) (Result, error) {
	return p.applyChecked(ctx, atomicfile.WriteFileChecked)
}

// ApplyContextBuffered is ApplyContext without waiting for the new contents
// to reach the disk; see atomicfile.Buffered. A rollback is buffered too. It
// suits interactive saves, where a flush per file makes every change wait for
// the disk.
func (p Plan) ApplyContextBuffered(ctx context.Context) (Result, error) {
	return p.applyChecked(ctx, func(path string, data []byte, mode os.FileMode, check func() error) error {
		return atomicfile.WriteFileCheckedWith(path, data, mode, check, atomicfile.Buffered)
	})
}

func (p Plan) apply(write writeFunc) (Result, error) {
	return p.applyChecked(context.Background(), func(path string, data []byte, mode os.FileMode, check func() error) error {
		if err := check(); err != nil {
			return err
		}
		return write(path, data, mode)
	})
}

func (p Plan) applyChecked(ctx context.Context, write checkedWriteFunc) (Result, error) {
	var result Result
	unlock, err := lockOwners(ctx, p.Paths())
	if err != nil {
		return result, err
	}
	defer unlock()
	for _, change := range p.changes {
		if err := checkRevision(change.Path, change.hash); err != nil {
			if errors.Is(err, ErrStale) {
				result.Conflicting = append(result.Conflicting, change.Path)
			}
			return result, fmt.Errorf("preflight %s: %w", change.Path, err)
		}
	}

	for _, change := range p.changes {
		check := func() error {
			if err := ctx.Err(); err != nil {
				return err
			}
			return checkRevision(change.Path, change.hash)
		}
		var err error
		if change.Delete {
			err = removeChecked(change, check)
		} else {
			err = write(change.Path, change.After, change.Mode, check)
		}
		if err != nil {
			if errors.Is(err, ErrStale) {
				result.Conflicting = append(result.Conflicting, change.Path)
			}
			if errors.Is(err, atomicfile.ErrAfterReplace) {
				result.Changed = append(result.Changed, change.Path)
			}
			rollbackErr := p.rollback(write, result.Changed, &result)
			return result, errors.Join(fmt.Errorf("apply %s: %w", change.Path, err), rollbackErr)
		}
		result.Changed = append(result.Changed, change.Path)
	}
	return result, nil
}

func (p Plan) rollback(write checkedWriteFunc, changed []string, result *Result) error {
	byPath := make(map[string]Change, len(p.changes))
	for _, change := range p.changes {
		byPath[change.Path] = change
	}
	var errs []error
	for i := len(changed) - 1; i >= 0; i-- {
		path := changed[i]
		change := byPath[path]
		check := func() error { return checkRevision(path, sha256.Sum256(change.After)) }
		if change.Delete {
			check = func() error { return checkAbsent(path) }
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				result.Unrecovered = append(result.Unrecovered, path)
				errs = append(errs, fmt.Errorf("rollback %s: %w", path, err))
				continue
			}
		}
		if err := write(path, change.Before, change.Mode, check); err != nil {
			if errors.Is(err, atomicfile.ErrAfterReplace) {
				result.RolledBack = append(result.RolledBack, path)
			} else {
				result.Unrecovered = append(result.Unrecovered, path)
			}
			if errors.Is(err, ErrStale) {
				result.Conflicting = append(result.Conflicting, path)
			}
			errs = append(errs, fmt.Errorf("rollback %s: %w", path, err))
			continue
		}
		result.RolledBack = append(result.RolledBack, path)
	}
	return errors.Join(errs...)
}

// removeChecked deletes change.Path once check passes, then the folders that
// leaves empty up to change.PruneUnder.
func removeChecked(change Change, check func() error) error {
	if err := check(); err != nil {
		return err
	}
	if err := os.Remove(change.Path); err != nil {
		return err
	}
	if change.PruneUnder == "" {
		return nil
	}
	for dir := filepath.Dir(change.Path); ; dir = filepath.Dir(dir) {
		rel, err := filepath.Rel(change.PruneUnder, dir)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil
		}
		// Remove fails on a folder that still holds anything.
		if os.Remove(dir) != nil {
			return nil
		}
	}
}

// checkAbsent is a deleted file's revision check before a rollback writes it
// back: nothing may have taken its place.
func checkAbsent(path string) error {
	_, err := os.Lstat(path)
	switch {
	case err == nil:
		return fmt.Errorf("%w: %s was created again", ErrStale, path)
	case errors.Is(err, os.ErrNotExist):
		return nil
	}
	return fmt.Errorf("inspect %s: %w", path, err)
}

func checkRevision(path string, expected [sha256.Size]byte) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: %s was removed", ErrStale, path)
	}
	if err != nil {
		return fmt.Errorf("inspect %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %s is no longer a regular file", ErrStale, path)
	}
	resolved, err := canonicalPath(path)
	if err != nil || ownerKey(resolved) != ownerKey(path) {
		return fmt.Errorf("%w: owner path changed for %s", ErrStale, path)
	}
	current, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: %s was removed", ErrStale, path)
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	if sha256.Sum256(current) != expected {
		return fmt.Errorf("%w: %s", ErrStale, path)
	}
	return nil
}
