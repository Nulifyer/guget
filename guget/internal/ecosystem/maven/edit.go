package maven

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// UpdateVersion rewrites the literal that defines the version of
// project.Dependencies[index] in the file that owns it: a <version> or
// <properties> entry of a POM, a version catalog entry, a gradle.properties
// value, a variable in a build script, or the version inside a
// "group:artifact:version" string. Every other byte of the file is kept.
//
// For a Gradle project with dependency locks, the update also names what
// moves in the lock (Update.Lock), as --update-locks would be given it: the
// library and every other one sharing its version entry, pinned to version;
// a dynamic version that already takes version ("1.+" to 1.4) refreshes
// instead, the others sharing it to whatever it takes for them. Plugins and buildscript classpath dependencies name nothing:
// their lockfiles are Gradle's.
func (a *Adapter) UpdateVersion(ctx context.Context, project ecosystem.Project, index int, version string) (ecosystem.Update, error) {
	change, err := a.editVersion(ctx, project, index, version)
	if err != nil {
		return ecosystem.Update{}, err
	}
	u := ecosystem.Update{Changes: []edit.Change{change}}
	if d := project.Dependencies[index]; project.Tool == "gradle" && project.Lockfile != "" && a.WritesLock(project.Lockfile) &&
		strings.Contains(d.Name, ":") && d.Kind != "classpath" && d.Kind != "plugin" {
		refresh := string(change.Before) == string(change.After)
		for _, name := range lockCoordinates(project, []int{index}) {
			move := ecosystem.LockMove{Name: name, Version: version, Refresh: refresh}
			if refresh && name != d.Name {
				move.Version = "" // what the shared dynamic version takes for it
			}
			u.Lock = append(u.Lock, move)
		}
	}
	return u, nil
}

// editVersion is UpdateVersion's manifest edit.
func (a *Adapter) editVersion(ctx context.Context, project ecosystem.Project, index int, version string) (edit.Change, error) {
	if index < 0 || index >= len(project.Dependencies) {
		return edit.Change{}, fmt.Errorf("%s has no dependency %d", project.Manifest, index)
	}
	dep := project.Dependencies[index]
	if !dep.Edit.Supported {
		return edit.Change{}, errors.New(dep.Edit.Reason)
	}
	if !isPlainVersion(version) {
		return edit.Change{}, fmt.Errorf("%q is not a version", version)
	}
	// A pin keeps its form: "[1.2.3]" becomes "[1.3.0]", "1.2.3!!"
	// becomes "1.3.0!!".
	if text, ok := (Versioning{}).Rewrite(dep.EffectiveSpec, version); ok {
		version = text
	}
	// Identical declarations in one file (the same coordinates, kind, and
	// version written twice) are told apart by their order.
	ordinal := 0
	for _, d := range project.Dependencies[:index] {
		if d.Name == dep.Name && d.Kind == dep.Kind && d.Spec == dep.Spec && d.VersionOwner == dep.VersionOwner {
			ordinal++
		}
	}
	owner := dep.VersionOwner
	var before, after []byte
	var err error
	switch {
	case strings.HasSuffix(owner, ".toml"):
		before, after, err = updateCatalog(dep, version)
	case strings.HasSuffix(owner, ".xml"):
		before, after, err = updatePOM(project, dep, ordinal, version)
	case strings.HasSuffix(owner, ".properties"):
		before, after, err = updateProperties(dep, version)
	default:
		before, after, err = updateScript(dep, ordinal, version)
	}
	if err != nil {
		return edit.Change{}, fmt.Errorf("%s: %w", owner, err)
	}
	return edit.NewChange(owner, before, after)
}

type span struct{ start, end int }

// spliceSpan replaces s, which must read old, with replacement.
func spliceSpan(data []byte, s span, old, replacement string) ([]byte, error) {
	if s.start < 0 || s.end > len(data) || s.start > s.end || string(data[s.start:s.end]) != old {
		return nil, fmt.Errorf("the version changed since it was read (expected %q)", old)
	}
	return splice(data, s.start, s.end, replacement), nil
}

