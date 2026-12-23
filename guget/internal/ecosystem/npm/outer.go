package npm

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// outerWorkspace are the files that make a directory above root a
// workspace one of manifests, package.json files in root, is a member of:
// its package.json, its pnpm-workspace.yaml, or both. It is empty when
// there is none, or when root is a workspace root itself.
func outerWorkspace(root string, manifests []string) []string {
	if len(manifests) == 0 || !filepath.IsAbs(root) {
		return nil
	}
	if _, members := workspaceAt(root); members != nil {
		return nil
	}
	for dir := filepath.Dir(root); ; dir = filepath.Dir(dir) {
		files, members := workspaceAt(dir)
		if slices.ContainsFunc(members, func(member string) bool { return slices.Contains(manifests, member) }) {
			return files
		}
		if dir == filepath.Dir(dir) {
			return nil
		}
	}
}

// workspaceAt are the files that make dir a workspace root and the
// package.json files of its members, nil when it is none.
func workspaceAt(dir string) (files, members []string) {
	var patterns []string
	manifest := filepath.Join(dir, "package.json")
	if m, err := readManifest(manifest); err == nil {
		files, patterns = append(files, manifest), m.workspaces().Packages
	}
	workspace := filepath.Join(dir, "pnpm-workspace.yaml")
	if data, err := os.ReadFile(workspace); err == nil {
		files = append(files, workspace)
		if packages := parseYAMLite(data).get("packages"); packages != nil {
			patterns = packages.items
		}
	}
	if len(patterns) == 0 {
		return nil, nil
	}
	return files, append([]string{}, expandWorkspaceGlobs(dir, patterns)...)
}

// within reports whether path is in dir.
func within(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// nodeFor is projectNode for one dependency of project. A version from an
// entry of the workspace, such as a catalog's, is also that of the members
// outside the directory Load read (outerWorkspace), which no caller sees:
// the oldest Node.js any of them declares counts.
func (a *Adapter) nodeFor(project ecosystem.Project, dep ecosystem.Dependency) *nodeFloor {
	node := projectNode(project)
	if dep.VersionOwner == project.Manifest || dep.VersionOwner == "" {
		return node
	}
	a.mu.Lock()
	outside := a.outside
	a.mu.Unlock()
	for _, other := range outside {
		if !slices.ContainsFunc(other.Dependencies, func(d ecosystem.Dependency) bool {
			return d.Name == dep.Name && d.VersionOwner == dep.VersionOwner && d.VersionRef == dep.VersionRef
		}) {
			continue
		}
		if floor := projectNode(other); floor != nil && (node == nil || npmsemver.Compare(floor.oldest, node.oldest) < 0) {
			floor.of = other.Name
			node = floor
		}
	}
	return node
}
