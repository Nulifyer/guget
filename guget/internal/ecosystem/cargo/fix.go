package cargo

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// Fixes: Cargo moves one locked crate to a precise version, and a parent
// moves through its own update. It has no version override.
func (a *Adapter) Fixes() []ecosystem.FixKind {
	return []ecosystem.FixKind{ecosystem.FixLockMove, ecosystem.FixBumpParent}
}

// LockMove is "cargo update -p name@locked --precise version" in the
// lockfile's directory, which moves the one locked crate and fails when a
// crate requiring it does not allow version. The locked version in the
// package ID picks the entry when Cargo.lock holds the crate more than
// once: the one version can replace, inside the same compatible series.
func (a *Adapter) LockMove(project ecosystem.Project, name, version string) ([]ecosystem.Command, error) {
	if project.Lockfile == "" {
		return nil, fmt.Errorf("%s has no Cargo.lock to move %s in", filepath.Base(project.Manifest), name)
	}
	if _, err := parseVersion(version); err != nil {
		return nil, fmt.Errorf("%q is not a version: %w", version, err)
	}
	if strings.HasPrefix(name, "-") {
		return nil, fmt.Errorf("%q is not a crate name", name)
	}
	lock, err := readLock(project.Lockfile)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", project.Lockfile, err)
	}
	var locked []string
	for _, p := range lock.Package {
		if p.Name == name && (strings.HasPrefix(p.Source, "registry+") || strings.HasPrefix(p.Source, "sparse+")) {
			locked = append(locked, p.Version)
		}
	}
	from := ""
	switch len(locked) {
	case 0:
		return nil, fmt.Errorf("%s does not lock %s from a registry", filepath.Base(project.Lockfile), name)
	case 1:
		from = locked[0]
	default:
		var same []string
		for _, v := range locked {
			if ecosystem.UpdateType(Versioning{}, v, version) != ecosystem.ChangeMajor {
				same = append(same, v)
			}
		}
		if len(same) != 1 {
			return nil, fmt.Errorf("%s locks %s at %s; none is the one %s replaces", filepath.Base(project.Lockfile), name, strings.Join(locked, ", "), version)
		}
		from = same[0]
	}
	if from == version {
		return nil, fmt.Errorf("%s is already locked at %s", name, version)
	}
	return []ecosystem.Command{{
		Dir:  filepath.Dir(project.Lockfile),
		Argv: []string{"cargo", "update", "-p", name + "@" + from, "--precise", version},
	}}, nil
}

// Override refuses: Cargo has no way to choose a crate's version for the
// whole graph. [patch] replaces where a crate comes from, and the patched
// crate must still match every requirement.
func (a *Adapter) Override(context.Context, []edit.Change, ecosystem.Project, string, string) ([]edit.Change, error) {
	return nil, ecosystem.UnsupportedFix("Cargo has no version override ([patch] replaces a crate's source, and the replacement must still match every requirement); move it inside its parents' requirements or update the parent")
}
