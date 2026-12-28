package maven

import (
	"context"
	"errors"
	"fmt"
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
	return a.UpdateVersionWith(ctx, nil, project, index, version)
}

var _ ecosystem.PendingUpdater = (*Adapter)(nil)

// UpdateVersionWith is UpdateVersion planned from the files as pending
// leaves them.
func (a *Adapter) UpdateVersionWith(_ context.Context, pending []edit.Change, project ecosystem.Project, index int, version string) (ecosystem.Update, error) {
	change, refresh, err := a.editVersion(pending, project, index, version)
	if err != nil {
		return ecosystem.Update{}, err
	}
	u := ecosystem.Update{Changes: []edit.Change{change}}
	if d := project.Dependencies[index]; project.Tool == "gradle" && project.Lockfile != "" && a.WritesLock(project.Lockfile) &&
		strings.Contains(d.Name, ":") && d.Kind != "classpath" && d.Kind != "plugin" {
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

// editVersion is UpdateVersion's manifest edit. keeps is set when the
// version as written, a dynamic one, already takes version.
func (a *Adapter) editVersion(pending []edit.Change, project ecosystem.Project, index int, version string) (change edit.Change, keeps bool, err error) {
	if index < 0 || index >= len(project.Dependencies) {
		return edit.Change{}, false, fmt.Errorf("%s has no dependency %d", project.Manifest, index)
	}
	dep := project.Dependencies[index]
	if !dep.Edit.Supported {
		return edit.Change{}, false, errors.New(dep.Edit.Reason)
	}
	if !isPlainVersion(version) {
		return edit.Change{}, false, fmt.Errorf("%q is not a version", version)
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
	readBefore := func(path string) ([]byte, error) { return edit.ReadBefore(pending, path) }
	before, places, err := versionPlaces(readBefore, project, dep)
	if err != nil {
		return edit.Change{}, false, fmt.Errorf("%s: %w", owner, err)
	}
	at, err := declaredPlace(places, dep, ordinal)
	if err != nil {
		return edit.Change{}, false, fmt.Errorf("%s: %w", owner, err)
	}
	keeps = version == dep.EffectiveSpec
	data, place := before, places[at]
	if found := string(before[place.start:place.end]); found != dep.EffectiveSpec {
		return edit.Change{}, false, fmt.Errorf("%s: the version of %s changed since it was read (found %q, expected %q)", owner, dep.Name, found, dep.EffectiveSpec)
	}
	if len(pending) > 0 {
		readAfter := func(path string) ([]byte, error) { return edit.ReadAfter(pending, path) }
		after, now, err := versionPlaces(readAfter, project, dep)
		if err == nil && (len(now) != len(places) || now[at].elsewhere || now[at].name != place.name) {
			err = fmt.Errorf("they add or remove %s", dep.Name)
		}
		if err == nil {
			err = now[at].err
		}
		if err != nil {
			return edit.Change{}, false, fmt.Errorf("%s, as the edits not written yet leave it: %w", owner, err)
		}
		text := string(after[now[at].start:now[at].end])
		takes, err := ecosystem.PendingTakes(owner, place.name, dep.EffectiveSpec, text, version)
		if err != nil {
			return edit.Change{}, false, err
		}
		if !takes {
			change, err = edit.NewChange(owner, before, after)
			return change, keeps, err
		}
		data, place = after, now[at]
	}
	after, err := spliceSpan(data, place.span, dep.EffectiveSpec, version)
	if err != nil {
		return edit.Change{}, false, fmt.Errorf("%s: %w", owner, err)
	}
	change, err = edit.NewChange(owner, before, after)
	return change, keeps, err
}

type span struct{ start, end int }

// spliceSpan replaces s, which must read old, with replacement.
func spliceSpan(data []byte, s span, old, replacement string) ([]byte, error) {
	if s.start < 0 || s.end > len(data) || s.start > s.end || string(data[s.start:s.end]) != old {
		return nil, fmt.Errorf("the version changed since it was read (expected %q)", old)
	}
	return splice(data, s.start, s.end, replacement), nil
}

// versionPlace is where a declaration's version is written.
type versionPlace struct {
	span
	// name is the property or catalog entry holding the version, or the
	// coordinates of the declaration that holds it itself.
	name string
	// spec is the declaration's own text, the Spec Load gives it.
	spec string
	// err is why the version there cannot be edited.
	err error
	// elsewhere is set when the version is not in dep's VersionOwner, or
	// guget does not edit it.
	elsewhere bool
	// shared is set for a definition every declaration using it shares.
	shared bool
}

// versionPlaces reads dep's VersionOwner through read and finds where the
// version is written for each declaration dep may be: those of its
// coordinates and kind, in file order, whatever their versions, or the one
// definition a catalog, property or variable has. An update moves only
// versions, so the places keep their order when others are written first.
func versionPlaces(read func(string) ([]byte, error), project ecosystem.Project, dep ecosystem.Dependency) ([]byte, []versionPlace, error) {
	switch owner := dep.VersionOwner; {
	case strings.HasSuffix(owner, ".toml"):
		return catalogPlace(read, dep)
	case strings.HasSuffix(owner, ".xml"):
		return pomPlaces(read, project, dep)
	case strings.HasSuffix(owner, ".properties"):
		return propertyPlace(read, dep)
	}
	return scriptPlaces(read, dep)
}

// declaredPlace is the index in places of dep, the ordinal of the
// declarations that read as Load read it.
func declaredPlace(places []versionPlace, dep ecosystem.Dependency, ordinal int) (int, error) {
	at := -1
	for i, p := range places {
		switch {
		case p.shared:
			return i, nil
		case p.spec != dep.Spec || p.elsewhere:
			continue
		case p.err != nil:
			return 0, p.err
		}
		if ordinal == 0 {
			at = i
		}
		ordinal--
	}
	if at >= 0 {
		return at, nil
	}
	if strings.HasSuffix(dep.VersionOwner, ".xml") {
		return 0, fmt.Errorf("no editable version of %s found", dep.Name)
	}
	return 0, fmt.Errorf("no editable version of %s found in %s", dep.Name, filepath.Base(dep.VersionOwner))
}

func pomPlaces(read func(string) ([]byte, error), project ecosystem.Project, dep ecosystem.Dependency) ([]byte, []versionPlace, error) {
	set := newPomSet("")
	set.read = read
	owner, err := set.load(dep.VersionOwner)
	if err == nil && owner.artifactID != "" {
		set.byCoord[owner.group()+":"+owner.artifactID] = owner
	}
	p, perr := set.load(project.Manifest)
	if perr != nil {
		return nil, nil, perr
	}
	if err != nil {
		return nil, nil, fmt.Errorf("no editable version of %s found", dep.Name)
	}
	var places []versionPlace
	for _, d := range set.decls(p) {
		if d.name() != dep.Name || d.kind != dep.Kind || d.raw == "" {
			continue
		}
		place := versionPlace{name: dep.Name, spec: d.raw}
		info := set.resolveVersion(p, d.raw, d.versionNode)
		if info.ref != "" {
			place.name = "${" + info.ref + "}"
		}
		if info.reason != "" || info.owner == nil || info.owner.path != dep.VersionOwner {
			place.elsewhere = true
			places = append(places, place)
			continue
		}
		raw := string(owner.data[info.node.start:info.node.end])
		if strings.TrimSpace(raw) != info.effective {
			place.err = fmt.Errorf("<%s> holds more than the version; edit it by hand", info.node.name)
		}
		at := info.node.start + strings.Index(raw, info.effective)
		place.span = span{at, at + len(info.effective)}
		places = append(places, place)
	}
	return owner.data, places, nil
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

func catalogPlace(read func(string) ([]byte, error), dep ecosystem.Dependency) ([]byte, []versionPlace, error) {
	c, err := loadCatalogReading("", dep.VersionOwner, read)
	if err != nil {
		return nil, nil, err
	}
	name := dep.Name
	if dep.VersionRef != "" {
		name = dep.VersionRef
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
	return c.doc.Data, []versionPlace{{span: span{v.start, v.end}, name: name, spec: dep.Spec, shared: true}}, nil
}

func propertyPlace(read func(string) ([]byte, error), dep ecosystem.Dependency) ([]byte, []versionPlace, error) {
	name, ok := strings.CutPrefix(specRef(dep.Spec), "var:")
	if !ok {
		return nil, nil, fmt.Errorf("%q names no property", dep.Spec)
	}
	data, err := read(dep.VersionOwner)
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
	return data, []versionPlace{{span: span{e.start, e.end}, name: name, spec: dep.Spec, shared: true}}, nil
}

func scriptPlaces(read func(string) ([]byte, error), dep ecosystem.Dependency) ([]byte, []versionPlace, error) {
	data, err := read(dep.VersionOwner)
	if err != nil {
		return nil, nil, err
	}
	s := lexScript(dep.VersionOwner, data)
	var places []versionPlace
	if dep.Spec == dep.EffectiveSpec {
		// The literal sits in the declaration itself.
		for _, d := range s.decls() {
			if d.accessor == "" && d.name == dep.Name && d.kind == dep.Kind && d.ver.literal {
				places = append(places, versionPlace{span: span{d.ver.start, d.ver.end}, name: dep.Name, spec: d.ver.text})
			}
		}
	} else if name, ok := strings.CutPrefix(specRef(dep.Spec), "var:"); ok {
		// Every declaration using the variable shares its one definition.
		if d, ok := s.defs()[name]; ok && !d.delegated && !s.toks[d.tok].interp {
			t := s.toks[d.tok]
			places = append(places, versionPlace{span: span{t.cstart, t.cend}, name: name, spec: dep.Spec, shared: true})
		}
	}
	return data, places, nil
}
