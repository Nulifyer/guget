package cargo

import (
	"os"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/toml"
)

// lockfile is the part of Cargo.lock guget reads.
type lockfile struct {
	Package []lockPackage `toml:"package"`
}

type lockPackage struct {
	Name         string   `toml:"name"`
	Version      string   `toml:"version"`
	Source       string   `toml:"source"`
	Dependencies []string `toml:"dependencies"`
}

func readLock(path string) (*lockfile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return decodeLock(data)
}

func decodeLock(data []byte) (*lockfile, error) {
	var lock lockfile
	if err := toml.Decode(data, &lock); err != nil {
		return nil, err
	}
	return &lock, nil
}

// LockedVersion is the version data, the content of project's Cargo.lock,
// holds for project.Dependencies[index] declared as spec, or "" for a crate
// from no registry.
func (a *Adapter) LockedVersion(project ecosystem.Project, index int, spec string, data []byte) string {
	d := project.Dependencies[index]
	if d.Source == "" {
		return ""
	}
	lock, err := decodeLock(data)
	if err != nil {
		return ""
	}
	return lock.resolved(project.Name, d.Name, fromRegistry, spec)
}

// sourceKind classifies where a dependency comes from, as Cargo.lock's
// source field records it.
type sourceKind int

const (
	fromRegistry sourceKind = iota
	fromPath
	fromGit
)

func (k sourceKind) matches(source string) bool {
	switch k {
	case fromPath:
		return source == ""
	case fromGit:
		return strings.HasPrefix(source, "git+")
	}
	return strings.HasPrefix(source, "registry+") || strings.HasPrefix(source, "sparse+")
}

// resolved finds the locked version of crate for the package named owner
// (empty for a virtual workspace root). The owner's own lock entry lists
// the versions it depends on; without one, every locked version of crate
// is a candidate. Of the candidates, the highest that satisfies spec wins.
// When none does (the manifest changed after the lock was written) a lone
// candidate is still the installed version.
func (l *lockfile) resolved(owner, crate string, kind sourceKind, spec string) string {
	if l == nil {
		return ""
	}
	var candidates []lockPackage
	for _, p := range l.Package {
		if p.Name == crate && kind.matches(p.Source) {
			candidates = append(candidates, p)
		}
	}
	if owner != "" && len(candidates) > 1 {
		if listed := l.listedVersions(owner, crate); listed != nil {
			var narrowed []lockPackage
			for _, c := range candidates {
				if listed[c.Version] {
					narrowed = append(narrowed, c)
				}
			}
			if len(narrowed) > 0 {
				candidates = narrowed
			}
		}
	}
	r, rerr := parseReq(spec)
	best, bestV := "", version{}
	for _, c := range candidates {
		v, err := parseVersion(c.Version)
		if err != nil || (rerr == nil && !r.matches(v)) {
			continue
		}
		if best == "" || compareVersions(v, bestV) > 0 {
			best, bestV = c.Version, v
		}
	}
	if best == "" && len(candidates) == 1 {
		best = candidates[0].Version
	}
	return best
}

// listedVersions is the set of crate's versions that the local package
// owner depends on, from its "name version (source)" dependency entries,
// or nil when the lock does not say.
func (l *lockfile) listedVersions(owner, crate string) map[string]bool {
	for _, p := range l.Package {
		if p.Name != owner || p.Source != "" {
			continue
		}
		var out map[string]bool
		for _, dep := range p.Dependencies {
			fields := strings.Fields(dep)
			if len(fields) < 2 || fields[0] != crate {
				continue
			}
			if out == nil {
				out = map[string]bool{}
			}
			out[fields[1]] = true
		}
		return out
	}
	return nil
}
