package npm

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
	"github.com/nulifyer/guget/internal/edit"
)

// AddDependency plans declaring name in the kind section of project's
// package.json, as `<tool> add name` writes it when the registry's latest
// version is version:
//
//   - The spec is the tool's save prefix and the version ("^1.2.3", or
//     "1.2.3" when the tool saves exact versions; see savePrefix). Yarn 2+
//     writes "*" for a peer dependency. pnpm keeps the spec a package
//     already has when it moves it to another section.
//   - pnpm and bun use a catalog entry instead ("catalog:") when the
//     workspace's catalog lists name with a range that allows version.
//     pnpm with catalogMode prefer or strict adds a missing entry to the
//     catalog (saveCatalogName, or the default catalog) and refers to it.
//   - The entry goes where the tool's sort puts it in the section, which
//     every tool keeps sorted: npm sorts with localeCompare, the others by
//     code point. A new section goes at the end of the file.
//   - A package lives in the sections the tool allows together. npm and
//     pnpm move it out of the sections the new one replaces; bun keeps one
//     section per package and cannot move one to dependencies; yarn refuses
//     to add a package declared in a conflicting section until it is
//     removed there. pnpm writes a peer
//     dependency to devDependencies as well, and npm updates a devDependency
//     that duplicates a new peer.
//
// It refuses when name is already declared in kind: changing its version is
// UpdateVersion's job.
func (a *Adapter) AddDependency(_ context.Context, pending []edit.Change, project ecosystem.Project, name, version, kind string) ([]edit.Change, error) {
	if !slices.Contains(dependencySections, kind) {
		return nil, fmt.Errorf("package.json has no %q section; use one of %s", kind, strings.Join(dependencySections, ", "))
	}
	if err := validatePackageName(name); err != nil {
		return nil, err
	}
	if _, err := npmsemver.Parse(version); err != nil {
		return nil, fmt.Errorf("%q is not a version: %w", version, err)
	}
	before, err := edit.ReadBefore(pending, project.Manifest)
	if err != nil {
		return nil, err
	}
	data, err := edit.ReadAfter(pending, project.Manifest)
	if err != nil {
		return nil, err
	}
	m, err := parseManifest(project.Manifest, data)
	if err != nil {
		return nil, err
	}
	disk := m
	if len(pending) > 0 {
		if disk, err = parseManifest(project.Manifest, before); err != nil {
			return nil, err
		}
	}
	declared := func(section string) bool {
		_, ok := m.sections[section][name]
		return ok
	}
	if _, onDisk := disk.sections[kind][name]; declared(kind) && onDisk {
		return nil, fmt.Errorf("%s already declares %s in %s; change its version instead", filepath.Base(project.Manifest), name, kind)
	}
	flavor := a.client.projectFlavor(project)
	prefix := a.client.savePrefix(project)
	spec := prefix + version
	if flavor == flavorYarnBerry && kind == "peerDependencies" {
		spec = "*"
	}
	// pnpm add, given a bare name it already declares, keeps that spec
	// when it moves the package to another section.
	kept := ""
	if flavor == flavorPnpm && !declared(kind) {
		for _, s := range dependencySections {
			if declared(s) {
				kept = m.sections[s][name]
				break
			}
		}
	}
	var extra []edit.Change
	if kept != "" {
		spec = kept
	} else if kind != "peerDependencies" {
		var catalogSpec string
		catalogSpec, extra, err = a.catalogForAdd(pending, project, flavor, name, version, prefix)
		if err != nil {
			return nil, err
		}
		if catalogSpec != "" {
			spec = catalogSpec
		}
	}

	if declared(kind) {
		// pending added it: with the same spec, nothing is left to write.
		if err := ecosystem.PendingAdded(project.Manifest, kind+"."+name, m.sections[kind][name], spec); err != nil {
			return nil, err
		}
		change, err := edit.NewChange(project.Manifest, before, data)
		return []edit.Change{change}, err
	}
	write, remove, err := placement(flavor, kind, name, declared)
	if err != nil {
		return nil, err
	}

	after := data
	st := detectJSONStyle(data)
	for _, section := range remove {
		if after, err = deleteDeclaration(after, section, name, flavor); err != nil {
			return nil, fmt.Errorf("%s: %w", project.Manifest, err)
		}
	}
	for _, section := range write {
		if after, err = writeDeclaration(after, section, name, spec, flavor, st); err != nil {
			return nil, fmt.Errorf("%s: %w", project.Manifest, err)
		}
	}
	change, err := edit.NewChange(project.Manifest, before, after)
	if err != nil {
		return nil, err
	}
	return append([]edit.Change{change}, extra...), nil
}

var _ ecosystem.SectionMover = (*Adapter)(nil)

// Moved implements ecosystem.SectionMover.
func (a *Adapter) Moved(change edit.Change, name string) bool {
	before, err := parseManifest(change.Path, change.Before)
	if err != nil {
		return false
	}
	after, err := parseManifest(change.Path, change.After)
	return err == nil && slices.ContainsFunc(dependencySections, func(section string) bool {
		_, had := before.sections[section][name]
		_, has := after.sections[section][name]
		return had && !has
	})
}

