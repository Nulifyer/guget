package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/remediation"
)

// higherNeed is a package or project in the graph of project that asks for more
// than a version named for another. Its blocker says so.
type higherNeed struct {
	project *ecoProject
	by      remediation.Requirer
	blocker ecosystem.Blocker
	// sets is set when by decides the version whatever else asks for it.
	sets bool
}

// higherNeeds are what asks for more than n's version where the tool takes the
// highest version asked for (ecosystem.HighestTaker), the highest first, in each
// of projects that resolves with n's declaration, or what sets another version
// there. What met says the same change
// moves does not count. takes is set when one of the projects does install the
// version, or could not be checked, which notes say.
func higherNeeds(ctx context.Context, n namedVersion, projects []*ecoProject, met func(p *ecoProject, b ecosystem.Blocker) bool) (needs []higherNeed, takes bool, notes []string) {
	p := n.project
	taker, ok := p.adapter.(ecosystem.HighestTaker)
	if !ok || taker.OverrideBelow(p.project) != ecosystem.LowOverrideIgnored || taker.BelowNeed(p.project, n.dep, n.kind, "") == "" {
		return nil, true, nil
	}
	takers := []*ecoProject{p}
	if n.dep >= 0 {
		takers = slices.DeleteFunc(slices.Clone(projects), func(q *ecoProject) bool {
			return q.adapter != p.adapter || !taker.Takes(p.project, n.dep, q.project)
		})
	}
	v := p.adapter.Versioning()
	for i, graphs := range needGraphs(ctx, taker, n, takers) {
		q := takers[i]
		var have []string // where the package is
		first := len(needs)
		at := map[string][]string{} // where each of needs is, by package and version
		for _, g := range graphs {
			why := g.Unread
			if g.Err != nil {
				why = g.Err.Error()
			}
			if why != "" {
				notes = append(notes, fmt.Sprintf("could not check what else asks for %s in %s: %s", n.name, ecoProjectName(q), why))
			}
			found, present := needsIn(v, taker, n, q, g, met)
			takes = takes || len(found) == 0 && (present || why != "")
			if present {
				have = append(have, g.Where)
			}
			for _, need := range found {
				key := need.by.Name + " " + need.by.Version + " " + need.by.Spec
				if at[key] == nil {
					needs = append(needs, need)
				}
				at[key] = append(at[key], g.Where)
			}
		}
		for j := range needs[first:] {
			need := &needs[first+j]
			if where := at[need.by.Name+" "+need.by.Version+" "+need.by.Spec]; len(where) < len(have) {
				need.blocker.Outcome += " on " + where[0]
			}
		}
	}
	slices.SortStableFunc(needs, func(a, b higherNeed) int {
		c, _ := v.Compare(b.by.Spec, a.by.Spec)
		return c
	})
	return needs, takes, notes
}

// needGraphs are the graphs that decide what is installed of n in each of
// takers.
func needGraphs(ctx context.Context, taker ecosystem.HighestTaker, n namedVersion, takers []*ecoProject) [][]ecosystem.NeedGraph {
	out := make([][]ecosystem.NeedGraph, len(takers))
	grapher, ok := taker.(ecosystem.NeedGrapher)
	if !ok {
		graphs, errs := readGraphs(ctx, takers)
		for i := range takers {
			out[i] = []ecosystem.NeedGraph{{Graph: graphs[i], Err: errs[i]}}
		}
		return out
	}
	var wg sync.WaitGroup
	for i, q := range takers {
		wg.Go(func() {
			out[i] = grapher.NeedGraphs(ctx, ecosystem.NamedVersion{
				Project: n.project.project, Dep: n.dep, Name: n.name, Version: n.version, Kind: n.kind, Override: n.override, Along: n.along,
			}, q.project)
		})
	}
	wg.Wait()
	return out
}

