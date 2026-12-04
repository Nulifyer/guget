package npm

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// pnpmPatch is one patchedDependencies entry.
type pnpmPatch struct {
	key, file, owner string
}

// pnpmPatches reads the patchedDependencies of the pnpm workspace rooted at
// rootDir and whether allowUnusedPatches is set. pnpm 11 reads both from
// pnpm-workspace.yaml; pnpm 10 also from the pnpm field of package.json,
// where allowUnusedPatches was called allowNonAppliedPatches.
func pnpmPatches(rootDir string, modern bool) (patches []pnpmPatch, allowUnused bool) {
	wsPath := filepath.Join(rootDir, "pnpm-workspace.yaml")
	if data, err := os.ReadFile(wsPath); err == nil {
		doc := parseYAMLite(data)
		if node := doc.get("patchedDependencies"); node != nil && node.isMap {
			for _, key := range node.keys {
				patches = append(patches, pnpmPatch{key: key, file: node.values[key].scalar, owner: wsPath})
			}
		}
		allowUnused = doc.str("allowUnusedPatches") == "true"
	}
	if modern {
		return patches, allowUnused
	}
	manifest := filepath.Join(rootDir, "package.json")
	data, err := os.ReadFile(manifest)
	if err != nil {
		return patches, allowUnused
	}
	var m struct {
		Pnpm struct {
			PatchedDependencies    map[string]string `json:"patchedDependencies"`
			AllowUnusedPatches     bool              `json:"allowUnusedPatches"`
			AllowNonAppliedPatches bool              `json:"allowNonAppliedPatches"`
		} `json:"pnpm"`
	}
	if json.Unmarshal(data, &m) == nil {
		for key, file := range m.Pnpm.PatchedDependencies {
			patches = append(patches, pnpmPatch{key: key, file: file, owner: manifest})
		}
		allowUnused = allowUnused || m.Pnpm.AllowUnusedPatches || m.Pnpm.AllowNonAppliedPatches
	}
	return patches, allowUnused
}

// checkPnpmPatches refuses to move dep of a pnpm project from its installed
// version to version when a patchedDependencies entry for that installed
// version (an exact "name@1.2.3" or a range "name@^1.2.0" the new version
// leaves) would then patch nothing: pnpm install fails on an unused patch
// unless allowUnusedPatches is set. A patch keyed by the bare name applies
// to every version and stays in use. Another importer or package in the
// lockfile that still installs the old version keeps the patch in use.
func checkPnpmPatches(project ecosystem.Project, dep ecosystem.Dependency, version string) error {
	if project.Tool != "pnpm" || dep.Resolved == "" || dep.Resolved == version {
		return nil
	}
	rootDir := filepath.Dir(project.Manifest)
	if project.Lockfile != "" {
		rootDir = filepath.Dir(project.Lockfile)
	} else if project.WorkspaceRoot != "" {
		rootDir = filepath.Dir(project.WorkspaceRoot)
	}
	patches, allowUnused := pnpmPatches(rootDir, pnpmMajor(project) >= 11)
	if allowUnused || len(patches) == 0 {
		return nil
	}
	resolved, err := npmsemver.Parse(dep.Resolved)
	if err != nil {
		return nil
	}
	next, err := npmsemver.Parse(version)
	if err != nil {
		return nil
	}
	for _, patch := range patches {
		name, versions := splitDescriptor(patch.key)
		if name != dep.Name || versions == "" {
			continue
		}
		r, err := npmsemver.ParseRange(versions)
		if err != nil || !r.Satisfies(resolved) || r.Satisfies(next) {
			continue
		}
		if stillInstalled(project, dep.Name, dep.Resolved) {
			return nil
		}
		owner, _ := filepath.Rel(filepath.Dir(project.Manifest), patch.owner)
		return fmt.Errorf("%s patches %s with %s; updating %s to %s leaves that patch unused, and pnpm install then fails. Make the patch for %s@%s with pnpm patch, or set allowUnusedPatches: true",
			filepath.ToSlash(owner), patch.key, patch.file, dep.Name, version, dep.Name, version)
	}
	return nil
}

// stillInstalled reports whether project's pnpm lockfile installs name at
// version for anything other than project's own declaration: another
// importer, or a package that depends on it.
func stillInstalled(project ecosystem.Project, name, version string) bool {
	if filepath.Base(project.Lockfile) != "pnpm-lock.yaml" {
		return false
	}
	data, err := os.ReadFile(project.Lockfile)
	if err != nil {
		return false
	}
	doc := parseYAMLite(data)
	self, _ := filepath.Rel(filepath.Dir(project.Lockfile), filepath.Dir(project.Manifest))
	self = filepath.ToSlash(self)
	at := func(v string) string {
		if paren := strings.IndexByte(v, '('); paren > 0 {
			v = v[:paren]
		}
		return v
	}
	if importers := doc.get("importers"); importers != nil && importers.isMap {
		for _, key := range importers.keys {
			if key == self {
				continue
			}
			for _, section := range dependencySections {
				if at(importers.str(key, section, name, "version")) == version {
					return true
				}
			}
		}
	}
	for _, block := range []string{"snapshots", "packages"} {
		node := doc.get(block)
		if node == nil || !node.isMap {
			continue
		}
		for _, key := range node.keys {
			for _, section := range []string{"dependencies", "optionalDependencies"} {
				if at(node.str(key, section, name)) == version {
					return true
				}
			}
		}
	}
	return false
}
