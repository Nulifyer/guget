package npm

import (
	"net/url"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// sectionRoles maps package.json sections to shared roles; dependencies are
// RoleRuntime.
var sectionRoles = map[string]ecosystem.Role{
	"devDependencies":      ecosystem.RoleDev,
	"peerDependencies":     ecosystem.RolePeer,
	"optionalDependencies": ecosystem.RoleOptional,
}

// catalogRef names the catalog entry that holds pkg's version: the package
// name for the default catalog, "<catalog>/<package>" for a named one.
func catalogRef(catalog, pkg string) string {
	if catalog == "" || catalog == "default" {
		return pkg
	}
	return catalog + "/" + pkg
}

// projectInputs lists the files whose change alters what Load reports for
// project in dir, whose lockfile and workspace live in lockDir: the
// manifest, every lockfile name detection looks for, the workspace root's
// package.json and pnpm-workspace.yaml (workspace members, catalogs,
// overrides), and the registry configuration the project's tool reads,
// including files that do not exist yet.
func (a *Adapter) projectInputs(project ecosystem.Project, dir, lockDir string) []string {
	seen := map[string]bool{}
	add := func(paths ...string) {
		for _, p := range paths {
			if p != "" {
				seen[p] = true
			}
		}
	}
	add(project.Manifest, project.Lockfile, project.WorkspaceRoot)
	for _, candidate := range lockfileNames {
		add(filepath.Join(lockDir, candidate.name))
	}
	add(filepath.Join(lockDir, "package.json"), filepath.Join(lockDir, "pnpm-workspace.yaml"))
	if project.Tool == "deno" {
		add(filepath.Join(lockDir, "deno.json"), filepath.Join(lockDir, "deno.jsonc"))
	}
	if project.Tool == "pnpm" {
		// The hooks pnpm loads to resolve, which the detail names.
		add(filepath.Join(lockDir, ".pnpmfile.cjs"), filepath.Join(lockDir, ".pnpmfile.mjs"))
	}
	add(a.client.configInputs(dir, a.client.configFlavor(project))...)
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func (a *Adapter) Info() ecosystem.Info {
	return ecosystem.Info{
		DisplayName: "npm",
		Manifests:   []string{"package.json", "pnpm-workspace.yaml"},
		Registries:  map[string]string{"registry.npmjs.org": "npmjs", "registry.yarnpkg.com": "yarnpkg"},
		// u is the newest version engines.node allows, as npm-check-updates
		// would pick it; an update inside the range is npm update's move.
		UpdatePastSpec: true,
	}
}

// PackageURL is the package's page on npmjs.com when it comes from npm's
// public registry, and empty otherwise: a package from a private registry
// may share its name with an unrelated public one.
func (a *Adapter) PackageURL(dep ecosystem.Dependency) string {
	if !isPublicRegistry(dep.Source) {
		return ""
	}
	return PageURL(dep.Name)
}

// PageURL is name's page on npmjs.com.
func PageURL(name string) string {
	return "https://www.npmjs.com/package/" + name
}

// isPublicRegistry reports whether registry is npm's public registry.
func isPublicRegistry(registry string) bool {
	u, err := url.Parse(registry)
	return err == nil && publicRegistryHosts[strings.ToLower(u.Hostname())] && (u.Path == "" || u.Path == "/")
}
