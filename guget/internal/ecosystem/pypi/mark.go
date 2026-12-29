package pypi

import (
	"context"
	"fmt"
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

var _ ecosystem.VersionMarker = (*Adapter)(nil)

// MarkVersions asks OSV once about a package Assess would name to it: one no
// index but PyPI could supply (unchecked). Compat is Package's own; the Python
// a version needs comes from the page Package read.
func (a *Adapter) MarkVersions(ctx context.Context, project ecosystem.Project, dep ecosystem.Dependency, info ecosystem.PackageInfo) ecosystem.PackageInfo {
	info.Versions = a.pythonReasons(ctx, project, info)
	indexes := a.candidates(project, dep)
	if !slices.ContainsFunc(project.Dependencies, func(d ecosystem.Dependency) bool {
		return d.Source != "" && normalize(d.Name) == normalize(dep.Name)
	}) {
		indexes = a.indexesFor(project, dep.Name)
	}
	names := make([]string, len(info.Versions))
	for i, pv := range info.Versions {
		names[i] = pv.Version
		if v, err := ParseVersion(pv.Version); err == nil {
			names[i] = v.String()
		}
	}
	if len(names) == 0 {
		return info
	}
	if why := unchecked(dep, names[0], indexes); why != "" {
		info.AdvisoryErr = why
		return info
	}
	found, err := a.osv.Affecting(ctx, osv.EcosystemPyPI, normalize(dep.Name), names, Versioning{}.Compare)
	if err != nil {
		info.AdvisoryErr = errorText(err)
		return info
	}
	info.Versions = ecosystem.WithAdvisories(info.Versions, found)
	return info
}

// pythonReasons is info's versions with the Python each Incompatible one
// needs as its Reason.
func (a *Adapter) pythonReasons(ctx context.Context, project ecosystem.Project, info ecosystem.PackageInfo) []ecosystem.PublishedVersion {
	rules := a.rulesFor(project)
	if rules.python == nil || !slices.ContainsFunc(info.Versions, func(pv ecosystem.PublishedVersion) bool { return pv.Compat == ecosystem.Incompatible }) {
		return info.Versions
	}
	r := a.lookup(ctx, normalize(info.Name), a.indexesFor(project, info.Name), rules.merge)
	if r.err != nil {
		return info.Versions
	}
	needs := map[string]string{}
	for _, f := range r.page.files {
		if f.requiresPython != "" && !f.yanked {
			needs[f.version] = f.requiresPython
		}
	}
	out := slices.Clone(info.Versions)
	for i, pv := range out {
		v, err := ParseVersion(pv.Version)
		if err != nil || pv.Compat != ecosystem.Incompatible || needs[v.String()] == "" {
			continue
		}
		out[i].Reason = fmt.Sprintf("%s needs Python %s, but this project supports Python %s.", pv.Version, needs[v.String()], rules.python)
	}
	return out
}
