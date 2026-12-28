package maven

import (
	"bytes"
	"context"
	"fmt"
	"os"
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
// implementation configuration.
func (a *Adapter) Override(ctx context.Context, project ecosystem.Project, name, version string) ([]edit.Change, error) {
	group, artifact, ok := isCoordinate(name)
	if !ok {
		return nil, fmt.Errorf("%q is not a package name; write it as group:artifact", name)
	}
	if !isPlainVersion(version) {
		return nil, fmt.Errorf("%q is not a version", version)
	}
	if project.Tool == "gradle" {
		return a.constrainGradle(project, group, artifact, version)
	}
	for i, d := range project.Dependencies {
		if d.Name == name && d.Role == ecosystem.RoleManaged && d.Edit.Supported {
			u, err := a.UpdateVersion(ctx, nil, project, i, version)
			return u.Changes, err
		}
	}
	return manageInPOM(project, group, artifact, version)
}

// manageInPOM appends a managed <dependency> to the POM's
// <dependencyManagement><dependencies>, creating the elements where
// Maven's model order puts them.
func manageInPOM(project ecosystem.Project, group, artifact, version string) ([]edit.Change, error) {
	set := newPomSet("")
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
		if set.interpolate(p, n.childText("groupId"))+":"+set.interpolate(p, n.childText("artifactId")) == group+":"+artifact {
			return nil, fmt.Errorf("%s already manages %s:%s; change its version there", project.Name, group, artifact)
		}
	}
	switch {
	case deps != nil && len(deps.children) > 0:
		last := deps.children[len(deps.children)-1]
		indent := lineIndent(data, last.tagStart)
		if indent == "" {
			indent = lineIndent(data, deps.tagStart) + unit
		}
		at := last.tagEnd
		return changes(project.Manifest, data, splice(data, at, at, nl+indent+dependencyXML(group, artifact, version, "", indent, unit, nl)))
	case deps != nil:
		return nil, fmt.Errorf("%s's dependencyManagement has an empty <dependencies>; add the entry by hand", project.Name)
	case dm != nil:
		outer := lineIndent(data, dm.tagStart)
		indent := outer + unit
		block := nl + indent + "<dependencies>" + nl + indent + unit + dependencyXML(group, artifact, version, "", indent+unit, unit, nl) + nl + indent + "</dependencies>"
		if dm.start == dm.end && bytes.HasSuffix(data[:dm.tagEnd], []byte("/>")) {
			return changes(project.Manifest, data, splice(data, dm.tagStart, dm.tagEnd, "<dependencyManagement>"+block+nl+outer+"</dependencyManagement>"))
		}
		at := dm.start + len(bytes.TrimRight(data[dm.start:dm.end], " \t\r\n"))
		return changes(project.Manifest, data, splice(data, at, at, block+nl+outer))
	}
	indent := lineIndent(data, p.root.tagStart) + unit
	element := "<dependencyManagement>" + nl + indent + unit + "<dependencies>" + nl + indent + unit + unit +
		dependencyXML(group, artifact, version, "", indent+unit+unit, unit, nl) + nl + indent + unit + "</dependencies>" + nl + indent + "</dependencyManagement>"
	self := slices.Index(pomOrder, "dependencyManagement")
	for _, c := range p.root.children {
		if r := slices.Index(pomOrder, c.name); r > self {
			return changes(project.Manifest, data, splice(data, c.tagStart, c.tagStart, element+nl+indent))
		}
	}
	at := p.root.start + len(bytes.TrimRight(data[p.root.start:p.root.end], " \t\r\n"))
	return changes(project.Manifest, data, splice(data, at, at, nl+indent+element+nl+lineIndent(data, p.root.tagStart)))
}

// constrainGradle adds "constraints { implementation(...) }" to the build
// script's dependencies block, in the script's language and quoting.
func (a *Adapter) constrainGradle(project ecosystem.Project, group, artifact, version string) ([]edit.Change, error) {
	manifest := project.Manifest
	if !isBuild(filepath.Base(manifest)) {
		return nil, fmt.Errorf("%s has no build script to add a constraint to", project.Name)
	}
	data, err := os.ReadFile(manifest)
	if err != nil {
		return nil, err
	}
	s := lexScript(manifest, data)
	coord := group + ":" + artifact + ":" + version
	after := insertStatement(s, "constraints", func(style declStyle) string {
		return "constraints { " + declaration(s.kotlin, style, "implementation", coord, false) + " }"
	})
	return changes(manifest, data, after)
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
