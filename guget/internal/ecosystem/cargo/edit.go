package cargo

import (
	"errors"
	"fmt"
	"os"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/toml"
)

// UpdateVersion rewrites the version requirement of project.Dependencies[dep]
// in the file that owns it: the project's Cargo.toml, or the workspace
// root's [workspace.dependencies] entry for an inherited dependency. It
// keeps the requirement's operator and every other byte of the file, and
// changes only that one declaration. Cargo.lock is not changed.
func (a *Adapter) UpdateVersion(project ecosystem.Project, dep int, version string) (edit.Change, error) {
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
	if !ok {
		return edit.Change{}, errors.New(editSupport(d.EffectiveSpec).Reason)
	}

	manifestData, err := os.ReadFile(project.Manifest)
	if err != nil {
		return edit.Change{}, err
	}
	entry, err := declaration(project.Manifest, manifestData, dep, d)
	if err != nil {
		return edit.Change{}, err
	}
	owner, data := project.Manifest, manifestData
	if entry.workspace {
		// Inherited: the version lives in the root's [workspace.dependencies].
		owner = d.VersionOwner
		if data, err = os.ReadFile(owner); err != nil {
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
	after, err := toml.ReplaceString(data, entry.versionAt, spec)
	if err != nil {
		return edit.Change{}, fmt.Errorf("%s: %w", owner, err)
	}
	return edit.NewChange(owner, data, after)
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
