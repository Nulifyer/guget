package pypi

import "github.com/nulifyer/guget/internal/ecosystem"

func (a *Adapter) Info() ecosystem.Info {
	return ecosystem.Info{
		DisplayName: "Python",
		Manifests: []string{
			"pyproject.toml",
			"requirements*.txt", "*requirements.txt",
			"requirements*.in", "*requirements.in",
		},
		Registries: map[string]string{"pypi.org": "pypi"},
		// u is the newest version requires-python allows; pip constraints
		// files still limit it (updates.Floor.Constraints).
		UpdatePastSpec: true,
	}
}

// PackageURL is the project's page on pypi.org when the dependency is known
// to come from PyPI, and empty otherwise: a private package must not be
// linked to a public project that happens to share its name.
func (a *Adapter) PackageURL(dep ecosystem.Dependency) string {
	if !publicIndex(dep.Source) {
		return ""
	}
	return "https://pypi.org/project/" + normalize(dep.Name) + "/"
}

// roleOf maps a Python dependency kind to its cross-ecosystem role: extras
// are optional, [build-system] requires are build tooling, and dependency
// groups (dev, test, lint, ...) are for development, since they are not
// published with the package.
func roleOf(kind string) ecosystem.Role {
	switch kind {
	case "dependencies":
		return ecosystem.RoleRuntime
	case "optional":
		return ecosystem.RoleOptional
	case "build-system":
		return ecosystem.RoleBuild
	}
	return ecosystem.RoleDev
}

// configInputs are the machine-wide files a project's tool reads to choose
// its indexes and their credentials: pip's configuration for pip and
// pip-tools, uv's and its uv auth login store for uv, Poetry's config.toml
// and auth.toml for Poetry, PDM's user config.toml for PDM, and .netrc for
// all.
func (a *Adapter) configInputs(tool string) []string {
	var files []string
	switch tool {
	case "uv":
		files = append(a.uvConfigFiles(), a.uvCredentialsFile())
	case "pdm":
		files = []string{a.pdmGlobalConfig()}
	case "pip", "pip-tools":
		files = a.pipConfigFiles()
	case "poetry":
		files = a.poetryAuthFiles()
	}
	return append(files, a.netrcPath())
}
