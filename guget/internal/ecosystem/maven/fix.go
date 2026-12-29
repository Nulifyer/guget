package maven

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// Fixes: neither Maven nor Gradle moves one package in a lockfile to a
// version of guget's choosing. A parent moves through its own update, and
// the build's own files override the rest: Maven's dependencyManagement,
// which wins over every transitive version, and a Gradle dependency
// constraint, which takes part in conflict resolution.
func (a *Adapter) Fixes() []ecosystem.FixKind {
	return []ecosystem.FixKind{ecosystem.FixBumpParent, ecosystem.FixOverride}
}

// OverrideBelow: a managed version wins over every transitive one in Maven,
// but Gradle resolves a constraint and a requirement to the higher version.
func (a *Adapter) OverrideBelow(project ecosystem.Project) ecosystem.LowOverride {
	if project.Tool == "gradle" {
		return ecosystem.LowOverrideIgnored
	}
	return ecosystem.LowOverrideWins
}

var _ ecosystem.HighestTaker = (*Adapter)(nil)

// IsOverride reports whether a Gradle declaration is a constraint.
func (a *Adapter) IsOverride(project ecosystem.Project, dep int) bool {
	if project.Tool != "gradle" {
		return false
	}
	own, given := a.gradleUses(project, dep)
	return slices.Contains(append(own, given...), true)
}

// Takes reports whether the Gradle project other resolves with a declaration of
// project: its own, or one of a root script's subprojects or allprojects block.
func (a *Adapter) Takes(project ecosystem.Project, dep int, other ecosystem.Project) bool {
	if project.Tool != "gradle" || other.Tool != "gradle" {
		return false
	}
	own, given := a.gradleUses(project, dep)
	if other.Manifest == project.Manifest {
		return len(own) > 0 || len(given) == 0
	}
	from, to := a.gradleTarget(project), a.gradleTarget(other)
	return len(given) > 0 && from.dir == to.dir && to.path != ":"
}

// gradleUses are the declarations project.Dependencies[dep] can be, each true
// for a constraint: own those of the project itself, given those of a root
// script's blocks for the subprojects.
func (a *Adapter) gradleUses(project ecosystem.Project, dep int) (own, given []bool) {
	ref, d := a.gradleTarget(project), project.Dependencies[dep]
	in := a.gradleInputsOf(ref.dir)[ref.path]
	if in == nil {
		return nil, nil
	}
	same := func(c ecosystem.Dependency) bool {
		return c.Name == d.Name && c.Kind == d.Kind && c.EffectiveSpec == d.EffectiveSpec
	}
	for i, c := range in.deps {
		if same(c) {
			own = append(own, in.constraints[i])
		}
	}
	if in.every != nil {
		for i, c := range in.every.deps {
			if same(c) {
				given = append(given, in.every.constraints[i])
			}
		}
	}
	return own, given
}

// BelowNeed: Gradle installs the higher version, unless the declaration is
// strict. Only the runtime classpath and the test ones, which extend it, are
// what the graph has.
func (a *Adapter) BelowNeed(project ecosystem.Project, dep int, kind, needed string) string {
	if !gradleRuntimeKind(kind, true) && kind != "testImplementation" && kind != "testRuntimeOnly" ||
		dep >= 0 && project.Dependencies[dep].Pinned {
		return ""
	}
	return "Gradle installs " + needed
}

// LockMove refuses. Maven keeps no lockfile; Gradle's dependency locks
// record what the build's own resolution picks, and --update-locks
// re-resolves a module rather than moving it to a chosen version.
func (a *Adapter) LockMove(project ecosystem.Project, _, _ string) ([]ecosystem.Command, error) {
	if project.Tool == "gradle" {
		return nil, ecosystem.UnsupportedFix("Gradle's lock records the build's own resolution; move the module with a dependency constraint")
	}
	return nil, ecosystem.UnsupportedFix("Maven keeps no lockfile; move the artifact with a dependencyManagement entry")
}

// Override pins name to version for the whole build of project: a
// <dependency> in the POM's <dependencyManagement> (rewriting the managed
// version the POM already declares, when it does), or a constraints
// block entry in a Gradle build script's dependencies, under the
// implementation configuration. The file is read as pending leaves it.
func (a *Adapter) Override(ctx context.Context, pending []edit.Change, project ecosystem.Project, name, version string) ([]edit.Change, error) {
	group, artifact, ok := isCoordinate(name)
	if !ok {
		return nil, fmt.Errorf("%q is not a package name; write it as group:artifact", name)
	}
	if !isPlainVersion(version) {
		return nil, fmt.Errorf("%q is not a version", version)
	}
	if project.Tool == "gradle" {
		return constrainGradle(pending, project, group, artifact, version)
	}
	for i, d := range project.Dependencies {
		if d.Name == name && d.Role == ecosystem.RoleManaged && d.Edit.Supported {
			u, err := a.UpdateVersion(ctx, pending, project, i, version)
			return u.Changes, err
		}
	}
	return manageInPOM(pending, project, group, artifact, version)
}

