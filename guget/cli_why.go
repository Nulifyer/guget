package main

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/remediation"
)

// whyPathLimit is how many paths why shows for one project.
const whyPathLimit = 10

func init() {
	registerCLIVerb(cliVerbSpec{
		Name: "why", Order: 25, Group: verbGroupInspect, Summary: "show why a package is installed: the paths from direct packages to it",
		Description: "Show the paths from each project's direct packages to PACKAGE, one row per path, shortest first: the package the project declares, then each package that requires the next, ending at PACKAGE. A direct package is a path of one.\nAn unreferenced package is not an error: the result is empty and a warning says so.",
		Positionals: []cliPositionalSpec{{Name: "PACKAGE"}},
		Flags:       joinFlags(workspaceFlags(), []cliFlagSpec{flagEcosystem}, outputFlags(), []cliFlagSpec{timeoutFlag("")}, tailFlags()),
		Topics: []helpTopic{{"Where paths come from", "Paths come from each project's resolved dependency graph, the one T shows in the TUI: the lockfile's or restore's, or, when that is missing or out of date, one guget resolves itself (approximate in JSON; a warning says so). A project whose graph cannot be read is named in a warning saying why.\n" +
			"A NuGet project with several target frameworks names the frameworks of a path when the frameworks' paths differ.\n" +
			fmt.Sprintf("At most %d paths are shown for each project; a warning says when there are more.", whyPathLimit)}},
		Exits: []helpRow{{Term: "7", Text: "some project's graph could not be read, or is out of date or incomplete"}},
		Row:   func(*cliInvocation) any { return whyRow{} },
		Run:   (*cliRuntime).runWhy,
	})
}

// whyStep is one package on a path.
type whyStep struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// whyRow is one way PACKAGE reaches one project.
type whyRow struct {
	Ecosystem   string `json:"ecosystem"`
	Project     string `json:"project"`
	ProjectPath string `json:"projectPath"`
	Package     string `json:"package"`
	// Version is the resolved version of PACKAGE at the end of the path, or
	// null when unknown.
	Version *string `json:"version"`
	// TargetFramework names the NuGet target frameworks the path is in,
	// comma-separated, when a project's frameworks have different paths;
	// null when the path is in every framework, and for other ecosystems.
	TargetFramework *string `json:"targetFramework"`
	Direct          bool    `json:"direct"`
	// Path is root first: the direct package, then each package requiring
	// the next, ending at PACKAGE. Null when the graph's origin cannot say
	// who requires whom.
	Path []whyStep `json:"path"`
	// Chain is Path as text, "a 1.0 > b 2.0"; null with Path.
	Chain *string `json:"chain"`
	// From is where the path came from: a lockfile (project.assets.json
	// for NuGet), or what Guget built the graph from ("go.mod files",
	// "POM files", "build.gradle and POM files").
	From *string `json:"from"`
	// Approximate is true when Guget resolved the graph the path comes
	// from itself: the project's lockfile is missing or out of date, or
	// the project is not restored.
	Approximate bool `json:"approximate"`
}

type whyDocument struct {
	cliDocHeader
	Workspace string   `json:"workspace"`
	Package   string   `json:"package"`
	Paths     []whyRow `json:"paths"`
	Warnings  []string `json:"warnings"`
}

var whyColumns = []cliColumn{{"PROJECT", "project"}, {"VERSION", "version"}, {"PATH", "chain"}}

