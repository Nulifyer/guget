package cargo

import (
	"context"
	"path/filepath"
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
)

var _ ecosystem.AddLimiter = (*Adapter)(nil)

// AddLimits are the declarations of project that Cargo cannot resolve beside
// name at version: version needs another release of a declared crate than the
// requirement allows, in the one SemVer-compatible series both name, of which
// Cargo takes one version. It reads the index files Package and Assess
// fetched, and does not judge optional dependencies.
func (a *Adapter) AddLimits(ctx context.Context, project ecosystem.Project, name, version, _ string, _ bool) ([]ecosystem.Blocker, []ecosystem.ReadFailure) {
	source := a.sourceFor(filepath.Dir(project.Manifest), &depEntry{registry: a.defaultRegistry(filepath.Dir(project.Manifest))})
	versions := a.cachedCrate(ctx, source, name)
	at := slices.IndexFunc(versions, func(iv indexVersion) bool { return iv.raw == version })
	if at < 0 {
		return nil, nil
	}
	var out []ecosystem.Blocker
	for _, need := range versions[at].deps {
		if need.Optional || need.Kind == "dev" || need.Registry != nil {
			continue
		}
		crate := need.Name
		if need.Package != "" {
			crate = need.Package
		}
		want, err := parseReq(need.Req)
		if err != nil {
			continue
		}
		for i, d := range project.Dependencies {
			if d.Name != crate || d.Source != source {
				continue
			}
			if have, err := parseReq(d.EffectiveSpec); err == nil && exclusive(have, want, a.cachedCrate(ctx, source, crate)) {
				out = append(out, ecosystem.Blocker{Dep: i, Requested: d.EffectiveSpec, Minimum: need.Req})
			}
		}
	}
	return out, nil
}

// exclusive reports whether Cargo can take neither one of versions for both
// have and want, nor one for each: they allow different versions of a single
// series.
func exclusive(have, want req, versions []indexVersion) bool {
	var haves, wants []string
	for _, iv := range versions {
		if iv.yanked {
			continue
		}
		series, had := (&pkgSummary{v: iv.v}).slot(), have.matches(iv.v)
		if had {
			haves = append(haves, series)
		}
		if want.matches(iv.v) {
			if had {
				return false
			}
			wants = append(wants, series)
		}
	}
	all := slices.Compact(slices.Sorted(slices.Values(slices.Concat(haves, wants))))
	return len(haves) > 0 && len(wants) > 0 && len(all) == 1
}

// cachedCrate are the versions of name already read from source, or nil.
func (a *Adapter) cachedCrate(ctx context.Context, source, name string) []indexVersion {
	info, path := a.registryFor(source), indexPath(name)
	if info.index == "" || path == "" {
		return nil
	}
	auth, err := a.authFor(ctx, info)
	if err != nil {
		return nil
	}
	file, _ := a.crates.Peek(fetch.Key(fetch.Request{URL: info.index + path, Auth: auth, MaxBody: maxIndexFile}))
	return file.versions
}
