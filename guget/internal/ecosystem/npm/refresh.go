package npm

import (
	"path/filepath"

	"github.com/nulifyer/guget/internal/ecosystem"
)

var (
	_ ecosystem.Adapter  = (*Adapter)(nil)
	_ ecosystem.Restorer = (*Adapter)(nil)
)

// Restore plans each requested project's refreshCommands, or with Install
// its installCommands; workspace members that share a lockfile share one
// step.
func (a *Adapter) Restore(req ecosystem.RestoreRequest) []ecosystem.RestoreStep {
	if req.Install {
		return ecosystem.PerProject(req, func(project ecosystem.Project, _ []int) (ecosystem.RestoreStep, bool) {
			commands, ok := installCommands(project)
			return ecosystem.InstallStep(project, commands, true), ok
		})
	}
	return ecosystem.RestoreLockfiles(req, a.refreshCommands)
}

// installCommands is the package manager's own install, as a user runs it
// to get a project ready to build: npm install, pnpm install, yarn install
// (Yarn 1 and 2+ alike), or bun install. It fills node_modules (or Yarn's
// cache and Plug'n'Play files), updates the lockfile when the manifests
// changed, and runs the packages' install scripts, as the tool does on its
// own. It runs once for a workspace, in its root, and creates the lockfile
// of a project that has none. A Deno project, or a packageManager guget
// does not know, has no command.
func installCommands(project ecosystem.Project) ([]ecosystem.Command, bool) {
	tool := project.Tool
	dir := filepath.Dir(project.Manifest)
	switch {
	case project.Lockfile != "":
		dir = filepath.Dir(project.Lockfile)
		for _, candidate := range lockfileNames {
			if candidate.name == filepath.Base(project.Lockfile) {
				tool = candidate.tool
			}
		}
	case project.WorkspaceRoot != "":
		dir = filepath.Dir(project.WorkspaceRoot)
	}
	switch tool {
	case "", "npm", "pnpm", "yarn", "bun":
	default:
		return nil, false
	}
	return []ecosystem.Command{{Dir: dir, Argv: []string{toolName(tool), "install"}}}, true
}

// refreshCommands is the package manager command that brings project's
// lockfile in line with its manifests, run in the lockfile's directory (the
// workspace root for a workspace member). Each command resolves only what
// changed and keeps every other locked version; none runs install scripts.
//
//   - npm: npm install --package-lock-only --ignore-scripts (writes only
//     package-lock.json, leaving node_modules alone).
//   - pnpm: pnpm install --lockfile-only.
//   - yarn 2+: yarn install --mode=update-lockfile (yarn 3+; skips the link
//     step and the build scripts).
//   - yarn 1.x: yarn install --ignore-scripts. Yarn 1 has no lockfile-only
//     mode, so this also populates node_modules.
//   - bun: bun install --lockfile-only.
//
// A deno.lock is not refreshed: deno updates it on its next run. None of
// these tools can limit the update to the changed dependencies beyond what
// they do already, so changed is not used.
func (a *Adapter) refreshCommands(project ecosystem.Project, changed []int) ([]ecosystem.Command, bool) {
	if project.Lockfile == "" {
		return nil, false
	}
	var argv []string
	switch filepath.Base(project.Lockfile) {
	case "package-lock.json", "npm-shrinkwrap.json":
		argv = []string{"npm", "install", "--package-lock-only", "--ignore-scripts"}
	case "pnpm-lock.yaml":
		argv = []string{"pnpm", "install", "--lockfile-only"}
	case "yarn.lock":
		if isYarnBerryLock(project.Lockfile) {
			argv = []string{"yarn", "install", "--mode=update-lockfile"}
		} else {
			argv = []string{"yarn", "install", "--ignore-scripts"}
		}
	case "bun.lock", "bun.lockb":
		argv = []string{"bun", "install", "--lockfile-only"}
	default:
		return nil, false
	}
	return []ecosystem.Command{{Dir: filepath.Dir(project.Lockfile), Argv: argv}}, true
}
