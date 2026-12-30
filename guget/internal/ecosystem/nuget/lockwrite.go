package nuget

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/lockgraph"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/logging"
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
// checks the result against the lock file; a lock file guget would not have
// written the same way is left to restore, unless it only fell behind the
// project files (fellBehind): restore resolves such a project anew.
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
	// Floating ranges take the versions restore found then; newer ones may
	// be out since.
	lockFloats(current, old)
	resolved, _, err := lockgraph.Build(ctx, current.Spec)
	if why, err := unsupportedWhy(err); err != nil || why != "" {
		return edit.Change{}, nil, false, why, err
	}
	behind, disagrees := false, ""
	if !sameLock(resolved, old) {
		if why := prunable(current, old, resolved); why != "" {
			return edit.Change{}, nil, false, why, nil
		}
		// A lock file may lag the project's graph and still be one restore
		// keeps (a referenced project dropped a reference). In locked mode
		// guget's restore runs with --force-evaluate, which keeps none.
		valid, why := stillValid(old, current, resolved)
		behind = why == "" && fellBehind(old, resolved) && (valid || len(current.assumed) == 0)
		if !behind {
			disagrees = "it is not what guget resolves for the project"
			if len(current.assumed) > 0 {
				// An SDK target or a package's props may set what no file
				// does.
				disagrees += " with $(" + current.assumed[0] + ") empty"
			}
			if why != "" || !valid || current.lockedMode {
				return edit.Change{}, nil, false, disagrees, nil
			}
			// Restore keeps this one, and may keep it after the edit too.
		}
	}

	next, why, err := a.lockSpec(ctx, owner.FilePath, read, src, old)
	if err != nil || why != "" {
		return edit.Change{}, nil, false, why, err
	}
	next.ContentHash = src.contentHash
	lock, warnings, err := lockgraph.Build(ctx, next.Spec)
	if why, err := unsupportedWhy(err); err != nil || why != "" {
		if err == nil && !next.lockedMode {
			// Restore keeps a lock file that still matches the project
			// without resolving it again, whatever its floating ranges
			// match now.
			lockFloats(next, old)
			if kept, _, err := lockgraph.Build(ctx, next.Spec); err == nil {
				if valid, why := stillValid(old, next, kept); valid && why == "" {
					return edit.Change{}, nil, true, "", nil
				}
			}
		}
		return edit.Change{}, nil, false, why, err
	}
	warnings = append(next.pruneWarnings, warnings...)
	if len(warnings) > 0 && next.warningsFail {
		return edit.Change{}, nil, false, "restore would warn: " + warnings[0], nil
	}
	if !next.lockedMode {
		valid, why := stillValid(old, next, lock)
		if why != "" {
			return edit.Change{}, nil, false, why, nil
		}
		if valid {
			// Restore keeps a lock file that still matches the project.
			return edit.Change{}, nil, true, "", nil
		}
	}
	if disagrees != "" {
		return edit.Change{}, nil, false, disagrees, nil
	}
	if why := prunable(next, old, lock); why != "" {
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
	if names := rebuilt(old, lock, moves); behind && len(names) > 0 {
		logging.Info("%s: old entries removed to resolve: %s", filepath.Base(lockfile), strings.Join(names, ", "))
	}
	return change, nil, true, "", nil
}

// fellBehind reports whether edits of the project files since restore wrote
// old explain how it differs from now, guget's resolution of them. Each
// framework that differs must show such an edit (editedSince). Edits do not
// explain a reference the SDK may have added and guget does not know, or
// another answer to the same request.
func fellBehind(old, now *lockgraph.Lockfile) bool {
	if old.Version != now.Version || len(old.Targets) != len(now.Targets) {
		return false
	}
	for i, ot := range old.Targets {
		nt := now.Targets[i]
		if ot.Name != nt.Name {
			return false
		}
		if !sameTarget(ot, nt) && !editedSince(ot, nt) {
			return false
		}
		for _, o := range ot.Entries {
			n := nt.Entry(o.ID)
			direct := n != nil && n.Type == lockgraph.TypeDirect
			switch {
			case o.Type == lockgraph.TypeDirect && !direct && (frameworkProvided(o.ID) || strings.EqualFold(o.ID, "FSharp.Core")):
				return false
			case o.Type == lockgraph.TypeProject || n == nil || n.Type == lockgraph.TypeProject:
			case o.Type == lockgraph.TypeDirect && direct && o.Requested == n.Requested && o.Resolved != n.Resolved:
				return false
			case o.Resolved == n.Resolved && !slices.Equal(o.Dependencies, n.Dependencies):
				return false
			}
		}
	}
	return true
}

