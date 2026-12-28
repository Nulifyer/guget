package maven

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// AddDependency declares name at version in kind: a <dependency> in a POM's
// <dependencies>, or a declaration in a Gradle build script (and its
// version catalog when the build has one).
func (a *Adapter) AddDependency(_ context.Context, pending []edit.Change, project ecosystem.Project, name, version, kind string) ([]edit.Change, error) {
	group, artifact, ok := isCoordinate(name)
	if !ok {
		return nil, fmt.Errorf("%q is not a package name; write it as group:artifact", name)
	}
	if !isPlainVersion(version) {
		return nil, fmt.Errorf("%q is not a version", version)
	}
	kinds := a.addKinds(project)
	if kind == "" {
		kind = kinds[0]
	}
	if !slices.Contains(kinds, kind) {
		return nil, fmt.Errorf("can't add to %q in %s; choose one of %s", kind, project.Name, strings.Join(kinds, ", "))
	}
	if project.Tool == "gradle" {
		return a.addGradle(pending, project, group, artifact, version, kind)
	}
	return addPOM(pending, project, group, artifact, version, kind)
}

// RemoveDependency deletes the declaration project.Dependencies[index].
func (a *Adapter) RemoveDependency(_ context.Context, pending []edit.Change, project ecosystem.Project, index int) ([]edit.Change, error) {
	if index < 0 || index >= len(project.Dependencies) {
		return nil, fmt.Errorf("%s has no dependency %d", project.Manifest, index)
	}
	if project.Tool == "gradle" {
		changes, err := a.removeGradle(pending, project, index)
		if err == nil {
			a.noteRemoved(project.Manifest, project.Dependencies[index].Name)
		}
		return changes, err
	}
	return removePOM(pending, project, index)
}

// pomOrder is the order of <project>'s children as Maven writes a model;
// a new <dependencies> goes after those before it and before the rest.
var pomOrder = []string{
	"modelVersion", "parent", "groupId", "artifactId", "version", "packaging", "name", "description", "url",
	"inceptionYear", "organization", "licenses", "developers", "contributors", "mailingLists", "prerequisites",
	"modules", "scm", "issueManagement", "ciManagement", "distributionManagement", "properties",
	"dependencyManagement", "dependencies", "repositories", "pluginRepositories", "build", "reporting", "profiles",
}

// newline is the line ending data uses.
func newline(data []byte) string {
	if bytes.Contains(data, []byte("\r\n")) {
		return "\r\n"
	}
	return "\n"
}

// lineIndent is the whitespace between the start of the line holding pos
// and pos, or "" when anything else precedes pos on its line.
func lineIndent(data []byte, pos int) string {
	start := bytes.LastIndexByte(data[:pos], '\n') + 1
	ws := data[start:pos]
	if len(bytes.TrimLeft(ws, " \t")) != 0 {
		return ""
	}
	return string(ws)
}

// pomIndentUnit is the indentation one level of the POM adds: that of
// <project>'s first child on its own line, else two spaces.
func pomIndentUnit(data []byte, root *xmlNode) string {
	base := lineIndent(data, root.tagStart)
	for _, c := range root.children {
		if in := lineIndent(data, c.tagStart); len(in) > len(base) && strings.HasPrefix(in, base) {
			return in[len(base):]
		}
	}
	return "  "
}

// dependencyXML is a <dependency> element whose lines after the first are
// indented with indent, its children with indent+unit.
func dependencyXML(group, artifact, version, scope, indent, unit, nl string) string {
	var b strings.Builder
	b.WriteString("<dependency>")
	for _, e := range [][2]string{{"groupId", group}, {"artifactId", artifact}, {"version", version}, {"scope", scope}} {
		if e[1] == "" {
			continue
		}
		b.WriteString(nl + indent + unit + "<" + e[0] + ">" + xmlEscape(e[1]) + "</" + e[0] + ">")
	}
	b.WriteString(nl + indent + "</dependency>")
	return b.String()
}

func xmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// addPOM appends a <dependency> to the POM's <dependencies>, creating the
// element where Maven's model order puts it when there is none, in the
// POM's own indentation and line endings. The scope is written only when
// it is not compile, as Maven's default.
func addPOM(pending []edit.Change, project ecosystem.Project, group, artifact, version, scope string) ([]edit.Change, error) {
	before, err := edit.ReadBefore(pending, project.Manifest)
	if err != nil {
		return nil, err
	}
	set := newPomSet("")
	set.read = func(path string) ([]byte, error) { return edit.ReadAfter(pending, path) }
	p, err := set.load(project.Manifest)
	if err != nil {
		return nil, err
	}
	name := group + ":" + artifact
	deps := p.root.child("dependencies")
	added := ""
	for _, n := range deps.all("dependency") {
		if pomCoordinates(set, p, n) == name {
			declared := pomScope(n)
			if declared == scope && !pomDeclares(project.Manifest, before, name) {
				added = cmp.Or(n.childText("version"), "the managed version")
				continue
			}
			return nil, fmt.Errorf("%s already declares %s (scope %s); change it there instead", project.Name, name, declared)
		}
	}
	if scope == "compile" {
		scope = ""
	}
	// A version the POM or its parents in the workspace already manage at
	// exactly this value is left out, as mvn dependency:add -Dalign=true
	// does, so the managed entry keeps owning it.
	if info, _ := set.managedVersion(p, pomDecl{group: group, artifact: artifact, kind: "compile"}); info.effective == version {
		version = ""
	}
	data := p.data
	if added != "" {
		if err := ecosystem.PendingAdded(project.Manifest, name, added, cmp.Or(version, "the managed version")); err != nil {
			return nil, err
		}
		return changes(project.Manifest, before, data)
	}
	nl := newline(data)
	unit := pomIndentUnit(data, p.root)
	var at int
	var insert string
	switch {
	case deps != nil && len(deps.children) > 0:
		last := deps.children[len(deps.children)-1]
		indent := lineIndent(data, last.tagStart)
		if indent == "" {
			indent = lineIndent(data, deps.tagStart) + unit
		}
		inner := unit
		if last.name == "dependency" && len(last.children) > 0 {
			if in := lineIndent(data, last.children[0].tagStart); len(in) > len(indent) && strings.HasPrefix(in, indent) {
				inner = in[len(indent):]
			}
		}
		at = last.tagEnd
		insert = nl + indent + dependencyXML(group, artifact, version, scope, indent, inner, nl)
	case deps != nil:
		outer := lineIndent(data, deps.tagStart)
		indent := outer + unit
		block := nl + indent + dependencyXML(group, artifact, version, scope, indent, unit, nl)
		if deps.start == deps.end && bytes.HasSuffix(data[:deps.tagEnd], []byte("/>")) {
			// <dependencies/>
			after := splice(data, deps.tagStart, deps.tagEnd, "<dependencies>"+block+nl+outer+"</dependencies>")
			return changes(project.Manifest, before, after)
		}
		content := data[deps.start:deps.end]
		at = deps.start + len(bytes.TrimRight(content, " \t\r\n"))
		insert = block
		if !bytes.Contains(data[at:deps.end], []byte("\n")) {
			insert += nl + outer
		}
	default:
		at, insert = newDependenciesElement(data, p.root, unit, nl, dependencyXML(group, artifact, version, scope, unit+unit, unit, nl))
	}
	return changes(project.Manifest, before, splice(data, at, at, insert))
}

// pomCoordinates is the groupId:artifactId of a <dependency> of p.
func pomCoordinates(set *pomSet, p *pomFile, n *xmlNode) string {
	return set.interpolate(p, n.childText("groupId")) + ":" + set.interpolate(p, n.childText("artifactId"))
}

// pomScope is a <dependency>'s scope, compile when it has none.
func pomScope(n *xmlNode) string { return cmp.Or(n.childText("scope"), "compile") }

// pomDeclares reports whether the <dependencies> of the POM data declare
// name.
func pomDeclares(path string, data []byte, name string) bool {
	set := newPomSet("")
	p, err := parsePOM(path, data)
	return err == nil && slices.ContainsFunc(dependencyNodes(p), func(n *xmlNode) bool { return pomCoordinates(set, p, n) == name })
}

// newDependenciesElement is where a new <dependencies> holding dep goes in
// a POM that has none, and the text to insert there: after the last child
// Maven's order puts before it, separated as that child is from the next.
func newDependenciesElement(data []byte, root *xmlNode, unit, nl, dep string) (int, string) {
	indent := lineIndent(data, root.tagStart) + unit
	element := "<dependencies>" + nl + indent + unit + dep + nl + indent + "</dependencies>"
	rank := func(name string) int {
		if i := slices.Index(pomOrder, name); i >= 0 {
			return i
		}
		return -1
	}
	self := rank("dependencies")
	var prev *xmlNode
	var next *xmlNode
	for i, c := range root.children {
		r := rank(c.name)
		if r >= 0 && r < self {
			prev = c
			next = nil
			if i+1 < len(root.children) {
				next = root.children[i+1]
			}
		}
	}
	if prev != nil {
		sep := nl
		end := root.end
		if next != nil {
			end = next.tagStart
		}
		if bytes.Count(data[prev.tagEnd:end], []byte("\n")) >= 2 {
			sep = nl + nl // the POM leaves a blank line between sections
		}
		return prev.tagEnd, sep + indent + element
	}
	for _, c := range root.children {
		if rank(c.name) > self {
			return c.tagStart, element + nl + indent
		}
	}
	content := data[root.start:root.end]
	at := root.start + len(bytes.TrimRight(content, " \t\r\n"))
	return at, nl + indent + element + nl + lineIndent(data, root.tagStart)
}

