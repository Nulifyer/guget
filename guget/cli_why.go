package main

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/remediation"
)

// whyPathLimit is how many paths why shows for one project.
const whyPathLimit = 10

func init() {
	registerCLIVerb(cliVerbSpec{
		Name: "why", Order: 25, Summary: "show why a package is installed: the paths from direct packages to it",
		Description: "Show the paths from each project's direct packages to PACKAGE, one row per path, shortest first: the package the project declares, then each package that requires the next, ending at PACKAGE. A direct package is a path of one. Paths come from each project's resolved dependency graph, the one T shows in the TUI; a project whose graph cannot be read is named in a warning saying why. NuGet's restored package listing says whether a package is direct or transitive but not what requires it, so a transitive NuGet row has no path.",
		Positionals: []cliPositionalSpec{{Name: "PACKAGE"}},
		Flags:       joinFlags(workspaceFlags(), []cliFlagSpec{flagEcosystem}, outputFlags(), []cliFlagSpec{timeoutFlag("")}, tailFlags()),
		Notes: []string{
			fmt.Sprintf("At most %d paths are shown for each project; a warning says when there are more.", whyPathLimit),
			"An unreferenced package is not an error: the result is empty and a warning says so. Exit status 7 means some project's graph could not be read.",
		},
		Row: func(*cliInvocation) any { return whyRow{} },
		Run: (*cliRuntime).runWhy,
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
	// TargetFramework is the NuGet target framework of the row; null for
	// other ecosystems.
	TargetFramework *string `json:"targetFramework"`
	Direct          bool    `json:"direct"`
	// Path is root first: the direct package, then each package requiring
	// the next, ending at PACKAGE. Null when the ecosystem's data cannot
	// say (a transitive NuGet package).
	Path []whyStep `json:"path"`
	// Chain is Path as text, "a 1.0 > b 2.0"; null with Path.
	Chain *string `json:"chain"`
	// From is where the path came from: a lockfile, or the command Guget
	// ran (go mod graph, dotnet package list).
	From *string `json:"from"`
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
	partial := false
	if scope.wants(ecosystem.NuGet) && len(snapshot.ParsedProjects) > 0 {
		rows, nugetWarnings, nugetPartial := r.packageRows(ctx, snapshot, packageID, true)
		warnings = append(warnings, nugetWarnings...)
		partial = partial || nugetPartial
		for _, row := range rows {
			doc.Paths = append(doc.Paths, nugetWhyRow(row))
		}
		if ctx.Err() != nil {
			return ExitInterrupted
		}
	}
	projects, loadWarnings := loadCLIEcoProjects(snapshot, scope, UpdateTargetCompatibleStable)
	warnings = append(warnings, loadWarnings...)
	ecoRows, ecoWarnings, ecoPartial := ecoWhyRows(ctx, projects, packageID)
	if ctx.Err() != nil {
		return ExitInterrupted
	}
	doc.Paths = append(doc.Paths, ecoRows...)
	warnings = append(warnings, ecoWarnings...)
	partial = partial || ecoPartial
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
		if row.Ecosystem != string(ecosystem.NuGet) {
			columns = append([]cliColumn{{"ECOSYSTEM", "ecosystem"}}, whyColumns...)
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

// nugetWhyRow is a NuGet list row as why reports it: a direct reference is
// its own path; a transitive one has none, since dotnet package list does
// not say what requires it.
func nugetWhyRow(row cliPackageRow) whyRow {
	out := whyRow{
		Ecosystem: row.Ecosystem, Project: row.Project, ProjectPath: row.ProjectPath, Package: row.Package,
		Version: row.ResolvedVersion, TargetFramework: row.TargetFramework, Direct: row.Direct, From: stringPtr("dotnet package list"),
	}
	if out.Version == nil {
		out.Version = row.RequestedExpression
	}
	if row.Direct {
		version := ""
		if out.Version != nil {
			version = *out.Version
		}
		out.Path = []whyStep{{Name: row.Package, Version: version}}
		out.Chain = stringPtr(strings.TrimSpace(row.Package + " " + version))
	} else {
		out.Chain = stringPtr("transitive; NuGet does not record what requires it (dotnet nuget why shows the paths)")
	}
	return out
}

// ecoWhyRows are the paths to packageID in each project's resolved graph.
// A project whose graph cannot be read, or whose ecosystem has none, adds
// a warning and makes the result partial.
func ecoWhyRows(ctx context.Context, projects []*ecoProject, packageID string) (rows []whyRow, warnings []string, partial bool) {
	graphs := make([]ecosystem.Graph, len(projects))
	errs := make([]error, len(projects))
	var wg sync.WaitGroup
	for i, p := range projects {
		pm, err := packageManagerOf(p.adapter)
		if err != nil {
			errs[i] = err
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			graphs[i], errs[i] = pm.Graph(ctx, p.project)
		}()
	}
	wg.Wait()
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
			partial = true
			warnings = append(warnings, fmt.Sprintf("%s: cannot show transitive paths to %s: %v", ecoProjectName(p), packageID, errs[i]))
			continue
		}
		g := graphs[i]
		found, more := remediation.Why(g, match, whyPathLimit)
		if len(found) == 0 && slices.ContainsFunc(g.Nodes, match) {
			warnings = append(warnings, fmt.Sprintf("%s: %s is installed, but %s does not connect it to a package the project declares", ecoProjectName(p), packageID, graphSource(g)))
		}
		if more {
			warnings = append(warnings, fmt.Sprintf("%s: more than %d paths lead to %s; the shortest are shown", ecoProjectName(p), whyPathLimit, packageID))
		}
		for _, path := range found {
			steps := make([]whyStep, len(path))
			text := make([]string, len(path))
			for j, node := range path {
				steps[j] = whyStep{Name: g.Nodes[node].Name, Version: g.Nodes[node].Version}
				text[j] = strings.TrimSpace(steps[j].Name + " " + steps[j].Version)
			}
			last := steps[len(steps)-1]
			rows = append(rows, whyRow{
				Ecosystem: string(id), Project: ecoProjectName(p), ProjectPath: p.project.Manifest,
				Package: last.Name, Version: stringPtr(last.Version), Direct: len(path) == 1,
				Path: steps, Chain: stringPtr(strings.Join(text, " > ")), From: stringPtr(graphSource(g)),
			})
		}
	}
	return rows, warnings, partial
}

// graphSource names where a graph came from, for messages.
func graphSource(g ecosystem.Graph) string {
	if g.From != "" {
		return g.From
	}
	return "the resolved graph"
}