func (r *cliRuntime) runWhy(ctx context.Context, inv *cliInvocation) ExitCode {
	packageID := inv.args.positionals[0]
	doc := &whyDocument{cliDocHeader: newDocHeader("why", "ok"), Package: packageID, Paths: []whyRow{}, Warnings: []string{}}
	inv.document = doc
	scope := newCLIEcosystemScope(inv.args)
	if code := inv.refuseWhenScopeOff(scope); code != ExitSuccess {
		return code
	}
	snapshot, code := r.loadCLIWorkspaceWith(ctx, inv, scope.wantsOthers(), func(root string) { doc.Workspace = root })
	if code != ExitSuccess {
		return code
	}
	warnings := scope.turnedOff()
	var unread []unreadGraph
	projects, loadWarnings := loadCLIEcoProjects(snapshot, scope, UpdateTargetCompatibleStable)
	unreadable := unreadManifests(snapshot, projects, loadWarnings)
	if len(unreadable) > 0 && len(projects) == 0 && (len(snapshot.ParsedProjects) == 0 || !scope.wants(ecosystem.NuGet)) {
		return r.failUnread(inv, &doc.Warnings, append(warnings, loadWarnings...), unreadable[0].warning)
	}
	if scope.wants(ecosystem.NuGet) {
		rows, nugetWarnings, nugetUnread := ecoWhyRows(ctx, r.loadCLINuGetProjects(snapshot, UpdateTargetCompatibleStable), packageID)
		doc.Paths = append(doc.Paths, rows...)
		warnings = append(warnings, nugetWarnings...)
		unread = append(unread, nugetUnread...)
		if ctx.Err() != nil {
			return ExitInterrupted
		}
	}
	warnings = append(warnings, loadWarnings...)
	ecoRows, ecoWarnings, ecoUnread := ecoWhyRows(ctx, projects, packageID)
	if ctx.Err() != nil {
		return ExitInterrupted
	}
	doc.Paths = append(doc.Paths, ecoRows...)
	warnings = append(warnings, ecoWarnings...)
	unread = append(unread, ecoUnread...)
	unreadWarnings, partial := unreadThatMatter(unread, doc.Paths)
	// A manifest Guget cannot read may hold the package too.
	partial = partial || unreadConcerns(loadWarnings, unreadable, thatTake(unreadable, queryEcosystem(packageID)), projects, projects)
	warnings = append(warnings, unreadWarnings...)
	if len(doc.Paths) == 0 {
		warnings = append(warnings, fmt.Sprintf("%s is not installed in any project the workspace's graphs cover", packageID))
	}
	paths := newPathDisplay(snapshot)
	for i := range doc.Paths {
		doc.Paths[i].ProjectPath = paths.show(doc.Paths[i].ProjectPath)
	}
	doc.Warnings = redactAll(warnings)
	r.emitWarnings(warnings)
	columns := whyColumns
	for _, row := range doc.Paths {
		if row.TargetFramework != nil {
			columns = append(columns[:1:1], append([]cliColumn{{"FRAMEWORK", "targetFramework"}}, columns[1:]...)...)
			break
		}
	}
	for _, row := range doc.Paths {
		if row.Ecosystem != string(ecosystem.NuGet) {
			columns = append([]cliColumn{{"ECOSYSTEM", "ecosystem"}}, columns...)
			break
		}
	}
	if code := inv.emit(cliResult{Document: doc, Items: doc.Paths, Columns: columns}); code != ExitSuccess {
		return code
	}
	if partial {
		return ExitPartial
	}
	return ExitSuccess
}

// unreadGraph is a project whose resolved graph why could not read, and
// the warning that says so.
type unreadGraph struct {
	ecosystem string
	warning   string
}

// unreadThatMatter are the warnings of graphs why could not read that might
// hold the package, and whether they make the result partial. Once paths
// were found in some ecosystems, the name is a package of those, and a
// project of another ecosystem is not mentioned: "why System.Text.Json"
// says nothing about a requirements.txt.
func unreadThatMatter(unread []unreadGraph, rows []whyRow) ([]string, bool) {
	found := map[string]bool{}
	for _, row := range rows {
		found[row.Ecosystem] = true
	}
	var warnings []string
	for _, u := range unread {
		if len(found) > 0 && !found[u.ecosystem] {
			continue
		}
		warnings = append(warnings, u.warning)
	}
	return warnings, len(warnings) > 0
}