func changes(path string, before, after []byte) ([]edit.Change, error) {
	c, err := edit.NewChange(path, before, after)
	if err != nil {
		return nil, err
	}
	return []edit.Change{c}, nil
}

// removeLines deletes data[start:end) and, when nothing else shares their
// lines, the indentation before and the line ending after.
func removeLines(data []byte, start, end int) []byte {
	lineStart := bytes.LastIndexByte(data[:start], '\n') + 1
	if len(bytes.TrimLeft(data[lineStart:start], " \t")) != 0 {
		return splice(data, start, end, "")
	}
	rest := end
	for rest < len(data) && (data[rest] == ' ' || data[rest] == '\t' || data[rest] == '\r') {
		rest++
	}
	switch {
	case rest == len(data):
		return splice(data, lineStart, rest, "")
	case data[rest] == '\n':
		return splice(data, lineStart, rest+1, "")
	}
	return splice(data, start, end, "")
}

// removePOM deletes a <dependency> from the POM's <dependencies>, and the
// version property it used when it was the property's last use in a POM no
// other POM inherits from. Parents, dependencyManagement entries, BOM
// imports, and build plugins are refused: removing them changes other
// declarations.
func removePOM(pending []edit.Change, project ecosystem.Project, index int) ([]edit.Change, error) {
	dep := project.Dependencies[index]
	switch dep.Kind {
	case "parent":
		return nil, errors.New("the parent POM is not a dependency; change <parent> by hand")
	case "managed":
		return nil, errors.New("this is a dependencyManagement entry, which sets the version for other declarations here and in modules that inherit it; edit it by hand")
	case "import":
		return nil, errors.New("this BOM import sets the versions of every dependency it manages; remove it by hand if no declaration relies on it")
	case "plugin", "extension":
		return nil, errors.New("guget does not remove build plugins or extensions; edit <build> by hand")
	}
	// alike are the declarations dep can be: those of its coordinates and
	// scope.
	alike := func(read func([]edit.Change, string) ([]byte, error)) (p *pomFile, nodes []*xmlNode, texts []string, err error) {
		set := newPomSet("")
		set.read = func(path string) ([]byte, error) { return read(pending, path) }
		if p, err = set.load(project.Manifest); err != nil {
			return nil, nil, nil, err
		}
		for _, n := range dependencyNodes(p) {
			if pomCoordinates(set, p, n) == dep.Name && pomScope(n) == dep.Kind {
				nodes = append(nodes, n)
				texts = append(texts, string(p.data[n.tagStart:n.tagEnd]))
			}
		}
		return p, nodes, texts, nil
	}
	p, nodes, was, err := alike(edit.ReadBefore)
	if err != nil {
		return nil, err
	}
	ordinal := 0
	for _, d := range project.Dependencies[:index] {
		if d.Name == dep.Name && d.Kind == dep.Kind && d.Spec == dep.Spec {
			ordinal++
		}
	}
	at := -1
	for i, n := range nodes {
		if n.childText("version") != dep.Spec {
			continue
		}
		if ordinal == 0 {
			at = i
			break
		}
		ordinal--
	}
	if at < 0 {
		return nil, fmt.Errorf("%s: no <dependency> on %s found; it changed since it was read", project.Manifest, dep.Name)
	}
	before := p.data
	if len(pending) > 0 {
		var now []string
		if p, nodes, now, err = alike(edit.ReadAfter); err != nil {
			return nil, err
		}
		gone := false
		if at, gone, err = ecosystem.PendingAt(was, now, at); err != nil {
			return nil, fmt.Errorf("%s: %s: %w", project.Manifest, dep.Name, err)
		}
		if gone {
			return changes(project.Manifest, before, p.data)
		}
	}
	target := nodes[at]
	after := removeLines(p.data, target.tagStart, target.tagEnd)
	if dep.Via == ecosystem.ViaProperty && dep.VersionRef != "" && dep.VersionOwner == project.Manifest {
		after = dropUnusedProperty(project.Manifest, after, dep.VersionRef)
	}
	return changes(project.Manifest, before, after)
}

// dropUnusedProperty removes property name from the POM's <properties>
// when nothing in the POM refers to it any more and no module can inherit
// it (the POM is not packaged as pom).
func dropUnusedProperty(path string, data []byte, name string) []byte {
	if bytes.Contains(data, []byte("${"+name+"}")) {
		return data
	}
	p, err := parsePOM(path, data)
	if err != nil || p.root.childText("packaging") == "pom" {
		return data
	}
	node := p.props[name]
	if node == nil {
		return data
	}
	return removeLines(data, node.tagStart, node.tagEnd)
}