// manageInPOM appends a managed <dependency> to the POM's
// <dependencyManagement><dependencies>, creating the elements where
// Maven's model order puts them.
func manageInPOM(pending []edit.Change, project ecosystem.Project, group, artifact, version string) ([]edit.Change, error) {
	before, err := edit.ReadBefore(pending, project.Manifest)
	if err != nil {
		return nil, err
	}
	name := group + ":" + artifact
	set := newPomSet("")
	set.read = func(path string) ([]byte, error) { return edit.ReadAfter(pending, path) }
	p, err := set.load(project.Manifest)
	if err != nil {
		return nil, err
	}
	data := p.data
	nl := newline(data)
	unit := pomIndentUnit(data, p.root)
	dm := p.root.child("dependencyManagement")
	deps := dm.child("dependencies")
	for _, n := range deps.all("dependency") {
		if pomCoordinates(set, p, n) != name {
			continue
		}
		if !pomManages(project.Manifest, before, name) {
			// pending added it.
			if err := ecosystem.PendingAdded(project.Manifest, name, n.childText("version"), version); err != nil {
				return nil, err
			}
			return changes(project.Manifest, before, data)
		}
		return nil, fmt.Errorf("%s already manages %s; change its version there", project.Name, name)
	}
	switch {
	case deps != nil && len(deps.children) > 0:
		last := deps.children[len(deps.children)-1]
		indent := lineIndent(data, last.tagStart)
		if indent == "" {
			indent = lineIndent(data, deps.tagStart) + unit
		}
		at := last.tagEnd
		return changes(project.Manifest, before, splice(data, at, at, nl+indent+dependencyXML(group, artifact, version, "", indent, unit, nl)))
	case deps != nil:
		return nil, fmt.Errorf("%s's dependencyManagement has an empty <dependencies>; add the entry by hand", project.Name)
	case dm != nil:
		outer := lineIndent(data, dm.tagStart)
		indent := outer + unit
		block := nl + indent + "<dependencies>" + nl + indent + unit + dependencyXML(group, artifact, version, "", indent+unit, unit, nl) + nl + indent + "</dependencies>"
		if dm.start == dm.end && bytes.HasSuffix(data[:dm.tagEnd], []byte("/>")) {
			return changes(project.Manifest, before, splice(data, dm.tagStart, dm.tagEnd, "<dependencyManagement>"+block+nl+outer+"</dependencyManagement>"))
		}
		at := dm.start + len(bytes.TrimRight(data[dm.start:dm.end], " \t\r\n"))
		return changes(project.Manifest, before, splice(data, at, at, block+nl+outer))
	}
	indent := lineIndent(data, p.root.tagStart) + unit
	element := "<dependencyManagement>" + nl + indent + unit + "<dependencies>" + nl + indent + unit + unit +
		dependencyXML(group, artifact, version, "", indent+unit+unit, unit, nl) + nl + indent + unit + "</dependencies>" + nl + indent + "</dependencyManagement>"
	self := slices.Index(pomOrder, "dependencyManagement")
	for _, c := range p.root.children {
		if r := slices.Index(pomOrder, c.name); r > self {
			return changes(project.Manifest, before, splice(data, c.tagStart, c.tagStart, element+nl+indent))
		}
	}
	at := p.root.start + len(bytes.TrimRight(data[p.root.start:p.root.end], " \t\r\n"))
	return changes(project.Manifest, before, splice(data, at, at, nl+indent+element+nl+lineIndent(data, p.root.tagStart)))
}

// pomManages reports whether the <dependencyManagement> of the POM data has
// an entry of name.
func pomManages(path string, data []byte, name string) bool {
	set := newPomSet("")
	p, err := parsePOM(path, data)
	return err == nil && slices.ContainsFunc(p.root.child("dependencyManagement").child("dependencies").all("dependency"), func(n *xmlNode) bool {
		return pomCoordinates(set, p, n) == name
	})
}

