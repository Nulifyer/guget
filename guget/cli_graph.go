package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/graphdraw"
	xterm "golang.org/x/term"
)

// graphDefaultHops is how many steps from PACKAGE guget graph draws.
const graphDefaultHops = 2

func init() {
	registerCLIVerb(cliVerbSpec{
		Name: "graph", Order: 26, Group: verbGroupInspect, Summary: "draw the package graph: what requires what",
		Description: "Draw the resolved package graph, the one T shows in the TUI. One project's graph starts at the packages it declares; several projects' graph starts at the projects, and a package at one version is one node, so a package projects share shows which.\nWith PACKAGE, the drawing is PACKAGE and what is --hops steps from it each way: what requires it on the left, what it requires on the right.",
		Positionals: []cliPositionalSpec{{Name: "PACKAGE", Optional: true}},
		Flags: joinFlags(workspaceFlags(), []cliFlagSpec{
			{Name: "file", Value: "PROJECT", Kind: valueFile, Repeatable: true, Description: "only this project: its name, folder, or manifest, relative to --project"},
			flagEcosystem,
			{Name: "hops", Value: "N", Default: strconv.Itoa(graphDefaultHops), Description: "with PACKAGE, how many steps each way"},
			{Name: "width", Value: "N", Description: "shorten names to fit the drawing in N columns; default the terminal's width, 0 for no limit"},
		}, outputFlags(), []cliFlagSpec{timeoutFlag("")}, tailFlags()),
		Topics: []helpTopic{{"Output", "In a terminal the graph is drawn: columns from left to right, each package once, lines from a package to what it requires. With PACKAGE its lines are heavy. Files and pipes get one row per package (TSV); json has the same rows as nodes, each with the ids of what it requires.\n" +
			"A project whose graph cannot be read is named in a warning saying why."}},
		Exits:    []helpRow{{Term: "7", Text: "some project's graph could not be read, or is out of date or incomplete"}},
		Validate: validateGraphFlags,
		Row:      func(*cliInvocation) any { return graphRow{} },
		Run:      (*cliRuntime).runGraph,
	})
}

func validateGraphFlags(inv *cliInvocation) error {
	if raw := inv.args.value("hops", ""); raw != "" {
		if len(inv.args.positionals) == 0 {
			return fmt.Errorf("--hops needs PACKAGE")
		}
		if n, err := strconv.Atoi(raw); err != nil || n < 1 {
			return fmt.Errorf("invalid --hops %q (expected 1 or more)", raw)
		}
	}
	if raw := inv.args.value("width", ""); raw != "" {
		if n, err := strconv.Atoi(raw); err != nil || n < 0 {
			return fmt.Errorf("invalid --width %q (expected a number of columns, or 0)", raw)
		}
	}
	return nil
}

// graphRow is one node of the graph.
type graphRow struct {
	ID        int    `json:"id"`
	Ecosystem string `json:"ecosystem"`
	// Kind is project (a project of a several-project graph), direct (a
	// package a project declares, in one project's graph), local (a
	// project of the workspace one graph references), or package.
	Kind string `json:"kind"`
	Name string `json:"name"`
	// Version is the resolved version; null for a project.
	Version *string `json:"version"`
	// Projects are the projects whose graphs have the node.
	Projects []string `json:"projects"`
	// Requires are the ids of the nodes this one requires.
	Requires []int `json:"requires"`
	// Frameworks are the target frameworks that resolve the node, when a
	// multi-targeting project resolves it in only some.
	Frameworks []string `json:"frameworks,omitempty"`
}

type graphDocument struct {
	cliDocHeader
	Workspace string `json:"workspace"`
	// Package is PACKAGE, the node the graph is drawn around; null for
	// the whole graph.
	Package  *string    `json:"package"`
	Hops     *int       `json:"hops"`
	Nodes    []graphRow `json:"nodes"`
	Warnings []string   `json:"warnings"`
}

var graphColumns = []cliColumn{{"ID", "id"}, {"KIND", "kind"}, {"NAME", "name"}, {"VERSION", "version"}, {"REQUIRES", "requires"}}

