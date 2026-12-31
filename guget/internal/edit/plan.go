package edit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/atomicfile"
	"github.com/nulifyer/guget/internal/timing"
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
	// Create writes After to a file that does not exist yet, in a folder
	// that does: applying refuses with ErrStale when something has taken
	// its place, and a rollback deletes it again. NewCreation plans one.
	Create bool
	// MakeFolders, for a creation, makes the folders of Path that are
	// missing, and a rollback removes them. NewCreationWithFolders plans one.
	MakeFolders bool
	// PruneUnder, for a deletion, is a folder above Path: the folders the
	// deletion leaves empty are removed too, up to but not including
	// PruneUnder. Empty removes no folder.
	PruneUnder string
	// ReadOnly marks a guard: a file the plan was made from but does not
	// write. Applying the plan checks, under the owner locks, that the
	// file still has the contents the plan read, and refuses with ErrStale
	// otherwise; it is never written. Guard makes one.
	ReadOnly bool
	// Of is set for a file a package puts in a project, such as a script or a
	// style sheet, and not for one the project declares its packages in. It
	// is for what is said of the change.
	Of   PackageFile
	hash [sha256.Size]byte
	// resolved is Path with symbolic links resolved, set by NewPlan or
	// Resolve: the file the plan locks, checks and writes. Path stays as
	// the caller named it, and every path a plan reports is that one, so a
	// project opened through a link (macOS /var, a Windows 8.3 short name) is
	// reported as it was opened.
	resolved string
}

// PackageFile says whose file a change is: a package with its version, in the
// project whose folder is Project.
type PackageFile struct{ Name, Version, Project string }

// target is the file the change reads and writes: resolved when NewPlan
// set it, otherwise Path.
func (c Change) target() string {
	if c.resolved != "" {
		return c.resolved
	}
	return c.Path
}

// identity is the resolved file, for comparing changes whether or not a
// plan resolved them: a change read through a link and one from a plan
// name the same file.
func (c Change) identity() string {
	if c.resolved != "" {
		return c.resolved
	}
	if path, err := canonicalPath(c.Path); err == nil {
		return path
	}
	return filepath.Clean(c.Path)
}

// Resolve is c with its file's identity worked out once: symbolic links are
// followed each time it is compared with another path otherwise. For edits
// that many plans read through (ReadAfter).
func (c Change) Resolve() Change {
	if path, err := canonicalPath(c.Path); err == nil {
		c.resolved = path
	}
	return c
}

// Guard is a read-only change: the plan applies only while the file at
// path still has the contents whose SHA-256 is digest. An edit planned from
// files it does not write (a project that imports the written file, a
// NuGet.Config) returns guards for them, so a change to one of them after
// the plan was made refuses the write instead of applying a stale plan.
func Guard(path string, digest [sha256.Size]byte) Change {
	return Change{Path: path, ReadOnly: true, hash: digest}
}

// Same reports whether c and o are one edit: the same file, read from the
// same contents and left with the same contents. Two targets that plan the
// same edit of a shared file, such as one central version, need it once.
func (c Change) Same(o Change) bool {
	return c.identity() == o.identity() && c.ReadOnly == o.ReadOnly && c.Delete == o.Delete && c.Create == o.Create &&
		c.Mode == o.Mode && c.PruneUnder == o.PruneUnder && c.MakeFolders == o.MakeFolders && c.hash == o.hash &&
		bytes.Equal(c.Before, o.Before) && bytes.Equal(c.After, o.After)
}