// placement decides, for adding name to kind, which sections get the new
// spec and which lose their declaration of name, following the tool:
//
//   - npm (arborist's add-rm-pkg-deps, as `npm install --save-prod`,
//     --save-dev, --save-optional, --save-peer): a dependency leaves
//     devDependencies, peerDependencies, and optionalDependencies; a
//     devDependency leaves dependencies; an optional dependency leaves
//     dependencies and peerDependencies; a peer leaves dependencies and
//     optionalDependencies, and an existing devDependency of the same name
//     takes the peer's spec.
//   - pnpm (`pnpm add --save-prod`, -D, -O, --save-peer): dependencies,
//     devDependencies, and optionalDependencies exclude each other; a peer
//     is also written to devDependencies.
//   - bun: a package keeps one section. bun add has no flag for
//     dependencies, so moving a package there is refused.
//   - yarn 1: refuses while name is in any other section.
//   - yarn 2+: refuses the combinations `yarn add` refuses; an optional
//     dependency replaces a regular one.
func placement(flavor, kind, name string, declared func(string) bool) (write, remove []string, err error) {
	const (
		dep  = "dependencies"
		dev  = "devDependencies"
		peer = "peerDependencies"
		opt  = "optionalDependencies"
	)
	present := func(sections ...string) []string {
		var out []string
		for _, s := range sections {
			if declared(s) {
				out = append(out, s)
			}
		}
		return out
	}
	refuse := func(section, hint string) error {
		return fmt.Errorf("%s is already in %s; %s", name, section, hint)
	}
	write = []string{kind}
	switch flavor {
	case flavorPnpm:
		others := []string{dep, dev, opt}
		if kind == peer {
			// pnpm writes devDependencies first: when both sections are
			// new, devDependencies comes before peerDependencies.
			write = []string{dev, peer}
			others = []string{dep, opt}
		}
		for _, s := range present(others...) {
			if s != kind {
				remove = append(remove, s)
			}
		}
	case flavorBun:
		// bun add has no flag for dependencies: a bare add keeps the
		// package where it is.
		if found := present(dev, peer, opt); kind == dep && len(found) > 0 {
			return nil, nil, refuse(found[0], "bun add keeps it there; remove it from "+found[0]+" first")
		}
		for _, s := range present(dependencySections...) {
			if s != kind {
				remove = append(remove, s)
			}
		}
	case flavorYarn:
		if found := present(dependencySections...); len(found) > 0 {
			return nil, nil, refuse(found[0], "yarn 1 does not move a package between sections; remove it from "+found[0]+" first")
		}
	case flavorYarnBerry:
		hint := "yarn refuses to add it to " + kind + "; remove it from there first"
		switch kind {
		case dev, peer:
			if declared(dep) {
				return nil, nil, refuse(dep, hint)
			}
		case dep:
			for _, s := range []string{peer, dev, opt} {
				if declared(s) {
					return nil, nil, refuse(s, hint)
				}
			}
		case opt:
			for _, s := range []string{dev, peer} {
				if declared(s) {
					return nil, nil, refuse(s, hint)
				}
			}
			remove = present(dep)
		}
	default: // npm, deno
		switch kind {
		case dep:
			remove = present(dev, peer, opt)
		case dev:
			remove = present(dep)
		case opt:
			remove = present(peer, dep)
		case peer:
			remove = present(dep, opt)
			if declared(dev) {
				write = append(write, dev)
			}
		}
	}
	return write, remove, nil
}

// deleteDeclaration removes name from section. A section left empty is
// removed too, except by yarn 1, which leaves {}.
func deleteDeclaration(data []byte, section, name, flavor string) ([]byte, error) {
	obj, ok := jsonObjectAt(data, section)
	if !ok {
		return nil, fmt.Errorf("no %s object", section)
	}
	i := obj.member(name)
	if i < 0 {
		return nil, fmt.Errorf("%s has no %s", section, name)
	}
	data = jsonDeleteMember(data, obj, i)
	if len(obj.members) == 1 && flavor != flavorYarn {
		root, err := jsonRoot(data)
		if err != nil {
			return nil, err
		}
		data = jsonDeleteMember(data, root, root.member(section))
	}
	return data, nil
}

// writeDeclaration sets name to spec in section: in place when it is
// there, otherwise at its sorted position, creating the section at the end
// of the file when there is none.
func writeDeclaration(data []byte, section, name, spec, flavor string, st jsonStyle) ([]byte, error) {
	root, err := jsonRoot(data)
	if err != nil {
		return nil, err
	}
	value := jsonQuote(spec)
	i := root.member(section)
	if i < 0 {
		return jsonInsertMember(data, root, section, jsonNewObject(memberIndent(data, root, st), name, value, st), nil, st), nil
	}
	obj, err := parseJSONObject(data, root.members[i].valueStart)
	if err != nil {
		return nil, fmt.Errorf("%s is not an object", section)
	}
	if j := obj.member(name); j >= 0 {
		return splice(data, obj.members[j].valueStart, obj.members[j].valueEnd, value), nil
	}
	less := dependencyOrder(flavor)
	return jsonInsertMember(data, obj, name, value, func(existing string) bool { return less(name, existing) }, st), nil
}