// editedSince reports whether old and now differ in what the project files
// say: the direct requests, the referenced projects and what they ask for,
// or the central versions of transitive packages. Transitive entries alone
// follow from the packages, where a difference is guget's own.
func editedSince(old, now lockgraph.Target) bool {
	asks := func(t lockgraph.Target) []string {
		var out []string
		for _, e := range t.Entries {
			switch id := strings.ToLower(e.ID); e.Type {
			case lockgraph.TypeDirect, lockgraph.TypeCentralTransitive:
				out = append(out, e.Type+" "+id+" "+e.Requested)
			case lockgraph.TypeProject:
				out = append(out, fmt.Sprintf("%s %s %v", e.Type, id, e.Dependencies))
			}
		}
		slices.Sort(out)
		return out
	}
	return !slices.Equal(asks(old), asks(now))
}

// rebuilt names the packages whose locked version changed though no move
// asked for it.
func rebuilt(old, now *lockgraph.Lockfile, moves []ecosystem.LockMove) []string {
	var out []string
	for _, nt := range now.Targets {
		ot := old.Target(nt.Name)
		for _, n := range nt.Entries {
			o := ot.Entry(n.ID)
			if o == nil || o.Resolved == n.Resolved || slices.Contains(out, n.ID) ||
				slices.ContainsFunc(moves, func(m ecosystem.LockMove) bool { return strings.EqualFold(m.Name, n.ID) }) {
				continue
			}
			out = append(out, n.ID)
		}
	}
	return out
}

// lockFloats makes plan's floating ranges take the versions old records.
func lockFloats(plan *lockPlan, old *lockgraph.Lockfile) {
	for _, fw := range plan.Frameworks {
		if p, ok := fw.Provider.(*lockProvider); ok {
			p.locked = old.Target(fw.Name)
		}
	}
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
	return owner, ""
}

// sameLock reports whether two lock files hold the same targets and
// entries, content hashes aside.
func sameLock(a, b *lockgraph.Lockfile) bool {
	if a.Version != b.Version || len(a.Targets) != len(b.Targets) {
		return false
	}
	for i := range a.Targets {
		if !sameTarget(a.Targets[i], b.Targets[i]) {
			return false
		}
	}
	return true
}

func sameTarget(a, b lockgraph.Target) bool {
	return a.Name == b.Name && slices.EqualFunc(a.Entries, b.Entries, func(x, y lockgraph.Entry) bool {
		return x.ID == y.ID && x.Type == y.Type && x.Requested == y.Requested && x.Resolved == y.Resolved && slices.Equal(x.Dependencies, y.Dependencies)
	})
}

