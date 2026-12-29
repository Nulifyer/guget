package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/remediation"
)

// higherNeed is a package or project in the graph of project that asks for more
// than a version named for another. Its blocker says so.
type higherNeed struct {
	project *ecoProject
	by      remediation.Requirer
	blocker ecosystem.Blocker
}

// higherNeeds are what asks for more than n's version where the tool takes the
// highest version asked for (ecosystem.HighestTaker), the highest first, in each
// of projects that resolves with n's declaration. What met says the same change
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
	graphs, errs := readGraphs(ctx, takers)
	for i, q := range takers {
		if errs[i] != nil {
			notes = append(notes, fmt.Sprintf("could not check what else asks for %s in %s: %v", n.name, ecoProjectName(q), errs[i]))
			takes = true
			continue
		}
		before, present := len(needs), false
		for node, found := range graphs[i].Nodes {
			if found.Local || !samePackage(p.project.Ecosystem, found.Name, n.name) {
				continue
			}
			present = true
			for _, by := range remediation.Above(v, graphs[i], node, n.version, func(a, b string) bool { return samePackage(p.project.Ecosystem, a, b) }) {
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
				if met == nil || !met(p, b) {
					needs = append(needs, higherNeed{q, by, b})
				}
			}
		}
		takes = takes || present && len(needs) == before
	}
	slices.SortStableFunc(needs, func(a, b higherNeed) int {
		c, _ := v.Compare(b.by.Spec, a.by.Spec)
		return c
	})
	return needs, takes, notes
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
		needs, takes, unread := higherNeeds(ctx, namedVersion{p, dep.Name, up.versions[i], dep.Kind, ref.index}, projects, up.meets)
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
		var above []remediation.Requirer
		for _, need := range needs {
			if need.project == needs[0].project {
				above = append(above, need.by)
			}
		}
		return nil, errors.New(dep.Name + " " + up.versions[i] + " in " + ecoProjectName(needs[0].project) + ": " + remediation.HighestWins(dep.Name, above))
	}
	return notes, nil
}

// unmetEnd is what the project's tool does about b, at the end of a warning.
func unmetEnd(b ecosystem.Blocker) string { return cmp.Or(b.Outcome, "restore may fail") }
