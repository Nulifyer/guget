package cargo

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/toml"
)

// UpdateVersion moves project.Dependencies[dep] to version. Inside the
// declared requirement, with a Cargo.lock that resolves the crate, it is
// cargo update's own move (lockfileMove), which changes only Cargo.lock.
// Otherwise it is a manifest edit (editVersion).
//
// With a Cargo.lock, the update also names what moves in it (Update.Lock),
// which guget writes itself (WriteLock): cargo update's move, or the
// version a manifest edit writes. The cargo command stays the fallback
// for a lockfile guget leaves to Cargo.
func (a *Adapter) UpdateVersion(_ context.Context, pending []edit.Change, project ecosystem.Project, dep int, version string) (ecosystem.Update, error) {
	if commands, ok := lockfileMove(project, dep, version); ok {
		u := ecosystem.Update{Commands: commands}
		if nativeLock(project) {
			u.Lock = []ecosystem.LockMove{{Name: project.Dependencies[dep].Name, Version: version, Refresh: true}}
		}
		return u, nil
	}
	change, err := a.editVersionWith(pending, project, dep, version)
	if err != nil {
		return ecosystem.Update{}, err
	}
	u := ecosystem.Update{Changes: []edit.Change{change}}
	if nativeLock(project) {
		u.Lock = []ecosystem.LockMove{{Name: project.Dependencies[dep].Name, Version: version}}
	}
	return u, nil
}

var _ ecosystem.PickUpdater = (*Adapter)(nil)

// UpdatePicked is UpdateVersion for a version the user named: inside the
// requirement it raises the requirement too ("0.4.20" to "0.4.25"), unless
// that is what the requirement says already ("0.4.*") or it has no form to
// rewrite.
func (a *Adapter) UpdatePicked(ctx context.Context, pending []edit.Change, project ecosystem.Project, dep int, version string) (ecosystem.Update, error) {
	u, err := a.UpdateVersion(ctx, pending, project, dep, version)
	if err != nil || len(u.Commands) == 0 {
		return u, err
	}
	spec := project.Dependencies[dep].EffectiveSpec
	if raised, ok := (Versioning{}).Rewrite(spec, version); !ok || raised == spec {
		return u, nil
	}
	change, err := a.editVersionWith(pending, project, dep, version)
	if err != nil {
		return ecosystem.Update{}, err
	}
	u.Changes, u.Commands = []edit.Change{change}, lockAfterEdit(project, project.Dependencies[dep].Name, version)
	for i := range u.Lock {
		u.Lock[i].Refresh = false
	}
	return u, nil
}

// lockAfterEdit locks name at exactly version once the requirement asks for
// it or newer. Cargo.lock's version no longer fits then, and cargo update
// --precise alone takes the newest that does: --workspace makes that move
// first, and --precise the one from there. The package ID names the
// compatible series, since what the first run locks is not known.
func lockAfterEdit(project ecosystem.Project, name, version string) []ecosystem.Command {
	v, err := parseVersion(version)
	if err != nil {
		return nil
	}
	series := fmt.Sprint(v.major)
	switch {
	case v.major != 0:
	case v.minor != 0:
		series = fmt.Sprintf("0.%d", v.minor)
	default:
		series = fmt.Sprintf("0.0.%d", v.patch)
	}
	dir := filepath.Dir(project.Lockfile)
	return []ecosystem.Command{
		{Dir: dir, Argv: []string{"cargo", "update", "--workspace"}},
		{Dir: dir, Argv: []string{"cargo", "update", "-p", name + "@" + series, "--precise", version}},
	}
}

// nativeLock reports whether guget writes project's lockfile itself.
func nativeLock(project ecosystem.Project) bool {
	return project.Lockfile != "" && filepath.Base(project.Lockfile) == "Cargo.lock"
}

