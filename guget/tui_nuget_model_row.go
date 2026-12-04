package main

import (
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/model"
)

// This file is the temporary converter from a NuGet packageRow to the
// model's row, so the list's columns, status, and sort read one row type for
// every ecosystem. It goes away when NuGet loads through its adapter into
// the shared workspace (design/wave2.md, step 9g).

// nugetRowAdapter gives converted rows NuGet's version rules. With no Runner
// it never starts a process.
var nugetRowAdapter = nuget.New(nuget.Options{})

// model is the row as the model sees it: the other ecosystems' own row, or
// NuGet's converted one. A NuGet row the list built carries its conversion;
// any other is converted here.
func (r *packageRow) model() *model.Row {
	switch {
	case r.eco != nil:
		return &r.eco.Row
	case r.nuget != nil:
		return r.nuget
	}
	row := nugetModelRow(*r)
	return &row
}

// nugetModelRow converts a NuGet row. Its fields keep what the NuGet list
// showed: Target, Update, and Stable are the Available column's versions,
// Blockers the update requirements behind the [deps] tag, and the published
// dates those the Current and Available sorts used.
func nugetModelRow(r packageRow) model.Row {
	effective := r.effectiveVersion()
	spec := r.ref.Requested
	if spec == "" {
		spec = r.ref.Version.String()
	}
	dep := ecosystem.Dependency{
		Name:          r.ref.Name,
		Spec:          spec,
		EffectiveSpec: spec,
		Source:        r.source,
		Edit:          ecosystem.EditSupport{Supported: true},
		Pinned:        r.ref.Locked,
	}
	if effective.IsValid() {
		dep.Resolved = effective.String()
	}
	manifest := ""
	if r.project != nil {
		manifest = r.project.FilePath
	}
	project := &model.Project{
		Project: ecosystem.Project{Ecosystem: ecosystem.NuGet, Manifest: manifest, Dependencies: []ecosystem.Dependency{dep}},
		Adapter: nugetRowAdapter,
	}
	row := model.Row{
		Ecosystem: ecosystem.NuGet,
		Name:      r.ref.Name,
		Refs:      []model.Ref{{Project: project, Dep: 0}},
		Dep:       dep,
		Source:    r.source,
		Current:   effective.String(),
		Newest:    r.ref.Version.String(),
		Diverged:  r.diverged,
	}
	target, stable := availableVersions(r)
	if target != nil {
		row.Target = target.SemVer.String()
	}
	if stable != nil {
		// Unlike Build's, this can be older than Target: a stable choice
		// beside a prerelease target under the compatible policy.
		row.Stable = stable.SemVer.String()
	}
	if r.updateTarget != nil {
		row.Update = r.updateTarget.SemVer.String()
	}
	if r.latestStable != nil {
		row.Offer.Latest = r.latestStable.SemVer.String()
		row.Offer.LatestCompat = r.latestStableCompat
	} else if r.info != nil && len(r.info.Versions) > 0 {
		row.Offer.Latest = r.info.Versions[0].SemVer.String()
	}
	if r.vulnerable {
		// The list needs only to know that restore reports a vulnerability
		// for the row; the detail panel reads the advisories themselves.
		row.Advisories = []ecosystem.Advisory{{Title: "reported by NuGet audit"}}
	}
	if r.deprecated {
		row.Deprecated = "deprecated"
		if r.deprecation != nil && r.deprecation.PackageDeprecation != nil && r.deprecation.Message != "" {
			row.Deprecated = r.deprecation.Message
		}
	}
	for _, u := range r.unusable {
		row.Unusable = append(row.Unusable, model.Unusable{Version: u.version, Project: u.project})
	}
	for _, req := range r.updateRequirements {
		row.Blockers = append(row.Blockers, model.Blocker{Name: req.packageID, Requested: req.requested, Minimum: req.minimum.String()})
	}
	row.CurrentPublished = nugetPublished(r.info, effective)
	switch {
	case r.latestCompatible != nil:
		row.TargetPublished = r.latestCompatible.Published
	case r.latestStable != nil:
		row.TargetPublished = r.latestStable.Published
	case r.info != nil && len(r.info.Versions) > 0:
		row.TargetPublished = r.info.Versions[0].Published
	}
	if r.err != nil {
		row.State, row.Problem = model.Failed, r.err.Error()
	}
	switch {
	case r.loading && (r.info != nil || r.err != nil):
		// A package fetched again keeps the place its earlier answer gave
		// it in the status sort.
		row.Held = row.Rank() + 1
		row.State = model.Loading
	case r.loading, r.info == nil && r.err == nil && r.latestCompatible == nil && r.latestStable == nil && r.updateTarget == nil:
		// No answer yet: no metadata, no error, and no versions.
		row.State = model.Loading
	}
	return row
}

// nugetPublished is when the feed published version, or zero.
func nugetPublished(info *PackageInfo, version SemVer) time.Time {
	if info == nil {
		return time.Time{}
	}
	key := version.VersionKey()
	for _, v := range info.Versions {
		if v.SemVer.VersionKey() == key {
			return v.Published
		}
	}
	return time.Time{}
}
