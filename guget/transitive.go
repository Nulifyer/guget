package main

import (
	"context"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/remediation"
)

// transitiveSet is one project's resolved graph and the packages in it the
// project does not declare, as a project of their own that the adapter's
// Assess judges like declared ones: each package from a private registry
// keeps that registry as its Source (the adapter's Graph fills it the way
// Load does), so the privacy rule in Assess applies unchanged.
type transitiveSet struct {
	owner *ecoProject
	graph ecosystem.Graph
	// project holds one RoleTransitive dependency per transitive node;
	// nodes[i] is the graph node of project.project.Dependencies[i].
	project *ecoProject
	nodes   []int
}

// newTransitiveSet is owner's transitive packages in g, or only those keep
// accepts when keep is set.
func newTransitiveSet(owner *ecoProject, g ecosystem.Graph, keep func(id ecosystem.ID, name string) bool) *transitiveSet {
	tp, nodes := ecosystem.TransitiveProject(owner.project, g)
	if keep != nil {
		deps, kept := tp.Dependencies[:0:0], nodes[:0:0]
		for i, dep := range tp.Dependencies {
			if keep(owner.project.Ecosystem, dep.Name) {
				deps = append(deps, dep)
				kept = append(kept, nodes[i])
			}
		}
		tp.Dependencies, nodes = deps, kept
	}
	if tp.Dependencies == nil {
		tp.Dependencies = []ecosystem.Dependency{}
	}
	return &transitiveSet{
		owner: owner, graph: g, nodes: nodes,
		project: &ecoProject{adapter: owner.adapter, project: tp, tree: owner.tree, path: owner.path, updateTarget: owner.updateTarget},
	}
}

// setNotes are the estimateNotes of the sets with packages in them.
func setNotes(sets []*transitiveSet) []string {
	var projects []*ecoProject
	var graphs []ecosystem.Graph
	for _, set := range sets {
		if len(set.project.project.Dependencies) > 0 {
			projects, graphs = append(projects, set.owner), append(graphs, set.graph)
		}
	}
	return estimateNotes(projects, graphs)
}

// readTransitiveSets reads every project's resolved graph at once. errs[i]
// says why projects[i] has none; sets[i] is nil then.
func readTransitiveSets(ctx context.Context, projects []*ecoProject, keep func(id ecosystem.ID, name string) bool) ([]*transitiveSet, []error) {
	sets := make([]*transitiveSet, len(projects))
	graphs, errs := readGraphs(ctx, projects)
	for i, p := range projects {
		if errs[i] == nil {
			sets[i] = newTransitiveSet(p, graphs[i], keep)
		}
	}
	return sets, errs
}

// transitivePathLimit is how many paths a transitive row lists.
const transitivePathLimit = 3

// paths are the shortest chains from the project's declarations to
// dependency dep of the set, as "a 1.0 > b 2.0 > c 3.0", at most limit.
func (s *transitiveSet) paths(dep, limit int) (chains []string, more bool) {
	if dep < 0 || dep >= len(s.nodes) {
		return nil, false
	}
	return graphPaths(s.graph, s.nodes[dep], limit)
}

// graphPaths are the shortest chains in g from the project's declarations
// to node, as "a 1.0 > b 2.0 > c 3.0", at most limit. A workspace project
// on a chain is named without a version (GraphNode.ShownVersion).
func graphPaths(g ecosystem.Graph, node, limit int) (chains []string, more bool) {
	found, more := remediation.Why(g, func(n ecosystem.GraphNode) bool {
		return n.Name == g.Nodes[node].Name && n.Version == g.Nodes[node].Version
	}, limit)
	for _, path := range found {
		parts := make([]string, len(path))
		for k, i := range path {
			parts[k] = strings.TrimSpace(g.Nodes[i].Name + " " + g.Nodes[i].ShownVersion())
		}
		chains = append(chains, strings.Join(parts, " > "))
	}
	return chains, more
}

// vulnerabilities are the vulnerability advisories of dependency dep, once
// assessed.
func (s *transitiveSet) vulnerabilities(dep int) []ecosystem.Advisory {
	if dep < 0 || dep >= len(s.project.assessments) {
		return nil
	}
	var out []ecosystem.Advisory
	for _, a := range s.project.assessments[dep].Advisories {
		if a.Vulnerability() {
			out = append(out, a)
		}
	}
	return out
}

// fixPlan plans moving dependency dep of the set: past its vulnerabilities,
// or to exactly version when it is set. It asks the project's registries under the
// privacy rule and runs nothing. The fixes are planned on top of pending,
// the edits planned and not written yet.
func (s *transitiveSet) fixPlan(ctx context.Context, pending []edit.Change, dep int, version string) (steps []remediation.Step, notes []string) {
	pm, err := packageManagerOf(s.owner.adapter)
	if err != nil {
		return nil, []string{err.Error()}
	}
	id := s.owner.project.Ecosystem
	opts := remediation.Options{Same: func(a, b string) bool { return samePackage(id, a, b) }, Exact: version}
	if dep < len(s.project.assessments) {
		opts.Versions = s.project.assessments[dep].Versions
	}
	return remediation.FixPlan(ctx, pending, pm, s.owner.project, s.graph, s.nodes[dep], s.vulnerabilities(dep), opts)
}

// overrideFrameworks plans steps, overrides of one package that each apply
// to some of the project's target frameworks, as one edit on top of pending.
func (s *transitiveSet) overrideFrameworks(ctx context.Context, pending []edit.Change, steps []*remediation.Step) ([]edit.Change, error) {
	pm, err := packageManagerOf(s.owner.adapter)
	if err != nil {
		return nil, err
	}
	fixes := make([]remediation.Fix, 0, len(steps))
	for _, step := range steps {
		fixes = append(fixes, step.Fix)
	}
	return remediation.OverrideFrameworks(ctx, pending, pm, s.owner.project, steps[0].Package, fixes)
}
