package nuget

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/lockgraph"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/edit"
)

var _ ecosystem.LockWriter = (*Adapter)(nil)

// WritesLock reports whether lockfile is a packages.lock.json, which guget
// writes itself after an edit.
func (a *Adapter) WritesLock(lockfile string) bool {
	base := strings.ToLower(filepath.Base(lockfile))
	return strings.HasPrefix(base, "packages.") && strings.HasSuffix(base, ".lock.json")
}

// lockMoves are the lock file moves of an update to version of the
// dependency at dep, when guget writes project's lock file: the version
// the edit writes. NuGet has no move inside a range of its own, so every
// move is the edit's.
func (a *Adapter) lockMoves(project ecosystem.Project, dep int, version string) []ecosystem.LockMove {
	if project.Lockfile == "" || !a.WritesLock(project.Lockfile) || dep < 0 || dep >= len(project.Dependencies) {
		return nil
	}
	return []ecosystem.LockMove{{Name: project.Dependencies[dep].Name, Version: version}}
}

// WriteLock writes an existing packages.lock.json as restore would after
// changes: guget resolves the project's packages per target framework the
// way restore does, from the sources NuGet.Config names, and runs no
// dotnet. It never creates one. moves need no handling of their own: the
// lock file follows from the project files as changes leave them.
//
// It first resolves the project files as they were before changes and
// checks the result against the lock file; a lock file guget would not have written
// the same way is left to restore.
func (a *Adapter) WriteLock(ctx context.Context, lockfile string, changes []edit.Change, moves []ecosystem.LockMove) (edit.Change, []string, bool, string, error) {
	// The lookups started ahead of the walk end with the write.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	before, err := os.ReadFile(lockfile)
	if errors.Is(err, os.ErrNotExist) {
		return edit.Change{}, nil, false, "", nil
	}
	if err != nil {
		return edit.Change{}, nil, false, "", err
	}
	owner, why := a.lockOwner(lockfile)
	if why != "" {
		return edit.Change{}, nil, false, why, nil
	}
	old, err := lockgraph.Parse(before)
	if err != nil {
		return edit.Change{}, nil, false, "its format is not covered", nil
	}
	read := func(path string) ([]byte, error) {
		for i := len(changes) - 1; i >= 0; i-- {
			if sameFile(changes[i].Path, path) && !changes[i].ReadOnly {
				if changes[i].Delete {
					return nil, &os.PathError{Op: "open", Path: path, Err: os.ErrNotExist}
				}
				return changes[i].After, nil
			}
		}
		return os.ReadFile(path)
	}
	src, why, err := a.lockSource(ctx, owner, old)
	if err != nil || why != "" {
		return edit.Change{}, nil, false, why, err
	}

	// The lock file must be what guget resolves for the files as they
	// were with it.
	readOld := func(path string) ([]byte, error) { return edit.ReadBefore(changes, path) }
	current, why, err := a.lockSpec(ctx, owner.FilePath, readOld, src, old)
	if err != nil || why != "" {
		return edit.Change{}, nil, false, why, err
	}
	current.ContentHash = src.oldHashes
	resolved, _, err := lockgraph.Build(ctx, current.Spec)
	if why, err := unsupportedWhy(err); err != nil || why != "" {
		return edit.Change{}, nil, false, why, err
	}
	if !sameLock(resolved, old) {
		if why := prunable(current.Spec, old, resolved); why != "" {
			return edit.Change{}, nil, false, why, nil
		}
		return edit.Change{}, nil, false, "it is not what guget resolves for the project", nil
	}

	next, why, err := a.lockSpec(ctx, owner.FilePath, read, src, old)
	if err != nil || why != "" {
		return edit.Change{}, nil, false, why, err
	}
	next.ContentHash = src.contentHash
	lock, warnings, err := lockgraph.Build(ctx, next.Spec)
	if why, err := unsupportedWhy(err); err != nil || why != "" {
		return edit.Change{}, nil, false, why, err
	}
	if len(warnings) > 0 && next.warningsFail {
		return edit.Change{}, nil, false, "restore would warn: " + warnings[0], nil
	}
	if stillValid(old, next.Spec, lock) {
		// Restore keeps a lock file that still matches the project.
		return edit.Change{}, nil, true, "", nil
	}
	if why := prunable(next.Spec, old, lock); why != "" {
		return edit.Change{}, nil, false, why, nil
	}
	if why, err := incompatible(ctx, src, next, old, lock); err != nil || why != "" {
		return edit.Change{}, nil, false, why, err
	}
	newline := "\n"
	if runtime.GOOS == "windows" {
		newline = "\r\n"
	}
	after := lock.Marshal(newline)
	if string(after) == string(before) {
		return edit.Change{}, nil, true, "", nil
	}
	change, err := edit.NewChange(lockfile, before, after)
	if err != nil {
		return edit.Change{}, nil, false, "", err
	}
	return change, nil, true, "", nil
}

