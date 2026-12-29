package libman

import (
	"context"

	"github.com/nulifyer/guget/internal/ecosystem"
)

var _ ecosystem.VersionMarker = (*Adapter)(nil)

// MarkVersions looks up the advisories of the npm package dep is matched to,
// as Assess does, for the libraries it may ask about (auditable). LibMan has
// no data on what a project can use.
func (a *Adapter) MarkVersions(ctx context.Context, project ecosystem.Project, dep ecosystem.Dependency, info ecosystem.PackageInfo) ecosystem.PackageInfo {
	if dep.Kind == "" { // a new library, whose Source is the API that listed it
		dep.Resolved = "new"
		switch dep.Source {
		case a.cdnjsAPI:
			dep.Source = ProviderCdnjs
		case a.jsdelivrAPI:
			dep.Source = ProviderJsDelivr
		default:
			dep.Source = ProviderUnpkg
		}
	}
	switch {
	case !a.auditable(dep):
		info.AdvisoryErr = ecosystem.NotChecked + skipReason(dep)
		return info
	case a.npm == nil:
		info.AdvisoryErr = ecosystem.NotChecked + "no npm registry is configured for advisories"
		return info
	}
	npmName := ""
	if dep.Source == ProviderCdnjs {
		if doc, err := a.cdnjsLibrary(ctx, dep.Name); err == nil {
			npmName = doc.npmName()
		}
	}
	found, problem := a.npm.AuditVersions(ctx, project.Manifest, advisoryName(dep, npmName), ecosystem.VersionNames(info.Versions))
	if problem != "" {
		info.AdvisoryErr = problem
		return info
	}
	info.Versions = ecosystem.WithAdvisories(info.Versions, found)
	return info
}
