package cargo

import (
	"context"
	"errors"
	"path/filepath"
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
)

var _ ecosystem.AddLimiter = (*Adapter)(nil)

// AddLimits are the declarations of project that Cargo cannot resolve beside
// name at version: version needs another release of a declared crate than the
// requirement allows, in the one SemVer-compatible series both name, of which
// Cargo takes one version. There are none when a newer version the written
// requirement allows has none, which Cargo then takes. It reads the index
// files Package and Assess fetched, and does not judge optional dependencies.
func (a *Adapter) AddLimits(ctx context.Context, project ecosystem.Project, name, version, _ string, _ bool) ([]ecosystem.Blocker, []ecosystem.ReadFailure) {
	source := a.sourceFor(filepath.Dir(project.Manifest), &depEntry{registry: a.defaultRegistry(filepath.Dir(project.Manifest))})
	versions := a.cachedCrate(ctx, source, name)
	at := slices.IndexFunc(versions, func(iv indexVersion) bool { return iv.raw == version })
	if at < 0 {
		return nil, nil
	}
	out, unread := a.clashes(ctx, project, source, versions[at])
	if written, err := parseReq(version); err == nil && len(out) > 0 {
		for _, iv := range versions {
			if !iv.yanked && written.matches(iv.v) && compareVersions(iv.v, versions[at].v) > 0 {
				if clashes, _ := a.clashes(ctx, project, source, iv); len(clashes) == 0 {
					return nil, nil
				}
			}
		}
	}
	return out, unread
}

// clashes are the declarations of project that no resolution keeps beside iv,
// a crate of source, and the declared crates it needs whose index file is not
// read.
func (a *Adapter) clashes(ctx context.Context, project ecosystem.Project, source string, iv indexVersion) (out []ecosystem.Blocker, unread []ecosystem.ReadFailure) {
	for _, need := range iv.deps {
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
			have, err := parseReq(d.EffectiveSpec)
			if err != nil {
				continue
			}
			versions := a.cachedCrate(ctx, source, crate)
			if versions == nil {
				unread = append(unread, ecosystem.ReadFailure{Name: crate, Err: errNoIndexFile})
			} else if exclusive(have, want, versions) {
				out = append(out, ecosystem.Blocker{Dep: i, Requested: d.EffectiveSpec, Minimum: need.Req})
			}
		}
	}
	return out, unread
}

var errNoIndexFile = errors.New("its registry gave no answer")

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