// lockfileMove is "cargo update -p name@resolved --precise version", run in
// the lockfile's directory: it moves the one crate in Cargo.lock to exactly
// version and leaves the manifests and every other locked crate alone. The
// resolved version in the package ID picks the right entry when Cargo.lock
// holds the crate at more than one version. It applies only when version
// satisfies the requirement as written (an exact "=1.2.3" pin is matched
// by 1.2.3 alone, so moving a pin edits the manifest and keeps the "=")
// and the lockfile resolves the dependency from a registry.
func lockfileMove(project ecosystem.Project, dep int, version string) ([]ecosystem.Command, bool) {
	if dep < 0 || dep >= len(project.Dependencies) || project.Lockfile == "" {
		return nil, false
	}
	d := project.Dependencies[dep]
	if !d.Edit.Supported || d.Source == "" || d.Resolved == "" || d.Resolved == version || strings.HasPrefix(d.Name, "-") {
		return nil, false
	}
	if _, err := parseVersion(version); err != nil {
		return nil, false
	}
	if match, ok := (Versioning{}).Matches(d.EffectiveSpec, version); !ok || !match {
		return nil, false
	}
	return []ecosystem.Command{{
		Dir:  filepath.Dir(project.Lockfile),
		Argv: []string{"cargo", "update", "-p", d.Name + "@" + d.Resolved, "--precise", version},
	}}, true
}

var _ ecosystem.MoveRefuser = (*Adapter)(nil)

// RefusedMove is nil: without --precise cargo update takes no ceiling, so
// a crate that another requirement keeps below the version stays.
func (a *Adapter) RefusedMove([]ecosystem.Command) ([]ecosystem.Command, bool) { return nil, true }

var _ ecosystem.LockfileMover = (*Adapter)(nil)

// MovesLockfileOnly reports whether UpdateVersion moves
// project.Dependencies[index] to version in the lockfile alone.
func (a *Adapter) MovesLockfileOnly(project ecosystem.Project, index int, version string) bool {
	_, ok := lockfileMove(project, index, version)
	return ok
}

// editVersion rewrites the version requirement of project.Dependencies[dep]
// in the file that owns it: the project's Cargo.toml, or the workspace
// root's [workspace.dependencies] entry for an inherited dependency. It
// keeps the requirement's operator and every other byte of the file, and
// changes only that one declaration. Cargo.lock is not changed.
func (a *Adapter) editVersion(project ecosystem.Project, dep int, version string) (edit.Change, error) {
	return a.editVersionWith(nil, project, dep, version)
}