// stillValid is restore's check that a lock file still matches the
// project (PackagesLockFileUtilities.IsLockFileValid): the same frameworks,
// direct references, central versions, and the dependencies of the
// projects it references. Restore then keeps the lock file as it is.
// why is set when guget cannot tell, where restore prunes with data guget
// does not read.
func stillValid(old *lockgraph.Lockfile, plan *lockPlan, lock *lockgraph.Lockfile) (bool, string) {
	if len(old.Targets) != len(lock.Targets) {
		return false, ""
	}
	for i, fw := range plan.Frameworks {
		ot, nt := old.Targets[i], lock.Targets[i]
		if ot.Name != nt.Name {
			return false, ""
		}
		of, nf := entriesOf(ot, lockgraph.TypeDirect), entriesOf(nt, lockgraph.TypeDirect)
		if len(of) != len(nf) {
			return false, ""
		}
		for _, e := range nf {
			o := ot.Entry(e.ID)
			if o == nil || o.Type != lockgraph.TypeDirect || o.Requested != e.Requested {
				return false, ""
			}
		}
		for _, e := range ot.Entries {
			switch e.Type {
			case lockgraph.TypeCentralTransitive:
				c, ok := fw.Central[strings.ToLower(e.ID)]
				if !ok || lockgraph.RangeString(c.Range) != e.Requested {
					return false, ""
				}
			case lockgraph.TypeTransitive:
				if _, ok := fw.Central[strings.ToLower(e.ID)]; ok {
					return false, ""
				}
			}
		}
		if valid, why := projectsValid(ot, fw, plan.pruneWhy[i]); !valid || why != "" {
			return valid, why
		}
	}
	return true, ""
}

// projectsValid is restore's check of the projects a framework
// references (HasP2PDependencyChanged): each one the project reaches, its
// own references and those of the projects it reaches without
// PrivateAssets="All", has an entry whose dependencies hold every
// package reference that flows from it at the same range, and every
// project reference. A package the framework prunes may be missing. Only
// where restore prunes nothing must the counts match too, so a reference
// a project drops, or a project reference the project drops, leaves the
// lock file valid.
func projectsValid(ot lockgraph.Target, fw lockgraph.FrameworkSpec, pruneWhy string) (bool, string) {
	var queue []string
	seen := map[string]bool{}
	for _, d := range fw.Root.Dependencies {
		if d.Kind == lockgraph.KindProject && !seen[strings.ToLower(d.Name)] {
			seen[strings.ToLower(d.Name)] = true
			queue = append(queue, d.Name)
		}
	}
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		var entry *lockgraph.Entry
		for k, e := range ot.Entries {
			if e.Type == lockgraph.TypeProject && strings.EqualFold(e.ID, name) {
				entry = &ot.Entries[k]
				break
			}
		}
		if entry == nil {
			return false, ""
		}
		node, err := fw.Provider.Project(name)
		if err != nil || node == nil {
			return false, ""
		}
		var packages, projects []lockgraph.Dependency
		for _, d := range node.Dependencies {
			switch {
			case d.Suppress:
			case d.Kind == lockgraph.KindPackage:
				packages = append(packages, d)
			case d.Kind == lockgraph.KindProject:
				projects = append(projects, d)
				if !seen[strings.ToLower(d.Name)] {
					seen[strings.ToLower(d.Name)] = true
					queue = append(queue, d.Name)
				}
			}
		}
		if len(packages)+len(projects) != len(entry.Dependencies) && len(fw.Prune) == 0 && !fw.Pruning {
			return false, ""
		}
		for _, d := range packages {
			var match *lockgraph.Pair
			for k, p := range entry.Dependencies {
				if strings.EqualFold(p.ID, d.Name) {
					match = &entry.Dependencies[k]
					break
				}
			}
			if match == nil && fw.Pruning && frameworkProvided(d.Name) {
				return false, pruneWhy
			}
			if match == nil && d.HasRange && prunes(fw.Prune, d.Name, d.Range) {
				continue
			}
			if match == nil || !d.HasRange || match.Range != lockgraph.RangeString(d.Range) {
				return false, ""
			}
		}
		for _, d := range projects {
			if !slices.ContainsFunc(entry.Dependencies, func(p lockgraph.Pair) bool { return strings.EqualFold(p.ID, d.Name) }) {
				return false, ""
			}
		}
	}
	return true, ""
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
// prunes packages a framework provides with data guget does not read
// (lockPlan.pruneWhy): a package whose name the framework could provide,
// or one depending on such a package, must be in the old lock file as it
// is in the new one.
func prunable(plan *lockPlan, old, lock *lockgraph.Lockfile) string {
	for i, fw := range plan.Frameworks {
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
				return plan.pruneWhy[i]
			}
			for k := range e.Dependencies {
				if o.Dependencies[k] != e.Dependencies[k] {
					return plan.pruneWhy[i]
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
