package cargo

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sync"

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
// For a name the project declares, that requirement moves to version: the
// declared crates that leave it out count too (caps), and the index files it
// takes to tell are fetched.
func (a *Adapter) AddLimits(ctx context.Context, project ecosystem.Project, name, version, _ string, _ bool) ([]ecosystem.Blocker, []ecosystem.ReadFailure) {
	source := a.sourceFor(filepath.Dir(project.Manifest), &depEntry{registry: a.defaultRegistry(filepath.Dir(project.Manifest))})
	spec, read := version, a.cachedCrate
	declared := slices.IndexFunc(project.Dependencies, func(d ecosystem.Dependency) bool { return d.Name == name && d.Source != "" })
	if declared >= 0 {
		d := project.Dependencies[declared]
		source, read = d.Source, a.readCrate
		if moved, ok := (Versioning{}).Rewrite(d.EffectiveSpec, version); ok {
			spec = moved
		}
	}
	versions, _ := read(ctx, source, name)
	at := slices.IndexFunc(versions, func(iv indexVersion) bool { return iv.raw == version })
	if at < 0 {
		return nil, nil
	}
	out, unread := clashes(ctx, project, source, versions[at], read)
	written, err := parseReq(spec)
	if err == nil && len(out) > 0 {
		for _, iv := range versions {
			if !iv.yanked && written.matches(iv.v) && compareVersions(iv.v, versions[at].v) > 0 {
				if later, _ := clashes(ctx, project, source, iv, read); len(later) == 0 {
					out = nil
					break
				}
			}
		}
	}
	if err == nil && declared >= 0 {
		caps, failed := a.caps(ctx, project, source, name, written, versions)
		out, unread = append(out, caps...), append(unread, failed...)
	}
	return out, unread
}

// caps are the declarations of project whose every version their requirement
// allows needs name, whose versions are versions, where want leaves it out.
// Cargo.lock says which of them need name at all; without one any may.
func (a *Adapter) caps(ctx context.Context, project ecosystem.Project, source, name string, want req, versions []indexVersion) (out []ecosystem.Blocker, unread []ecosystem.ReadFailure) {
	var needs map[string]bool
	if project.Lockfile != "" {
		if g, err := a.lockGraph(project); err == nil {
			needs = map[string]bool{}
			for _, node := range g.Nodes {
				if slices.ContainsFunc(node.Requires, func(e ecosystem.Edge) bool { return g.Nodes[e.Node].Name == name }) {
					needs[node.Name] = true
				}
			}
		}
	}
	type answer struct {
		blocker *ecosystem.Blocker
		err     error
	}
	answers := make([]answer, len(project.Dependencies))
	var wg sync.WaitGroup
	for i, d := range project.Dependencies {
		have, err := parseReq(d.EffectiveSpec)
		if err != nil || d.Name == name || d.Source == "" || needs != nil && !needs[d.Name] {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			others, err := a.readCrate(ctx, d.Source, d.Name)
			if err != nil {
				answers[i].err = err
				return
			}
			allows := ""
			for _, iv := range others {
				if iv.yanked || !have.matches(iv.v) {
					continue
				}
				spec := leavesOut(iv, d.Source == source, name, want, versions)
				if spec == "" {
					return // Cargo can take this one
				}
				allows = spec
			}
			if allows != "" {
				answers[i].blocker = &ecosystem.Blocker{Dep: i, Requested: d.EffectiveSpec, Limit: name + " " + allows}
			}
		}()
	}
	wg.Wait()
	for i, answer := range answers {
		if answer.blocker != nil {
			out = append(out, *answer.blocker)
		}
		if answer.err != nil && ctx.Err() == nil {
			unread = append(unread, ecosystem.ReadFailure{Name: project.Dependencies[i].Name, Err: answer.err})
		}
	}
	return out, unread
}

// leavesOut is the requirement of iv on name, whose versions are versions,
// that Cargo cannot resolve beside want, or "". sameSource is set when iv and
// name come from one registry.
func leavesOut(iv indexVersion, sameSource bool, name string, want req, versions []indexVersion) string {
	for _, need := range iv.deps {
		crate := need.Name
		if need.Package != "" {
			crate = need.Package
		}
		if crate != name || need.Optional || need.Kind == "dev" || need.Registry != nil || !sameSource {
			continue
		}
		if r, err := parseReq(need.Req); err == nil && exclusive(want, r, versions) {
			return need.Req
		}
	}
	return ""
}

// crateReader gives the versions of a crate of source.
type crateReader func(ctx context.Context, source, name string) ([]indexVersion, error)

// clashes are the declarations of project that no resolution keeps beside iv,
// a crate of source, and the declared crates it needs that read has no index
// file of.
func clashes(ctx context.Context, project ecosystem.Project, source string, iv indexVersion, read crateReader) (out []ecosystem.Blocker, unread []ecosystem.ReadFailure) {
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
			versions, err := read(ctx, source, crate)
			if err != nil {
				unread = append(unread, ecosystem.ReadFailure{Name: crate, Err: err})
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

// readCrate are the versions of name in source, fetched when they are not
// read yet.
func (a *Adapter) readCrate(ctx context.Context, source, name string) ([]indexVersion, error) {
	info := a.registryFor(source)
	if info.index == "" {
		return nil, errors.New(info.err)
	}
	return a.crate(ctx, info, name)
}

// cachedCrate are the versions of name already read from source.
func (a *Adapter) cachedCrate(ctx context.Context, source, name string) ([]indexVersion, error) {
	info, path := a.registryFor(source), indexPath(name)
	if info.index == "" || path == "" {
		return nil, errNoIndexFile
	}
	auth, err := a.authFor(ctx, info)
	if err != nil {
		return nil, errNoIndexFile
	}
	file, ok := a.crates.Peek(fetch.Key(fetch.Request{URL: info.index + path, Auth: auth, MaxBody: maxIndexFile}))
	if !ok || file.versions == nil {
		return nil, errNoIndexFile
	}
	return file.versions, nil
}
