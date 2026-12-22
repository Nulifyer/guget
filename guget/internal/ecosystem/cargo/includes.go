package cargo

import (
	"path/filepath"
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// setLockIncludes sets each project's LockIncludes: the manifests of the
// other projects whose package its Cargo.lock lists as a path package,
// reached through path dependencies, directly or through another. A
// workspace's own members share its Cargo.lock and are left out. Cargo
// resolves a path package outside the workspace without its
// dev-dependencies, so the walk does not follow them there.
func setLockIncludes(projects []ecosystem.Project, locks []*lockfile, load func(string) *manifest, memberOf map[string]*workspace) {
	at := map[string]int{}
	for i, p := range projects {
		at[p.Manifest] = i
	}
	// The members of a workspace walk the same manifests.
	type walked struct {
		path    string
		outside bool
	}
	deps := map[walked][]string{}
	pathDepsOf := func(m *manifest, path string, outside bool) []string {
		key := walked{path, outside}
		out, ok := deps[key]
		if !ok {
			out = pathDeps(m, memberOf, outside)
			deps[key] = out
		}
		return out
	}
	for i := range projects {
		p := &projects[i]
		if p.Lockfile == "" || locks[i] == nil {
			continue
		}
		local := map[string]bool{}
		for _, pkg := range locks[i].Package {
			if pkg.Source == "" {
				local[pkg.Name] = true
			}
		}
		member := func(path string) bool {
			j, ok := at[path]
			return ok && projects[j].Lockfile == p.Lockfile
		}
		seen := map[string]bool{p.Manifest: true}
		queue := []string{p.Manifest}
		for len(queue) > 0 {
			current := queue[0]
			queue = queue[1:]
			m := load(current)
			if m == nil || !m.hasPackage {
				continue
			}
			for _, target := range pathDepsOf(m, current, !member(current)) {
				if seen[target] {
					continue
				}
				seen[target] = true
				queue = append(queue, target)
				tm := load(target)
				if _, ok := at[target]; !ok || member(target) || tm == nil || !tm.hasPackage || !local[tm.name] {
					continue
				}
				if !slices.Contains(p.LockIncludes, target) {
					p.LockIncludes = append(p.LockIncludes, target)
				}
			}
		}
	}
}

// pathDeps are the manifests m depends on by path, an inherited
// declaration's path taken from its workspace root; for a package outside
// the lockfile's workspace, not those of its dev-dependencies.
func pathDeps(m *manifest, memberOf map[string]*workspace, outside bool) []string {
	var out []string
	for _, entry := range m.deps {
		if outside && entry.kind == "dev-dependencies" {
			continue
		}
		dir, path := filepath.Dir(m.path), entry.path
		if entry.workspace {
			root := m
			if ws := memberOf[m.path]; ws != nil {
				root = ws.root
			}
			path = ""
			for _, wd := range root.wsDeps {
				if wd.key == entry.key {
					dir, path = filepath.Dir(root.path), wd.path
					break
				}
			}
		}
		if path != "" {
			out = append(out, filepath.Join(dir, filepath.FromSlash(path), "Cargo.toml"))
		}
	}
	return out
}
