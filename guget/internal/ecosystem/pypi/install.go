package pypi

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/toml"
)

// installCommands make a project that uv, Poetry, or PDM manages ready to
// build, as the tool's own command does: it locks when the lockfile is
// missing or behind the manifest, then syncs the project's environment,
// building the packages that need it (scripts run, as they do for the
// tool). It runs in the lockfile's folder, or the workspace root's.
//
//   - uv: uv sync, or uv sync --all-packages for a workspace, which
//     otherwise syncs only the package of the folder it runs in and, as
//     the sync is exact, removes the other members' packages.
//   - Poetry: poetry install, with --no-root when Poetry would find no
//     package to install for the project, where poetry install fails after
//     installing the dependencies.
//   - PDM: pdm install.
//
// A project with requirements files only has none.
func installCommands(project ecosystem.Project) ([]ecosystem.Command, bool) {
	dir := filepath.Dir(project.Manifest)
	switch {
	case project.Lockfile != "":
		dir = filepath.Dir(project.Lockfile)
	case project.WorkspaceRoot != "":
		dir = filepath.Dir(project.WorkspaceRoot)
	}
	one := func(argv ...string) ([]ecosystem.Command, bool) {
		return []ecosystem.Command{{Dir: dir, Argv: argv}}, true
	}
	if filepath.Base(project.Manifest) != "pyproject.toml" {
		return nil, false
	}
	switch project.Tool {
	case "uv":
		if project.WorkspaceRoot != "" || uvWorkspaceRoot(project.Manifest) {
			return one("uv", "sync", "--all-packages")
		}
		return one("uv", "sync")
	case "poetry":
		if !poetryHasRoot(project.Manifest) {
			return one("poetry", "install", "--no-root")
		}
		return one("poetry", "install")
	case "pdm":
		return one("pdm", "install")
	}
	return nil, false
}

// uvWorkspaceRoot reports whether the pyproject.toml at path declares a uv
// workspace.
func uvWorkspaceRoot(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	p, err := parsePyproject(path, data)
	return err == nil && p.isWorkspaceRoot()
}

// poetryHasRoot reports whether poetry install can install the project at
// path itself: package-mode is off (Poetry then installs only the
// dependencies), [tool.poetry] packages says where the code is, or a
// package or module named after the project lies in its folder or in src,
// where Poetry looks. When it cannot tell, it says yes, as Poetry's own
// command assumes.
func poetryHasRoot(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return true
	}
	var doc map[string]any
	if toml.Decode(data, &doc) != nil {
		return true
	}
	table := func(m map[string]any, key string) map[string]any {
		t, _ := m[key].(map[string]any)
		return t
	}
	tool := table(table(doc, "tool"), "poetry")
	if mode, ok := tool["package-mode"].(bool); ok && !mode {
		return true
	}
	if _, ok := tool["packages"]; ok {
		return true
	}
	name, _ := table(doc, "project")["name"].(string)
	if name == "" {
		name, _ = tool["name"].(string)
	}
	if name == "" {
		return true
	}
	module := strings.ReplaceAll(normalize(name), "-", "_")
	dir := filepath.Dir(path)
	for _, candidate := range []string{module, module + ".py", filepath.Join("src", module), filepath.Join("src", module+".py")} {
		if _, err := os.Stat(filepath.Join(dir, candidate)); err == nil {
			return true
		}
	}
	return false
}