// editVersionWith is editVersion planned from the files as pending leaves
// them.
func (a *Adapter) editVersionWith(pending []edit.Change, project ecosystem.Project, dep int, version string) (edit.Change, error) {
	if dep < 0 || dep >= len(project.Dependencies) {
		return edit.Change{}, fmt.Errorf("%s has no dependency %d", project.Manifest, dep)
	}
	d := project.Dependencies[dep]
	if !d.Edit.Supported {
		return edit.Change{}, errors.New(d.Edit.Reason)
	}
	if _, err := parseVersion(version); err != nil {
		return edit.Change{}, fmt.Errorf("%q is not a version: %w", version, err)
	}
	spec, ok := Versioning{}.Rewrite(d.EffectiveSpec, version)
	switch {
	case !ok && d.Held:
		return edit.Change{}, fmt.Errorf("%s is pinned at %q, a range guget cannot rewrite; edit %s by hand to go past it", d.Name, d.EffectiveSpec, filepath.Base(d.VersionOwner))
	case !ok:
		return edit.Change{}, errors.New(editSupport(d.EffectiveSpec).Reason)
	case spec == d.EffectiveSpec:
		return edit.Change{}, fmt.Errorf("%s %q already allows %s; only Cargo.lock can move to it", d.Name, d.EffectiveSpec, version)
	}

	manifestData, err := edit.ReadBefore(pending, project.Manifest)
	if err != nil {
		return edit.Change{}, err
	}
	entry, err := declaration(project.Manifest, manifestData, dep, d)
	if err != nil {
		return edit.Change{}, err
	}
	owner, data := project.Manifest, manifestData
	declared := entry
	if entry.workspace {
		// Inherited: the version lives in the root's [workspace.dependencies].
		owner = d.VersionOwner
		if data, err = edit.ReadBefore(pending, owner); err != nil {
			return edit.Change{}, err
		}
		root, err := parseManifest(owner, data)
		if err != nil {
			return edit.Change{}, fmt.Errorf("%s: %w", owner, err)
		}
		key := entry.key
		entry = nil
		for _, wd := range root.wsDeps {
			if wd.key == key {
				entry = wd
				break
			}
		}
		if entry == nil {
			return edit.Change{}, fmt.Errorf("%s no longer declares %s in [workspace.dependencies]", owner, key)
		}
	}
	if !entry.hasVersion || entry.version != d.EffectiveSpec || entry.path != "" || entry.git != "" {
		return edit.Change{}, fmt.Errorf("%s changed since it was read: %s is no longer %q", owner, d.Name, d.EffectiveSpec)
	}
	before := data
	if len(pending) > 0 {
		if _, _, err := pendingEntry(pending, project.Manifest, declared); err != nil {
			return edit.Change{}, err
		}
		now, after, err := pendingEntry(pending, owner, entry)
		if err != nil {
			return edit.Change{}, err
		}
		takes, err := ecosystem.PendingTakes(owner, entry.place(), entry.version, now.version, spec)
		if err != nil {
			return edit.Change{}, err
		}
		if !takes {
			return edit.NewChange(owner, before, after)
		}
		entry, data = now, after
	}
	after, err := toml.ReplaceString(data, entry.versionAt, spec)
	if err != nil {
		return edit.Change{}, fmt.Errorf("%s: %w", owner, err)
	}
	return edit.NewChange(owner, before, after)
}

// pendingEntry finds e, an entry of the manifest at path on disk, in the
// file as pending leaves it: its table and key name it there too. It
// returns the file's bytes with it, also with errPendingGone, when pending
// no longer declares it.
func pendingEntry(pending []edit.Change, path string, e *depEntry) (*depEntry, []byte, error) {
	data, err := edit.ReadAfter(pending, path)
	if err != nil {
		return nil, nil, err
	}
	m, err := parseManifest(path, data)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	for _, now := range append(slices.Clone(m.deps), m.wsDeps...) {
		if now.kind == e.kind && now.target == e.target && now.key == e.key && now.crate() == e.crate() &&
			now.workspace == e.workspace && now.hasVersion == e.hasVersion && now.path == e.path && now.git == e.git {
			return now, data, nil
		}
	}
	return nil, data, fmt.Errorf("%s: %w %s", path, errPendingGone, e.place())
}

var errPendingGone = errors.New("the edits not written yet no longer declare")

// place names the entry in its manifest, as "dependencies.serde".
func (d *depEntry) place() string {
	name := d.kind + "." + d.key
	if d.target != "" {
		name = "target." + d.target + "." + name
	}
	return name
}

// declaration finds the manifest entry Load reported as Dependencies[index]:
// Load lists a manifest's package dependencies in document order, then its
// [workspace.dependencies]. The entry must still describe d.
func declaration(path string, data []byte, index int, d ecosystem.Dependency) (*depEntry, error) {
	m, err := parseManifest(path, data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	entries := m.deps
	if m.hasWorkspace {
		entries = append(append([]*depEntry(nil), m.deps...), m.wsDeps...)
	}
	stale := fmt.Errorf("%s changed since it was read; reload before updating %s", path, d.Name)
	if index >= len(entries) {
		return nil, stale
	}
	e := entries[index]
	if e.kind != d.Kind || (e.workspace != (d.Spec == "workspace")) || (!e.workspace && (e.crate() != d.Name || e.version != d.Spec)) {
		return nil, stale
	}
	return e, nil
}