// needsIn are what in g, a graph of q, asks for more than n's version, or what
// sets another one. present is set when g has the package.
func needsIn(v ecosystem.Versioning, taker ecosystem.HighestTaker, n namedVersion, q *ecoProject, need ecosystem.NeedGraph, met func(p *ecoProject, b ecosystem.Blocker) bool) (needs []higherNeed, present bool) {
	p, g := n.project, need.Graph
	_, exact := taker.(ecosystem.NeedGrapher)
	moves := func(b ecosystem.Blocker) bool {
		// The graph of a NeedGrapher has what moves in n's own project.
		return met != nil && !(exact && samePath(b.Project, p.project.Manifest)) && met(p, b)
	}
	for node, found := range g.Nodes {
		if found.Local || !samePackage(p.project.Ecosystem, found.Name, n.name) {
			continue
		}
		present = true
		if need.Set != "" {
			by := remediation.Requirer{GraphNode: need.SetBy, Spec: need.Set}
			b := ecosystem.Blocker{Dep: -1, Project: q.project.Manifest, Name: by.Name, Requested: by.Version, Sets: n.name + " " + need.Set, Outcome: taker.BelowNeed(p.project, n.dep, n.kind, need.Set)}
			if c, plain := v.Compare(need.Set, n.version); plain && c == 0 || by.Local && moves(ecosystem.Blocker{Dep: -1, Project: by.Manifest, Name: n.name}) {
				return nil, true
			}
			return []higherNeed{{q, by, b, true}}, true
		}
		for _, by := range remediation.Above(v, g, node, n.version, func(a, b string) bool { return samePackage(p.project.Ecosystem, a, b) }) {
			b := ecosystem.Blocker{Dep: -1, Project: q.project.Manifest, Name: by.Name, Requested: by.Version, Limit: n.name + " " + by.Spec}
			needed := found.Version
			if c, plain := v.Compare(found.Version, by.Spec); plain {
				if c < 0 {
					continue // something else already decides the version
				}
				b.Limit, needed = n.name+" >= "+by.Spec, by.Spec
			}
			if by.Local { // its own declaration
				b.Project, b.Name, b.Requested, b.Limit = by.Manifest, found.Name, by.Spec, found.Name+" "+by.Spec
			}
			b.Outcome = taker.BelowNeed(p.project, n.dep, n.kind, needed)
			if !moves(b) {
				needs = append(needs, higherNeed{q, by, b, false})
			}
		}
	}
	return needs, present
}

// outranked is why a version picked for an override, one of the declarations
// that only set the version of a package others bring in, would not be the one
// installed, in a tool that takes the highest version asked for. It is what
// refuses the override when planTransitiveFix would add it. One that a root
// script gives several projects is refused only when none of them installs the
// version. notes say what could
// not be checked.
func (up *ecoUpdate) outranked(ctx context.Context) (notes []string, err error) {
	for i, ref := range up.edited {
		p, dep := ref.project, ref.project.project.Dependencies[ref.index]
		marker, ok := p.adapter.(ecosystem.HighestTaker)
		if !ok || !slices.Contains(up.picked, ref) || !marker.IsOverride(p.project, ref.index) {
			continue
		}
		projects := up.sharers
		if !slices.Contains(projects, p) {
			projects = append(slices.Clone(projects), p)
		}
		needs, takes, unread := higherNeeds(ctx, up.named(ref, up.versions[i]), projects, up.meets)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		for _, note := range unread {
			if !slices.Contains(notes, note) {
				notes = append(notes, note)
			}
		}
		if takes || len(needs) == 0 {
			continue
		}
		return nil, errors.New(dep.Name + " " + up.versions[i] + " in " + ecoProjectName(needs[0].project) + ": " + whyIgnored(dep.Name, needs))
	}
	return notes, nil
}

// whyIgnored is why an override of name changes nothing in the first project of
// needs.
func whyIgnored(name string, needs []higherNeed) string {
	var above []remediation.Requirer
	var why []string
	for _, need := range needs {
		switch {
		case need.project != needs[0].project:
		case need.sets:
			why = append(why, strings.TrimSpace(need.by.Name+" "+need.by.Version)+" sets "+need.blocker.Sets)
		default:
			above = append(above, need.by)
		}
	}
	if len(above) > 0 {
		why = append(why, remediation.HighestWins(name, above))
	}
	return strings.Join(why, "; ")
}

// ignoredOverride is why an override of name at version, which p does not have
// yet, would change nothing, or "". notes say what could not be checked.
func ignoredOverride(ctx context.Context, p *ecoProject, name, version string) (why string, notes []string) {
	if _, ok := p.adapter.(ecosystem.NeedGrapher); !ok {
		return "", nil
	}
	needs, takes, notes := higherNeeds(ctx, namedVersion{project: p, name: name, version: version, kind: "implementation", dep: -1, override: true}, nil, nil)
	if takes || len(needs) == 0 {
		return "", notes
	}
	return whyIgnored(name, needs), nil
}

// named is version for ref, with the declarations of the same package that up
// puts at it too.
func (up *ecoUpdate) named(ref ecoRef, version string) namedVersion {
	deps := ref.project.project.Dependencies
	n := namedVersion{project: ref.project, name: deps[ref.index].Name, version: version, kind: deps[ref.index].Kind, dep: ref.index}
	versions := slices.Concat(up.versions, up.alongVersions)
	for i, other := range slices.Concat(up.edited, up.along) {
		if other.project == ref.project && other.index != ref.index && versions[i] == version && samePackage(ref.project.project.Ecosystem, deps[other.index].Name, n.name) {
			n.along = append(n.along, other.index)
		}
	}
	return n
}

// unmetEnd is what the project's tool does about b, at the end of a warning.
func unmetEnd(b ecosystem.Blocker) string { return cmp.Or(b.Outcome, "restore may fail") }
