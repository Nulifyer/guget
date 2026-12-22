package main

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// Every command and T read a project's resolved graph here, so all of them
// show the same one: the lockfile's, or what guget resolves itself where
// the lockfile is missing or out of date, or the project is not restored
// (Adapter.Graph).

// readGraphs reads every project's graph at once. errs[i] says why
// projects[i] has none.
func readGraphs(ctx context.Context, projects []*ecoProject) (graphs []ecosystem.Graph, errs []error) {
	graphs = make([]ecosystem.Graph, len(projects))
	errs = make([]error, len(projects))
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
	return graphs, errs
}

// graphProblem says why g is not all of what its project resolves to: it
// is the graph of a lockfile that no longer fits, or lookups failed. A
// result from such a graph is partial. Empty for any other graph.
func graphProblem(g ecosystem.Graph) string {
	switch {
	case g.Outdated != "":
		return g.Outdated
	case g.Incomplete != "":
		return "the graph is incomplete: " + g.Incomplete
	}
	return ""
}

// graphWarnings are graphProblems as the CLI warns of them, one line for
// the projects with the same one, with the command that brings an outdated
// lockfile or restore up to date.
func graphWarnings(projects []*ecoProject, graphs []ecosystem.Graph) []string {
	names := map[string][]string{} // by problem
	var warnings []string
	for i, p := range projects {
		switch problem := graphProblem(graphs[i]); {
		case graphs[i].Outdated != "":
			warnings = append(warnings, graphWarning(p, graphs[i]))
		case problem != "":
			if names[problem] == nil {
				warnings = append(warnings, problem)
			}
			names[problem] = append(names[problem], ecoProjectName(p))
		}
	}
	for i, warning := range warnings {
		if who := names[warning]; who != nil {
			warnings[i] = nameList(who) + ": " + warning
		}
	}
	return warnings
}

// graphWarning is graphWarnings for one project; empty without a problem.
func graphWarning(p *ecoProject, g ecosystem.Graph) string {
	problem := graphProblem(g)
	if problem == "" {
		return ""
	}
	warning := ecoProjectName(p) + ": " + problem
	if g.Outdated != "" {
		warning = strings.TrimSuffix(warning, ".") + ". Restore it with: " + restoreCommand(filepath.Dir(p.project.Manifest), p.project.Manifest)
	}
	return warning
}

// estimateNotes say which projects' graphs guget resolved itself, one line
// for each reason: a lockfile that is out of date, or none to read.
func estimateNotes(projects []*ecoProject, graphs []ecosystem.Graph) []string {
	names := map[string][]string{} // by Project.LockOutdated
	var reasons []string
	from := ""
	for i, p := range projects {
		if !graphs[i].Approximate {
			continue
		}
		why := p.project.LockOutdated
		if names[why] == nil {
			reasons = append(reasons, why)
		}
		names[why] = append(names[why], ecoProjectName(p))
		if why == "" {
			from = graphs[i].From
		}
	}
	slices.Sort(reasons)
	var notes []string
	for _, why := range reasons {
		who := names[why]
		switch {
		case why != "":
			notes = append(notes, fmt.Sprintf("%s: %s; guget resolved the difference itself, and the package manager can resolve it differently", nameList(who), why))
		case len(who) == 1:
			notes = append(notes, fmt.Sprintf("%s: guget estimated this graph from %s; the package manager can resolve differently", who[0], from))
		default:
			notes = append(notes, fmt.Sprintf("guget estimated the graphs of %s; the package manager can resolve differently", nameList(who)))
		}
	}
	return notes
}

// nameList is names as a sentence lists them: at most five.
func nameList(names []string) string {
	const most = 5
	if len(names) <= most+1 {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s, and %d more", strings.Join(names[:most], ", "), len(names)-most)
}