// SameBefore reports whether c and o were planned from the same contents
// of the same file, so a guard on it holds while either is written.
func (c Change) SameBefore(o Change) bool {
	return c.identity() == o.identity() && c.hash == o.hash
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
	before, err := atomicfile.ReadFile(path)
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

// NewCreation plans writing a new file at path holding after. Its folder
// must exist and the file must not; the file gets mode 0644, as an editor
// would make it.
func NewCreation(path string, after []byte) (Change, error) {
	info, err := os.Stat(filepath.Dir(path))
	if err != nil {
		return Change{}, fmt.Errorf("stat %s: %w", filepath.Dir(path), err)
	}
	if !info.IsDir() {
		return Change{}, fmt.Errorf("%s is not a folder", filepath.Dir(path))
	}
	if _, err := os.Lstat(path); err == nil {
		return Change{}, fmt.Errorf("%w: %s already exists", ErrStale, path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return Change{}, fmt.Errorf("inspect %s: %w", path, err)
	}
	return Change{Path: path, After: append([]byte(nil), after...), Mode: 0o644, Create: true}, nil
}

// NewCreationWithFolders is NewCreation in a folder that may be missing, with
// folders above it too: applying makes them.
func NewCreationWithFolders(path string, after []byte) (Change, error) {
	if _, err := os.Lstat(path); err == nil {
		return Change{}, fmt.Errorf("%w: %s already exists", ErrStale, path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return Change{}, fmt.Errorf("inspect %s: %w", path, err)
	}
	if _, err := newFilePath(path); err != nil {
		return Change{}, err
	}
	return Change{Path: path, After: append([]byte(nil), after...), Mode: 0o644, Create: true, MakeFolders: true}, nil
}

// newFilePath is path, which does not exist, with the symbolic links of the
// folders that do resolved.
func newFilePath(path string) (string, error) {
	rest := filepath.Base(path)
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		info, err := os.Stat(dir)
		switch {
		case err == nil && !info.IsDir():
			return "", fmt.Errorf("%s is not a folder", dir)
		case err == nil:
			resolved, err := canonicalPath(dir)
			if err != nil {
				return "", fmt.Errorf("resolve %s: %w", dir, err)
			}
			return filepath.Join(resolved, rest), nil
		case !errors.Is(err, os.ErrNotExist) || filepath.Dir(dir) == dir:
			return "", fmt.Errorf("stat %s: %w", dir, err)
		}
		rest = filepath.Join(filepath.Base(dir), rest)
	}
}

// ReadChange plans replacing the file at path with after. It reads the file
// as atomicfile.ReadFile does, so another save replacing it at that moment
// does not fail the read.
func ReadChange(path string, after []byte) (Change, error) {
	before, err := atomicfile.ReadFile(path)
	if err != nil {
		return Change{}, fmt.Errorf("read %s: %w", path, err)
	}
	return NewChange(path, before, after)
}

type Plan struct {
	changes []Change
	// guards are the read-only changes, by canonical path, none of them a
	// path the plan writes.
	guards []Change
}

func NewPlan(changes ...Change) (Plan, error) {
	seen := make(map[string]struct{}, len(changes))
	var owners []os.FileInfo
	filtered := make([]Change, 0, len(changes))
	var guards []Change
	for _, change := range changes {
		if change.ReadOnly {
			path, err := canonicalPath(change.Path)
			if err != nil {
				return Plan{}, fmt.Errorf("%w: %s: %v", ErrStale, change.Path, err)
			}
			change.resolved = path
			guards = append(guards, change)
			continue
		}
		if change.Create {
			// The file does not exist yet: its folder is resolved.
			if _, err := os.Stat(filepath.Dir(change.Path)); err != nil && !change.MakeFolders {
				return Plan{}, fmt.Errorf("resolve %s: %w", filepath.Dir(change.Path), err)
			}
			path, err := newFilePath(change.Path)
			if err != nil {
				return Plan{}, err
			}
			if _, ok := seen[path]; ok {
				return Plan{}, fmt.Errorf("duplicate edit target %s", path)
			}
			seen[path] = struct{}{}
			change.resolved = path
			change.After = append([]byte(nil), change.After...)
			filtered = append(filtered, change)
			continue
		}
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
		change.resolved = path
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
	plan := Plan{changes: filtered}
	written := make(map[string][sha256.Size]byte, len(filtered))
	for _, change := range changes {
		if !change.ReadOnly {
			if path, err := canonicalPath(change.target()); err == nil {
				written[ownerKey(path)] = change.hash
			}
		}
	}
	guarded := make(map[string][sha256.Size]byte, len(guards))
	for _, guard := range guards {
		key := ownerKey(guard.resolved)
		if digest, ok := written[key]; ok {
			// The change checks the file itself; it must have been
			// planned from the same contents.
			if digest != guard.hash {
				return Plan{}, fmt.Errorf("%w: %s", ErrStale, guard.Path)
			}
			continue
		}
		if digest, ok := guarded[key]; ok {
			if digest != guard.hash {
				return Plan{}, fmt.Errorf("%w: %s was read with different contents", ErrStale, guard.Path)
			}
			continue
		}
		guarded[key] = guard.hash
		plan.guards = append(plan.guards, guard)
	}
	return plan, nil
}

// Guarded are the paths the plan checks but does not write.
func (p Plan) Guarded() []string {
	paths := make([]string, len(p.guards))
	for i, guard := range p.guards {
		paths[i] = guard.Path
	}
	return paths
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

// applyChecked applies the plan to the resolved files and reports each
// path as the caller named it.
func (p Plan) applyChecked(ctx context.Context, write checkedWriteFunc) (Result, error) {
	ctx, sp := timing.Start(ctx, timing.Phase, "edit.apply", "")
	defer sp.End()
	result, err := p.resolvedPlan().applyResolved(ctx, write)
	named := make(map[string]string, len(p.changes)+len(p.guards))
	for _, change := range append(slices.Clone(p.guards), p.changes...) {
		named[change.target()] = change.Path
	}
	for _, paths := range []*[]string{&result.Changed, &result.RolledBack, &result.Conflicting, &result.Unrecovered} {
		for i, path := range *paths {
			if given, ok := named[path]; ok {
				(*paths)[i] = given
			}
		}
	}
	return result, err
}

// resolvedPlan is the plan with every Path its resolved file.
func (p Plan) resolvedPlan() Plan {
	resolve := func(changes []Change) []Change {
		out := slices.Clone(changes)
		for i := range out {
			out[i].Path = out[i].target()
		}
		return out
	}
	return Plan{changes: resolve(p.changes), guards: resolve(p.guards)}
}

func (p Plan) applyResolved(ctx context.Context, write checkedWriteFunc) (Result, error) {
	var result Result
	unlock, err := lockOwners(ctx, append(p.Paths(), p.Guarded()...))
	if err != nil {
		return result, err
	}
	defer unlock()
	for _, change := range append(slices.Clone(p.guards), p.changes...) {
		if err := change.checkBefore(); err != nil {
			if errors.Is(err, ErrStale) {
				result.Conflicting = append(result.Conflicting, change.Path)
			}
			return result, fmt.Errorf("preflight %s: %w", change.Path, err)
		}
	}

	made := map[string][]string{} // the folders made for each file, the innermost first
	for _, change := range p.changes {
		check := func() error {
			if err := ctx.Err(); err != nil {
				return err
			}
			return change.checkBefore()
		}
		var err error
		if change.Delete {
			err = removeChecked(change, check)
		} else {
			if change.MakeFolders {
				made[change.Path], err = makeFolders(filepath.Dir(change.Path))
			}
			if err == nil {
				err = write(change.Path, change.After, change.Mode, check)
			}
		}
		if err != nil {
			if errors.Is(err, ErrStale) {
				result.Conflicting = append(result.Conflicting, change.Path)
			}
			if errors.Is(err, atomicfile.ErrAfterReplace) {
				result.Changed = append(result.Changed, change.Path)
			}
			rollbackErr := p.rollback(write, result.Changed, &result)
			// The changes undone leave the folders made for them empty.
			for i := len(p.changes) - 1; i >= 0; i-- {
				for _, dir := range made[p.changes[i].Path] {
					_ = os.Remove(dir) // one with something in it stays
				}
			}
			return result, errors.Join(fmt.Errorf("apply %s: %w", change.Path, err), rollbackErr)
		}
		result.Changed = append(result.Changed, change.Path)
	}
	return result, nil
}

// makeFolders makes dir and the folders above it that are missing, and
// returns those it made, dir first.
func makeFolders(dir string) ([]string, error) {
	var missing []string
	for at := dir; ; at = filepath.Dir(at) {
		if _, err := os.Lstat(at); !errors.Is(err, os.ErrNotExist) {
			break
		}
		missing = append(missing, at)
	}
	return missing, os.MkdirAll(dir, 0o755)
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
		if change.Create {
			// Undo a creation by deleting the file it wrote.
			if err := removeChecked(Change{Path: path}, check); err != nil && !errors.Is(err, os.ErrNotExist) {
				result.Unrecovered = append(result.Unrecovered, path)
				if errors.Is(err, ErrStale) {
					result.Conflicting = append(result.Conflicting, path)
				}
				errs = append(errs, fmt.Errorf("rollback %s: %w", path, err))
				continue
			}
			result.RolledBack = append(result.RolledBack, path)
			continue
		}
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

// checkBefore checks that the file still holds what the change was planned
// from: the same contents, or for a creation, nothing.
func (c Change) checkBefore() error {
	if c.Create {
		if err := checkAbsent(c.Path); err != nil {
			return fmt.Errorf("%w: %s exists now", ErrStale, c.Path)
		}
		return nil
	}
	return checkRevision(c.Path, c.hash)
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
	current, err := atomicfile.ReadFile(path)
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

// ReadBefore reads path as it was before changes: the Before of the first
// change that writes it, or the file on disk when none does. A file a
// change creates did not exist. A lockfile writer checks the lockfile
// against the files as they were with it, which is the disk until the
// changes are applied, and their Before once they are.
func ReadBefore(changes []Change, path string) ([]byte, error) {
	file := (Change{Path: path}).identity()
	for _, c := range changes {
		if c.ReadOnly || c.identity() != file {
			continue
		}
		if c.Create {
			return nil, &os.PathError{Op: "open", Path: path, Err: os.ErrNotExist}
		}
		return append([]byte(nil), c.Before...), nil
	}
	return os.ReadFile(path)
}

// ReadAfter reads path as changes leave it, before they are written: the
// After of the last change that writes it, or the file on disk when none
// does. A file that change deletes does not exist. Guards are passed over.
func ReadAfter(changes []Change, path string) ([]byte, error) {
	file := (Change{Path: path}).identity()
	for i := len(changes) - 1; i >= 0; i-- {
		c := changes[i]
		if c.ReadOnly || c.identity() != file {
			continue
		}
		if c.Delete {
			return nil, &os.PathError{Op: "open", Path: path, Err: os.ErrNotExist}
		}
		return append([]byte(nil), c.After...), nil
	}
	return os.ReadFile(path)
}