// incompatible says which package restore would refuse for a framework
// (NU1202), or warn about where warnings fail it (NU1701). A package
// version the old lock file has for the framework passed restore's check
// already.
func incompatible(ctx context.Context, src *lockSource, plan *lockPlan, old, lock *lockgraph.Lockfile) (string, error) {
	for i, target := range lock.Targets {
		ot := old.Target(target.Name)
		for _, e := range target.Entries {
			if e.Type == lockgraph.TypeProject {
				continue
			}
			if o := ot.Entry(e.ID); o != nil && o.Type != lockgraph.TypeProject && o.Resolved == e.Resolved {
				continue
			}
			files, err := src.files(ctx, e.ID, nugetversion.ParseSemVer(e.Resolved))
			if err != nil {
				return "", err
			}
			ok, fallback, err := compatible(plan.targets[i], files)
			switch {
			case errors.Is(err, framework.ErrNearestUnsure):
				return fmt.Sprintf("the assets of %s %s for %s are not covered", e.ID, e.Resolved, target.Name), nil
			case err != nil:
				return "", err
			case !ok:
				return fmt.Sprintf("%s %s has no assets for %s (NU1202)", e.ID, e.Resolved, target.Name), nil
			case fallback && plan.warningsFail:
				return fmt.Sprintf("restore would warn: %s %s takes .NET Framework assets (NU1701)", e.ID, e.Resolved), nil
			}
		}
	}
	return "", nil
}

func unsupportedWhy(err error) (string, error) {
	if errors.Is(err, lockgraph.ErrUnsupported) {
		return strings.TrimPrefix(err.Error(), lockgraph.ErrUnsupported.Error()+": "), nil
	}
	return "", err
}

// lockOwner is the one project of the last Load that restores with
// lockfile.
func (a *Adapter) lockOwner(lockfile string) (*msbuild.ParsedProject, string) {
	a.mu.Lock()
	workspace := a.workspace
	a.mu.Unlock()
	var owner *msbuild.ParsedProject
	for _, p := range workspace {
		if p.LockFile.Path == "" || !sameFile(p.LockFile.Path, lockfile) {
			continue
		}
		if owner != nil {
			return nil, "more than one project restores with it"
		}
		owner = p
	}
	if owner == nil {
		return nil, "no project restores with it"
	}
	if owner.LockFile.WithLockFile == msbuild.LockSettingFalse {
		return nil, "RestorePackagesWithLockFile is false (NU1005)"
	}
	return owner, ""
}

// sameLock reports whether two lock files hold the same targets and
// entries, content hashes aside.
func sameLock(a, b *lockgraph.Lockfile) bool {
	if a.Version != b.Version || len(a.Targets) != len(b.Targets) {
		return false
	}
	for i := range a.Targets {
		ta, tb := a.Targets[i], b.Targets[i]
		if ta.Name != tb.Name || len(ta.Entries) != len(tb.Entries) {
			return false
		}
		for j := range ta.Entries {
			ea, eb := ta.Entries[j], tb.Entries[j]
			if ea.ID != eb.ID || ea.Type != eb.Type || ea.Requested != eb.Requested || ea.Resolved != eb.Resolved || len(ea.Dependencies) != len(eb.Dependencies) {
				return false
			}
			for k := range ea.Dependencies {
				if ea.Dependencies[k] != eb.Dependencies[k] {
					return false
				}
			}
		}
	}
	return true
}

