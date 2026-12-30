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
	return slices.ContainsFunc(a.gradleUses(project, dep), func(u gradleUse) bool { return u.constraint })
}

// Takes reports whether the Gradle project other resolves with a declaration of
// project: its own, or one of a root script's blocks for other projects. The
// root also stands for the projects without a build script, and for those that
// guget cannot tell.
func (a *Adapter) Takes(project ecosystem.Project, dep int, other ecosystem.Project) bool {
	if project.Tool != "gradle" || other.Tool != "gradle" {
		return false
	}
	uses := a.gradleUses(project, dep)
	from, to := a.gradleTarget(project), a.gradleTarget(other)
	if other.Manifest == project.Manifest {
		return len(uses) == 0 || slices.ContainsFunc(uses, func(u gradleUse) bool {
			return u.reach.unread != "" || u.reach.takes(":") || len(a.bareTakers(from.dir, u.reach)) > 0
		})
	}
	return from.dir == to.dir && slices.ContainsFunc(uses, func(u gradleUse) bool { return u.reach.takes(to.path) })
}

// gradleUse is one declaration that a dependency of a project can be.
type gradleUse struct {
	conf                 string
	constraint, enforced bool
	// reach is the projects it is for, where the project's own path is ":".
	reach gradleReach
}

// gradleUses are the declarations project.Dependencies[dep] can be: those of
// the project itself, and those of a root script's blocks for others.
func (a *Adapter) gradleUses(project ecosystem.Project, dep int) (uses []gradleUse) {
	if project.Tool != "gradle" {
		return nil
	}
	ref, d := a.gradleTarget(project), project.Dependencies[dep]
	in := a.gradleInputsOf(ref.dir)[ref.path]
	if in == nil {
		return nil
	}
	same := func(c ecosystem.Dependency) bool { return sameDeclaration(c, d, d.EffectiveSpec) }
	for i, c := range in.deps[:in.own] {
		if same(c) {
			use := gradleUse{conf: d.Kind, constraint: in.constraints[i], reach: gradleReach{root: true}}
			if p, ok := in.platforms[i]; ok {
				use.conf, use.enforced = p.conf, p.enforced
			}
			uses = append(uses, use)
		}
	}
	for _, g := range in.given {
		if slices.ContainsFunc(g.deps, same) {
			reach := g.reach
			reach.root = false // it is among in.deps
			uses = append(uses, gradleUse{g.d.conf, g.constraint, g.d.enforced, reach})
		}
	}
	return uses
}

// sameDeclaration reports whether a can be b, of which the script says spec.
func sameDeclaration(a, b ecosystem.Dependency, spec string) bool {
	return a.Name == b.Name && a.Kind == b.Kind && a.EffectiveSpec == spec && a.VersionOwner == b.VersionOwner
}

// bareTakers are the paths of the projects without a build script, in the build
// at dir, that reach names.
func (a *Adapter) bareTakers(dir string, reach gradleReach) (paths []string) {
	for path, in := range a.gradleInputsOf(dir) {
		if in.bare && reach.takes(path) {
			paths = append(paths, path)
		}
	}
	slices.Sort(paths)
	return paths
}

// BelowNeed: Gradle installs the higher version, unless the declaration is
// strict. The buildscript's classpath is not in the project's graphs.
func (a *Adapter) BelowNeed(project ecosystem.Project, dep int, kind, needed string) string {
	if project.Tool != "gradle" || kind == "plugin" || kind == "classpath" || kind == managedKind || dep >= 0 && project.Dependencies[dep].Pinned {
		return ""
	}
	if kind == "platform" && dep >= 0 {
		// An enforced platform is strict.
		if uses := a.gradleUses(project, dep); len(uses) > 0 && !slices.ContainsFunc(uses, func(u gradleUse) bool { return !u.enforced }) {
			return ""
		}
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
		if !s.underBlock(i, "constraints") || !s.reach(i).root || s.underBlock(i, "buildscript") {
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