func updatePOM(project ecosystem.Project, dep ecosystem.Dependency, ordinal int, version string) ([]byte, []byte, error) {
	set := newPomSet("")
	if owner, err := set.load(dep.VersionOwner); err == nil && owner.artifactID != "" {
		set.byCoord[owner.group()+":"+owner.artifactID] = owner
	}
	p, err := set.load(project.Manifest)
	if err != nil {
		return nil, nil, err
	}
	var owner *pomFile
	var spans []span
	for _, d := range set.decls(p) {
		if d.name() != dep.Name || d.kind != dep.Kind || d.raw != dep.Spec || d.raw == "" {
			continue
		}
		info := set.resolveVersion(p, d.raw, d.versionNode)
		if info.reason != "" || info.owner == nil || info.owner.path != dep.VersionOwner {
			continue
		}
		if info.effective != dep.EffectiveSpec {
			return nil, nil, fmt.Errorf("the version of %s changed since it was read (found %q, expected %q)", dep.Name, info.effective, dep.EffectiveSpec)
		}
		owner = info.owner
		raw := owner.data[info.node.start:info.node.end]
		at := info.node.start + strings.Index(string(raw), info.effective)
		if strings.TrimSpace(string(raw)) != info.effective {
			return nil, nil, fmt.Errorf("<%s> holds more than the version; edit it by hand", info.node.name)
		}
		spans = append(spans, span{at, at + len(info.effective)})
	}
	if owner == nil || ordinal >= len(spans) {
		return nil, nil, fmt.Errorf("no editable version of %s found", dep.Name)
	}
	after, err := spliceSpan(owner.data, spans[ordinal], dep.EffectiveSpec, version)
	return owner.data, after, err
}

// specRef is the reference a Spec names: catalog:..., var:..., or "".
func specRef(spec string) string {
	expr := spec
	if strings.HasPrefix(spec, "$") {
		s := &script{kotlin: false}
		e, ok := s.interpolationRef(spec)
		if !ok {
			return ""
		}
		expr = e
	}
	return refOf(expr)
}

func updateCatalog(dep ecosystem.Dependency, version string) ([]byte, []byte, error) {
	c, err := loadCatalog("", dep.VersionOwner)
	if err != nil {
		return nil, nil, err
	}
	var v *catVersion
	if ref := specRef(dep.Spec); strings.HasPrefix(ref, "catalog:") {
		_, accessor, _ := strings.Cut(strings.TrimPrefix(ref, "catalog:"), ":")
		_, _, v = c.lookup(accessor)
	} else if _, rest, ok := strings.Cut(dep.Spec, "."); ok {
		entries, _, ver := c.lookup(rest)
		v = ver
		for _, e := range entries {
			if e.coordinate() == dep.Name {
				cv := c.version(e)
				v = &cv
				break
			}
		}
	}
	if v == nil {
		return nil, nil, fmt.Errorf("no catalog entry for %s", dep.Spec)
	}
	if v.reason != "" {
		return nil, nil, errors.New(v.reason)
	}
	after, err := spliceSpan(c.doc.Data, span{v.start, v.end}, dep.EffectiveSpec, version)
	return c.doc.Data, after, err
}

func updateProperties(dep ecosystem.Dependency, version string) ([]byte, []byte, error) {
	name, ok := strings.CutPrefix(specRef(dep.Spec), "var:")
	if !ok {
		return nil, nil, fmt.Errorf("%q names no property", dep.Spec)
	}
	data, err := os.ReadFile(dep.VersionOwner)
	if err != nil {
		return nil, nil, err
	}
	p := parseProperties(dep.VersionOwner, data)
	e, ok := p.entries[name]
	if !ok {
		return nil, nil, fmt.Errorf("no property %s", name)
	}
	if !e.editable {
		return nil, nil, errors.New("the property value spans lines or uses escapes")
	}
	after, err := spliceSpan(data, span{e.start, e.end}, dep.EffectiveSpec, version)
	return data, after, err
}

func updateScript(dep ecosystem.Dependency, ordinal int, version string) ([]byte, []byte, error) {
	data, err := os.ReadFile(dep.VersionOwner)
	if err != nil {
		return nil, nil, err
	}
	s := lexScript(dep.VersionOwner, data)
	var spans []span
	if dep.Spec == dep.EffectiveSpec {
		// The literal sits in the declaration itself.
		for _, d := range s.decls() {
			if d.accessor == "" && d.name == dep.Name && d.kind == dep.Kind && d.ver.literal && d.ver.text == dep.Spec {
				spans = append(spans, span{d.ver.start, d.ver.end})
			}
		}
	} else if name, ok := strings.CutPrefix(specRef(dep.Spec), "var:"); ok {
		if d, ok := s.defs()[name]; ok && !d.delegated && !s.toks[d.tok].interp {
			t := s.toks[d.tok]
			spans = append(spans, span{t.cstart, t.cend})
		}
		ordinal = 0 // every declaration using the variable shares its one definition
	}
	if ordinal >= len(spans) {
		return nil, nil, fmt.Errorf("no editable version of %s found in %s", dep.Name, filepath.Base(dep.VersionOwner))
	}
	after, err := spliceSpan(data, spans[ordinal], dep.EffectiveSpec, version)
	return data, after, err
}