// constrainGradle constrains group:artifact to version in the build script.
// A constraint the script already has on it is rewritten when it is a plain
// implementation or api one, and refused otherwise, so one module never has
// two. Without one it adds "constraints { implementation(...) }" to the
// dependencies block, in the script's language and quoting.
func constrainGradle(pending []edit.Change, project ecosystem.Project, group, artifact, version string) ([]edit.Change, error) {
	manifest := project.Manifest
	if !isBuild(filepath.Base(manifest)) {
		return nil, fmt.Errorf("%s has no build script to add a constraint to", project.Name)
	}
	before, err := edit.ReadBefore(pending, manifest)
	if err != nil {
		return nil, err
	}
	data, err := edit.ReadAfter(pending, manifest)
	if err != nil {
		return nil, err
	}
	s := lexScript(manifest, data)
	name := group + ":" + artifact
	now, was := s.constraintsOn(name), lexScript(manifest, before).constraintsOn(name)
	if len(now) == 0 {
		coord := name + ":" + version
		return changes(manifest, before, insertStatement(s, "constraints", func(style declStyle) string {
			return "constraints { " + declaration(s.kotlin, style, "implementation", coord, false) + " }"
		}))
	}
	if len(was) == 0 {
		// pending added it.
		if err := ecosystem.PendingAdded(manifest, name, now[0].ver.text, version); err != nil {
			return nil, err
		}
		return changes(manifest, before, data)
	}
	if len(was) != len(now) {
		return nil, fmt.Errorf("the edits not written yet change the constraints on %s in %s", name, filepath.Base(manifest))
	}
	after := data
	for i := len(now) - 1; i >= 0; i-- {
		d := now[i]
		if !d.ver.literal || d.strict || !isPlainVersion(d.ver.text) || d.kind != "implementation" && d.kind != "api" {
			return nil, fmt.Errorf("%s already constrains %s; change its version there", filepath.Base(manifest), name)
		}
		takes, err := ecosystem.PendingTakes(manifest, name, was[i].ver.text, d.ver.text, version)
		if err != nil {
			return nil, err
		}
		if takes {
			after = splice(after, d.ver.start, d.ver.end, version)
		}
	}
	return changes(manifest, before, after)
}

// constraintsOn are the constraints the script itself puts on name, in
// order: the ones decls reads, the ones that name their configuration in a
// string (add("implementation", "g:a:v"), "implementation"("g:a:v")), and,
// with no version guget can edit, any other mention of name in a
// constraints block. Those for other projects or the build script's own
// classpath are left out.
func (s *script) constraintsOn(name string) []gdecl {
	var out []gdecl
	read := 0 // the end of the last constraint read
	for i, t := range s.toks {
		if !s.underBlock(i, "constraints") || s.forOthers(i) || s.underBlock(i, "buildscript") {
			continue
		}
		if s.statementStart(i) && s.inBlock(i, "constraints") {
			d, ok := s.depAt(i)
			if !ok {
				d, ok = s.stringConfDep(i)
			}
			if ok {
				read = s.statementEnd(i)
				if d.name == name {
					out = append(out, d)
				}
				continue
			}
		}
		if t.kind == tStr && t.pos >= read {
			if d, ok := s.coordinate(t); ok && d.name == name {
				out = append(out, gdecl{name: name, ver: vsrc{text: d.ver.text}})
			}
		}
	}
	return out
}

// stringConfDep reads the dependency at token i whose configuration is a
// string: add("implementation", "g:a:v"), or Kotlin's
// "implementation"("g:a:v").
func (s *script) stringConfDep(i int) (gdecl, bool) {
	conf, j := i, i+1
	if s.isIdent(i, "add") && s.isPunct(j, "(") {
		conf = s.skipNL(j + 1)
		j = conf + 1
		if !s.isPunct(j, ",") {
			return gdecl{}, false
		}
	} else if !s.isPunct(j, "(") {
		return gdecl{}, false
	}
	j = s.skipNL(j + 1)
	if !s.isStr(conf) || !s.isStr(j) {
		return gdecl{}, false
	}
	d, ok := s.coordinate(s.toks[j])
	if !ok {
		return gdecl{}, false
	}
	if s.isPunct(j+1, "+") {
		d.ver = vsrc{text: d.ver.text, reason: "version comes from a build script expression"}
	}
	if d.ver.none {
		if ver, strict, ok := s.versionBlock(j); ok {
			d.ver, d.strict = ver, strict
		}
	}
	d.kind, d.at = s.toks[conf].text, i
	return d, true
}

// graphSources gives each node the Source Load gives a declaration of the
// same artifact, except the modules of the project's own Maven build,
// which resolve from the reactor and are never named to a repository.
func (a *Adapter) graphSources(project ecosystem.Project, g *ecosystem.Graph) {
	local := map[string]bool{}
	if project.Tool != "gradle" {
		local = reactorCoords(a.topAggregator(project.Manifest))
	}
	for i := range g.Nodes {
		name := g.Nodes[i].Name
		if local[name] || !strings.Contains(name, ":") {
			continue
		}
		group, _, _ := strings.Cut(name, ":")
		g.Nodes[i].Source = a.repoFor(group)
	}
}

// reactorCoords are the group:artifact coordinates of root and every
// module it aggregates, directly or through other aggregators.
func reactorCoords(root string) map[string]bool {
	set := newPomSet(filepath.Dir(root))
	out := map[string]bool{}
	seen := map[string]bool{}
	queue := []string{root}
	for len(queue) > 0 {
		path := queue[0]
		queue = queue[1:]
		if seen[path] {
			continue
		}
		seen[path] = true
		p, err := set.load(path)
		if err != nil {
			continue
		}
		if p.artifactID != "" {
			out[p.group()+":"+p.artifactID] = true
		}
		for _, m := range p.modules() {
			child := filepath.Join(filepath.Dir(path), filepath.FromSlash(m))
			if !strings.HasSuffix(strings.ToLower(child), ".xml") {
				child = filepath.Join(child, "pom.xml")
			}
			queue = append(queue, child)
		}
	}
	return out
}
