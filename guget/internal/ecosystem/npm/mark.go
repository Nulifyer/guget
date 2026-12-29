package npm

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

var _ ecosystem.VersionMarker = (*Adapter)(nil)

// MarkVersions asks the registry's bulk advisory endpoint about every version
// in one request, and OSV when that fails and the package is one Assess would
// name to it (publicPackage). Compat is Package's own.
func (a *Adapter) MarkVersions(ctx context.Context, project ecosystem.Project, dep ecosystem.Dependency, info ecosystem.PackageInfo) ecosystem.PackageInfo {
	if dep.Source == "" {
		info.AdvisoryErr = ecosystem.NotChecked + "not installed from a registry"
		return info
	}
	cfg := a.client.projectConfig(project)
	names := ecosystem.VersionNames(info.Versions)
	found, err := a.Registry().affecting(ctx, cfg, dep.Source, dep.Name, names, publicPackage(cfg, dep.Source, dep.Name))
	if err != "" {
		info.AdvisoryErr = err
		return info
	}
	info.Versions = ecosystem.WithAdvisories(info.Versions, found)
	return info
}

// AuditVersions is Audit for every version of one package: the advisories of
// each of versions, or why there are none, as an AdvisoryErr. name must be
// known to be public.
func (r *Registry) AuditVersions(ctx context.Context, manifest, name string, versions []string) ([][]ecosystem.Advisory, string) {
	cfg := r.client.config(filepath.Dir(manifest), flavorNPM)
	return r.affecting(ctx, cfg, cfg.registry, name, versions, true)
}

// affecting is the advisories of each of versions of name, from registry or,
// when it fails and public is set, from OSV. problem is an AdvisoryErr.
func (r *Registry) affecting(ctx context.Context, cfg *registryConfig, registry, name string, versions []string, public bool) (found [][]ecosystem.Advisory, problem string) {
	bulk, err := r.client.advisories(ctx, registry, cfg.authorization(registry), map[string][]string{name: versions})
	switch {
	case err == nil:
		found = make([][]ecosystem.Advisory, len(versions))
		for i, version := range versions {
			found[i] = matchAdvisories(bulk[name], version, nil)
		}
		return found, ""
	case ctx.Err() != nil:
		return nil, ctx.Err().Error()
	case !public || r.osv == nil:
		return nil, unshared(registry, err)
	}
	found, osvErr := r.osv.Affecting(ctx, osv.EcosystemNPM, name, versions, Versioning{}.Compare)
	if osvErr != nil {
		return nil, fmt.Sprintf("%v; %v", err, osvErr)
	}
	return found, ""
}
