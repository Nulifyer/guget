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
// its indexes: pip's configuration for pip and pip-tools, uv's for uv.
// Poetry and PDM read neither.
func (a *Adapter) configInputs(tool string) []string {
	switch tool {
	case "uv":
		return a.uvConfigFiles()
	case "pip", "pip-tools":
		return a.pipConfigFiles()
	}
	return nil
}