func (r *cliRuntime) runGraph(ctx context.Context, inv *cliInvocation) ExitCode {
	doc := &graphDocument{cliDocHeader: newDocHeader("graph", "ok"), Nodes: []graphRow{}, Warnings: []string{}}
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
	var projects []*ecoProject
	if scope.wants(ecosystem.NuGet) {
		projects = append(projects, r.loadCLINuGetProjects(snapshot, UpdateTargetCompatibleStable)...)
	}
	others, loadWarnings := loadCLIEcoProjects(snapshot, scope, UpdateTargetCompatibleStable)
	projects = append(projects, others...)
	warnings = append(warnings, loadWarnings...)
	unread := unreadManifests(snapshot, projects, loadWarnings)
	asked := unread
	if len(inv.args.values["file"]) > 0 {
		asked = unreadAsked(inv, doc.Workspace, unread)
	}
	if code := resolveFileTargets(inv, scope, projects, snapshot.ParsedProjects, doc.Workspace, unread, everyManifest); code != ExitSuccess {
		return code
	}
	loaded := projects
	projects, err := graphTargets(projects, doc.Workspace, inv.args.values["file"])
	if err != nil {
		return inv.fail(ExitUsage, "%v", err)
	}
	if len(projects) == 0 && len(asked) > 0 {
		return r.failUnread(inv, &doc.Warnings, warnings, asked[0].warning)
	}
	if len(projects) == 0 {
		return inv.fail(ExitRefused, "nothing to draw: this workspace has no project with a package graph")
	}

	// The graphs, read side by side.
	gps := make([]graphProject, len(projects))
	graphs, errs := readGraphs(ctx, projects)
	for i, p := range projects {
		gps[i] = graphProject{name: ecoProjectName(p), id: p.project.Ecosystem, ecosystemName: p.adapter.Info().DisplayName, manifest: p.project.Manifest, graph: graphs[i]}
	}
	if ctx.Err() != nil {
		return ExitInterrupted
	}
	partial := unreadConcerns(loadWarnings, unread, asked, loaded, projects)
	for i, err := range errs {
		if err != nil {
			gps[i].unread, partial = true, true
			warnings = append(warnings, fmt.Sprintf("%s: no graph: %v", ecoProjectName(projects[i]), err))
		}
	}
	if problems := graphWarnings(projects, graphs); len(problems) > 0 {
		warnings, partial = append(warnings, problems...), true
	}
	warnings = append(warnings, estimateNotes(projects, graphs)...)

	var src graphModel
	base := ""
	if len(projects) == 1 {
		src, base = projectGraphModel(gps[0].graph, gps[0].id), gps[0].name
		for i := range src.nodes {
			src.nodes[i].in = []int{0}
		}
		base += graphQuality(gps[0].graph)
	} else {
		src, _ = workspaceGraphModel(gps)
		base = "All Projects"
	}

	var view *graphdraw.View
	cursor := -1
	if len(inv.args.positionals) > 0 {
		name := inv.args.positionals[0]
		doc.Package = &name
		hops := graphDefaultHops
		if raw := inv.args.value("hops", ""); raw != "" {
			hops, _ = strconv.Atoi(raw)
		}
		doc.Hops = &hops
		node, matches := -1, 0
		for i, n := range src.nodes {
			if n.kind != graphKindProject && samePackage(n.ecosystem, n.name, name) {
				if node < 0 {
					node = i
				}
				matches++
			}
		}
		if node < 0 {
			warnings = append(warnings, fmt.Sprintf("%s is not in the graph of any project", name))
		} else {
			if matches > 1 {
				warnings = append(warnings, fmt.Sprintf("%s is at %d versions; the graph is drawn around %s", name, matches, strings.TrimSpace(src.nodes[node].name+" "+src.nodes[node].version)))
			}
			view = graphdraw.Focus(&src.draw, node, hops, 0)
			cursor = view.Focus
		}
	} else {
		view = graphdraw.Whole(&src.draw)
	}

	names := make([]string, src.projects)
	for i := range names {
		names[i] = src.nodes[i].name
	}
	if view != nil {
		in := map[int]bool{}
		for _, orig := range view.Orig {
			in[orig] = true
		}
		requires := make([][]int, len(src.nodes))
		for _, e := range src.draw.Edges {
			if in[e[0]] && in[e[1]] {
				requires[e[0]] = append(requires[e[0]], e[1])
			}
		}
		for _, orig := range view.Orig {
			n := src.nodes[orig]
			row := graphRow{ID: orig, Ecosystem: string(n.ecosystem), Kind: n.kind, Name: n.name, Projects: []string{}, Requires: requires[orig], Frameworks: n.frameworks}
			if row.Requires == nil {
				row.Requires = []int{}
			}
			slices.Sort(row.Requires)
			if n.kind != graphKindProject {
				v := n.version
				row.Version = &v
			}
			for _, p := range n.in {
				row.Projects = append(row.Projects, gps[p].name)
			}
			doc.Nodes = append(doc.Nodes, row)
		}
	}

	doc.Warnings = redactAll(warnings)
	r.emitWarnings(warnings)
	if inv.format.kind == formatTable {
		var out strings.Builder
		if view != nil {
			width := r.graphCLIWidth(inv)
			lay := graphdraw.New(view, graphdraw.Options{FitWidth: width})
			focus := ""
			if doc.Package != nil {
				focus = src.nodes[view.Orig[view.Focus]].name
			}
			hops := 0
			if doc.Hops != nil {
				hops = *doc.Hops
			}
			out.WriteString(graphTitleFor(base, view, src.projects, focus, hops) + "\n")
			if len(view.Heads) > 0 {
				row := []rune(strings.Repeat(" ", lay.W))
				for k, h := range view.Heads {
					x := lay.HeadX(k)
					for _, c := range h {
						if x >= 0 && x < len(row) {
							row[x] = c
						}
						x++
					}
				}
				out.WriteString(strings.TrimRight(string(row), " ") + "\n")
			}
			for _, cells := range lay.Render(0, 0, lay.W, lay.H, cursor, graphGlyphs()) {
				line := make([]rune, len(cells))
				for i, c := range cells {
					line[i] = c.Rune
				}
				out.WriteString(strings.TrimRight(string(line), " ") + "\n")
			}
		}
		if code := inv.write([]byte(out.String())); code != ExitSuccess {
			return code
		}
	} else if code := inv.emit(cliResult{Document: doc, Items: doc.Nodes, Columns: graphColumns}); code != ExitSuccess {
		return code
	}
	if partial {
		return ExitPartial
	}
	return ExitSuccess
}

