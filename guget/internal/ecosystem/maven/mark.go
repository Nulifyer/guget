package maven

import (
	"context"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

var _ ecosystem.VersionMarker = (*Adapter)(nil)

// MarkVersions asks OSV once about an artifact a public repository answers
// for, as Assess decides it, and judges the versions newer than the declared
// one against the project's Java release (assessJava).
func (a *Adapter) MarkVersions(ctx context.Context, project ecosystem.Project, dep ecosystem.Dependency, info ecosystem.PackageInfo) ecosystem.PackageInfo {
	info.Versions = a.assessJava(ctx, project, dep, info)
	ctx = withProxy(ctx, a.proxyFor(project))
	group, artifact, repos, err := a.packageRepos(project, dep.Name)
	if err != nil {
		info.AdvisoryErr = ecosystem.NotChecked + err.Error()
		return info
	}
	from, err := a.lookup(ctx, group, artifact, repos, a.credsFor(project))
	if err != nil {
		info.AdvisoryErr = err.Error()
		return info
	}
	if why := a.uncheckedReason(dep, from.repoOf(dep.Resolved)); why != "" {
		info.AdvisoryErr = why
		return info
	}
	found, err := a.osv.Affecting(ctx, osv.EcosystemMaven, dep.Name, ecosystem.VersionNames(info.Versions), Versioning{}.Compare)
	if err != nil {
		info.AdvisoryErr = err.Error()
		return info
	}
	info.Versions = ecosystem.WithAdvisories(info.Versions, found)
	return info
}