// dependencyOrder is how the tool sorts a dependency section when it
// writes one: npm with String.localeCompare in English, the others by code
// point.
func dependencyOrder(flavor string) func(a, b string) bool {
	switch flavor {
	case flavorNPM, "deno", "":
		return func(a, b string) bool { return localeCompare(a, b) < 0 }
	}
	return func(a, b string) bool { return a < b }
}

// validatePackageName rejects what no registry accepts as a package name.
func validatePackageName(name string) error {
	bad := func(why string) error { return fmt.Errorf("%q is not an npm package name: %s", name, why) }
	switch {
	case name == "":
		return bad("it is empty")
	case len(name) > 214:
		return bad("it is longer than 214 characters")
	case strings.TrimSpace(name) != name || strings.ContainsAny(name, " \t\r\n"):
		return bad("it contains spaces")
	case strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_"):
		return bad("it starts with . or _")
	case strings.HasPrefix(name, "@"):
		scope, pkg, ok := strings.Cut(name[1:], "/")
		if !ok || scope == "" || pkg == "" || strings.Contains(pkg, "/") {
			return bad("a scoped name is @scope/name")
		}
	case strings.Contains(name, "/"):
		return bad("only a scoped name contains /")
	}
	return nil
}

// RemoveDependency plans deleting project.Dependencies[index] from its
// section of package.json, as `<tool> remove` does for that section:
//
//   - A section left empty is removed, except by yarn 1, which keeps {}.
//   - yarn 2+ also drops the package's peerDependenciesMeta entry when
//     removing a peer. npm drops it only in memory: it saves the
//     dependency sections alone, so the entry stays in the file.
//   - A catalog entry stays, as pnpm, bun, and yarn keep it. When pnpm's
//     catalogPrune (or cleanupUnusedCatalogs) is on, the entry is removed
//     too unless another declaration or override in the workspace still
//     refers to it.
//
// Other declarations of the same package in other sections stay. It
// refuses when an npm override still refers to the dependency as $name.
func (a *Adapter) RemoveDependency(_ context.Context, pending []edit.Change, project ecosystem.Project, index int) ([]edit.Change, error) {
	if index < 0 || index >= len(project.Dependencies) {
		return nil, fmt.Errorf("%s has no dependency %d", project.Manifest, index)
	}
	dep := project.Dependencies[index]
	before, err := edit.ReadBefore(pending, project.Manifest)
	if err != nil {
		return nil, err
	}
	obj, ok := jsonObjectAt(before, dep.Kind)
	i := -1
	if ok {
		i = obj.member(dep.Name)
	}
	if i < 0 {
		return nil, fmt.Errorf("%s no longer declares %s in %s", project.Manifest, dep.Name, dep.Kind)
	}
	if current := jsonText(before[obj.members[i].valueStart:obj.members[i].valueEnd]); current != dep.Spec {
		return nil, fmt.Errorf("%s.%s changed since it was read (found %q, expected %q)", dep.Kind, dep.Name, current, dep.Spec)
	}
	data, err := edit.ReadAfter(pending, project.Manifest)
	if err != nil {
		return nil, err
	}
	if section, ok := jsonObjectAt(data, dep.Kind); !ok || section.member(dep.Name) < 0 {
		// pending already removed it.
		change, err := edit.NewChange(project.Manifest, before, data)
		return []edit.Change{change}, err
	}
	flavor := a.client.projectFlavor(project)
	if flavor == flavorNPM && overrideRefersTo(data, dep.Name) {
		return nil, fmt.Errorf("the overrides in %s refer to %s as $%s; npm cannot install once it is gone, so remove that override first", filepath.Base(project.Manifest), dep.Name, dep.Name)
	}
	after, err := deleteDeclaration(data, dep.Kind, dep.Name, flavor)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", project.Manifest, err)
	}
	if dep.Kind == "peerDependencies" && flavor == flavorYarnBerry {
		if meta, ok := jsonObjectAt(after, "peerDependenciesMeta"); ok {
			if j := meta.member(dep.Name); j >= 0 {
				if after, err = deleteDeclaration(after, "peerDependenciesMeta", dep.Name, flavor); err != nil {
					return nil, err
				}
			}
		}
	}
	change, err := edit.NewChange(project.Manifest, before, after)
	if err != nil {
		return nil, err
	}
	changes := []edit.Change{change}
	if dep.Via == ecosystem.ViaCatalog && flavor == flavorPnpm {
		prune, err := pruneCatalogEntry(pending, project, dep)
		if err != nil {
			return nil, err
		}
		changes = append(changes, prune...)
	}
	return changes, nil
}

// overrideRefersTo reports whether package.json's overrides use "$name",
// npm's reference to the root's own spec for name.
func overrideRefersTo(data []byte, name string) bool {
	body := jsonAt(data, []string{"overrides"})
	return body != nil && bytes.Contains(body, []byte(jsonQuote("$"+name)))
}
