package main

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/remediation"
)

// outranked is why a version picked for an override, one of the declarations
// that only set the version of a package others bring in, would not be the one
// installed, in a tool that takes the highest version asked for
// (ecosystem.LowOverrideIgnored). It is what refuses the override when
// planTransitiveFix would add it. notes say what could not be checked.
func (up *ecoUpdate) outranked(ctx context.Context) (notes []string, err error) {
	for i, ref := range up.edited {
		dep, p := ref.project.project.Dependencies[ref.index], ref.project
		marker, ok := p.adapter.(ecosystem.OverrideMarker)
		if !ok || marker.OverrideBelow(p.project) != ecosystem.LowOverrideIgnored || !slices.Contains(up.picked, ref) || !marker.IsOverride(p.project, ref.index) {
			continue
		}
		sets, errs := readTransitiveSets(ctx, []*ecoProject{p}, func(id ecosystem.ID, name string) bool { return samePackage(id, name, dep.Name) })
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errs[0] != nil {
			if note := fmt.Sprintf("could not check what else asks for %s in %s: %v", dep.Name, ecoProjectName(p), errs[0]); !slices.Contains(notes, note) {
				notes = append(notes, note)
			}
			continue
		}
		for _, node := range sets[0].nodes {
			same := func(a, b string) bool { return samePackage(p.project.Ecosystem, a, b) }
			if why := remediation.Outranked(p.adapter.Versioning(), sets[0].graph, node, up.versions[i], same); why != "" {
				return nil, errors.New(dep.Name + " " + up.versions[i] + " in " + ecoProjectName(p) + ": " + why)
			}
		}
	}
	return notes, nil
}