// graphCLIWidth is the width the drawing fits: --width, else the
// terminal's, else no limit.
func (r *cliRuntime) graphCLIWidth(inv *cliInvocation) int {
	if raw := inv.args.value("width", ""); raw != "" {
		n, _ := strconv.Atoi(raw)
		return n
	}
	if file, ok := r.stdout.(*os.File); ok && (inv.outputPath == "" || inv.outputPath == "-") && isTerminalWriter(r.stdout) {
		if width, _, err := xterm.GetSize(int(file.Fd())); err == nil && width > 0 {
			return width
		}
	}
	return 0
}

// graphTargets are the projects guget graph draws: those --file names, or
// every project; a file other projects import has no graph of its own.
func graphTargets(projects []*ecoProject, root string, files []string) ([]*ecoProject, error) {
	var out []*ecoProject
	if len(files) == 0 {
		for _, p := range projects {
			if !p.project.Imported {
				out = append(out, p)
			}
		}
		return out, nil
	}
	seen := map[*ecoProject]bool{}
	for _, raw := range files {
		path := raw
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, path)
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			return nil, fmt.Errorf("--file %s: %v", raw, err)
		}
		found := false
		for _, p := range projects {
			if filepath.Clean(p.project.Manifest) == filepath.Clean(abs) && !p.project.Imported {
				found = true
				if !seen[p] {
					seen[p] = true
					out = append(out, p)
				}
			}
		}
		if !found {
			return nil, fmt.Errorf("--file %s is not a discovered project; guget detect lists them", raw)
		}
	}
	return out, nil
}