// ecoWhyRows are the paths to packageID in each project's resolved graph,
// and the projects whose graph could not be read. Such a project that
// declares the package still gets its direct row.
// A project whose graph cannot be read or lacks something (graphProblem),
// or whose ecosystem has none, adds a warning and makes the result partial.
func ecoWhyRows(ctx context.Context, projects []*ecoProject, packageID string) (rows []whyRow, warnings []string, unread []unreadGraph) {
	graphs, errs := readGraphs(ctx, projects)
	var shown []*ecoProject
	var shownGraphs []ecosystem.Graph
	for i, p := range projects {
		id := p.project.Ecosystem
		match := func(node ecosystem.GraphNode) bool { return samePackage(id, node.Name, packageID) }
		if errs[i] != nil {
			// The declaration still says the package is direct; only the
			// transitive paths are unknown.
			for _, dep := range p.project.Dependencies {
				if !samePackage(id, dep.Name, packageID) {
					continue
				}
				version := dep.Resolved
				if version == "" {
					version = dep.Spec
				}
				rows = append(rows, whyRow{
					Ecosystem: string(id), Project: ecoProjectName(p), ProjectPath: p.project.Manifest,
					Package: dep.Name, Version: stringPtr(version), Direct: true,
					Path: []whyStep{{Name: dep.Name, Version: version}}, Chain: stringPtr(strings.TrimSpace(dep.Name + " " + version)),
					From: stringPtr(filepath.Base(p.project.Manifest)),
				})
				break
			}
			unread = append(unread, unreadGraph{ecosystem: string(id), warning: notRestoredHint(fmt.Sprintf("%s: cannot show transitive paths to %s: %v", ecoProjectName(p), packageID, errs[i]), errs[i], p)})
			continue
		}
		g, before := graphs[i], len(rows)
		if warning := graphWarning(p, g); warning != "" {
			unread = append(unread, unreadGraph{ecosystem: string(id), warning: warning})
		}
		views := []whyView{{graph: g}}
		if frameworks := g.Frameworks(); len(frameworks) > 0 {
			views = whyViews(g, frameworks, match)
		}
		for _, view := range views {
			found, more := remediation.Why(view.graph, match, whyPathLimit)
			in := ""
			if len(view.frameworks) > 0 {
				in = " (" + strings.Join(view.frameworks, ", ") + ")"
			}
			if len(found) == 0 && slices.ContainsFunc(view.graph.Nodes, match) {
				warnings = append(warnings, fmt.Sprintf("%s%s: %s is installed, but %s does not connect it to a package the project declares", ecoProjectName(p), in, packageID, graphSource(g)))
			}
			if more {
				warnings = append(warnings, fmt.Sprintf("%s%s: more than %d paths lead to %s; the shortest are shown", ecoProjectName(p), in, whyPathLimit, packageID))
			}
			for _, path := range found {
				steps := make([]whyStep, len(path))
				text := make([]string, len(path))
				for j, node := range path {
					steps[j] = whyStep{Name: view.graph.Nodes[node].Name, Version: view.graph.Nodes[node].ShownVersion()}
					text[j] = strings.TrimSpace(steps[j].Name + " " + steps[j].Version)
				}
				last := steps[len(steps)-1]
				row := whyRow{
					Ecosystem: string(id), Project: ecoProjectName(p), ProjectPath: p.project.Manifest,
					Package: last.Name, Version: stringPtr(last.Version), Direct: len(path) == 1,
					Path: steps, Chain: stringPtr(strings.Join(text, " > ")), From: stringPtr(graphSource(g)),
					Approximate: g.Approximate,
				}
				if len(view.frameworks) > 0 {
					row.TargetFramework = stringPtr(strings.Join(view.frameworks, ", "))
				}
				rows = append(rows, row)
			}
		}
		if len(rows) > before {
			shown, shownGraphs = append(shown, p), append(shownGraphs, g)
		}
	}
	return rows, append(warnings, estimateNotes(shown, shownGraphs)...), unread
}

// whyView is the part of a graph why reads paths from: the whole graph, or
// for a NuGet project with several target frameworks, the resolution of
// the frameworks named, which all have the same paths.
type whyView struct {
	graph      ecosystem.Graph
	frameworks []string
}

// whyViews splits g by target framework, keeping frameworks whose paths to
// the package are the same together. When every framework has the same
// paths, the one view names none, so why shows the framework only where it
// matters.
func whyViews(g ecosystem.Graph, frameworks []string, match func(ecosystem.GraphNode) bool) []whyView {
	var views []whyView
	var keys []string
	for _, framework := range frameworks {
		view := g.ForFramework(framework)
		found, _ := remediation.Why(view, match, whyPathLimit)
		var chains []string
		for _, path := range found {
			for _, node := range path {
				chains = append(chains, view.Nodes[node].Name+"@"+view.Nodes[node].Version)
			}
			chains = append(chains, "|")
		}
		key := strings.Join(chains, " ")
		if at := slices.Index(keys, key); at >= 0 {
			views[at].frameworks = append(views[at].frameworks, framework)
			continue
		}
		keys = append(keys, key)
		views = append(views, whyView{graph: view, frameworks: []string{framework}})
	}
	if len(views) == 1 {
		views[0].frameworks = nil
	}
	return views
}

// graphSource names where a graph came from, for messages.
func graphSource(g ecosystem.Graph) string {
	if g.From != "" {
		return g.From
	}
	return "the resolved graph"
}