// stillValid is restore's check that a lock file still matches the
// project (PackagesLockFileUtilities.IsLockFileValid): the same frameworks,
// direct references, central versions and project references. Restore
// then keeps the lock file as it is.
func stillValid(old *lockgraph.Lockfile, spec lockgraph.Spec, lock *lockgraph.Lockfile) bool {
	if len(old.Targets) != len(lock.Targets) {
		return false
	}
	for i, fw := range spec.Frameworks {
		ot, nt := old.Targets[i], lock.Targets[i]
		if ot.Name != nt.Name {
			return false
		}
		of, nf := entriesOf(ot, lockgraph.TypeDirect), entriesOf(nt, lockgraph.TypeDirect)
		if len(of) != len(nf) {
			return false
		}
		for _, e := range nf {
			o := ot.Entry(e.ID)
			if o == nil || o.Type != lockgraph.TypeDirect || o.Requested != e.Requested {
				return false
			}
		}
		for _, e := range ot.Entries {
			switch e.Type {
			case lockgraph.TypeCentralTransitive:
				c, ok := fw.Central[strings.ToLower(e.ID)]
				if !ok || lockgraph.RangeString(c.Range) != e.Requested {
					return false
				}
			case lockgraph.TypeTransitive:
				if _, ok := fw.Central[strings.ToLower(e.ID)]; ok {
					return false
				}
			}
		}
		op, np := entriesOf(ot, lockgraph.TypeProject), entriesOf(nt, lockgraph.TypeProject)
		if len(op) != len(np) {
			return false
		}
		for k := range np {
			if !strings.EqualFold(op[k].ID, np[k].ID) || len(op[k].Dependencies) != len(np[k].Dependencies) {
				return false
			}
			for d := range np[k].Dependencies {
				if !strings.EqualFold(op[k].Dependencies[d].ID, np[k].Dependencies[d].ID) || op[k].Dependencies[d].Range != np[k].Dependencies[d].Range {
					return false
				}
			}
		}
	}
	return true
}

func entriesOf(t lockgraph.Target, kind string) []lockgraph.Entry {
	var out []lockgraph.Entry
	for _, e := range t.Entries {
		if e.Type == kind {
			out = append(out, e)
		}
	}
	return out
}

// prunable refuses a lock file restore may write differently because it
// prunes packages the framework provides (.NET 10 and later): a package
// whose name the framework could provide, or one depending on such a
// package, must be in the old lock file as it is in the new one. guget does
// not read the SDK's pruning data.
func prunable(spec lockgraph.Spec, old, lock *lockgraph.Lockfile) string {
	for i, fw := range spec.Frameworks {
		if !fw.Pruning {
			continue
		}
		ot := old.Target(lock.Targets[i].Name)
		for _, e := range lock.Targets[i].Entries {
			if e.Type == lockgraph.TypeProject {
				continue
			}
			risky := frameworkProvided(e.ID)
			for _, d := range e.Dependencies {
				risky = risky || frameworkProvided(d.ID)
			}
			if !risky {
				continue
			}
			o := ot.Entry(e.ID)
			if o == nil || o.Resolved != e.Resolved || len(o.Dependencies) != len(e.Dependencies) {
				return "package pruning in " + fw.Name
			}
			for k := range e.Dependencies {
				if o.Dependencies[k] != e.Dependencies[k] {
					return "package pruning in " + fw.Name
				}
			}
		}
	}
	return ""
}

// frameworkProvided reports whether a .NET shared framework could provide
// a package named id: every package its pruning data lists has one of
// these prefixes.
func frameworkProvided(id string) bool {
	lower := strings.ToLower(id)
	for _, prefix := range []string{"system.", "microsoft.", "runtime.", "netstandard."} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}
