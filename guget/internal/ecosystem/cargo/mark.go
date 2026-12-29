package cargo

import (
	"context"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

var _ ecosystem.VersionMarker = (*Adapter)(nil)

// MarkVersions asks OSV once about a crates.io crate; one from any other
// registry is private and never sent, as in Assess. Compat is Package's own.
func (a *Adapter) MarkVersions(ctx context.Context, _ ecosystem.Project, dep ecosystem.Dependency, info ecosystem.PackageInfo) ecosystem.PackageInfo {
	if why := a.uncheckedReason(dep); why != "" {
		info.AdvisoryErr = why
		return info
	}
	found, err := a.osv.Affecting(ctx, osv.EcosystemCargo, dep.Name, ecosystem.VersionNames(info.Versions), Versioning{}.Compare)
	if err != nil {
		info.AdvisoryErr = shortErr(ctx, err)
		return info
	}
	info.Versions = ecosystem.WithAdvisories(info.Versions, found)
	return info
}

// uncheckedReason says why dep's name is not sent to OSV, or "" when it may
// be: only a crate from crates.io is known to be public.
func (a *Adapter) uncheckedReason(dep ecosystem.Dependency) string {
	if dep.Source == "" {
		return ecosystem.NotChecked + "not a registry's crate"
	}
	if info := a.registryFor(dep.Source); !info.cratesIO {
		return ecosystem.NotChecked + "crate comes from " + info.label
	}
	return ""
}
