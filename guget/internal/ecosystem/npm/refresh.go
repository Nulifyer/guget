package npm

import (
	"os/exec"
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
			step := ecosystem.InstallStep(project, commands, true)
			if ok {
				tool := commands[0].Argv[0]
				step.Notice = func(output []string) string {
					if notice := skippedScripts(tool, output); notice != "" || tool != "npm" {
						return notice
					}
					// npm updates the lockfile over peer dependencies
					// that no longer agree, and says so only in a warning.
					return peerWarnings(output)
				}
			}
			return step, ok
		})
	}
	steps := ecosystem.RestoreLockfiles(req, a.refreshCommands)
	for i := range steps {
		if len(steps[i].Commands) > 0 && steps[i].Commands[0].Argv[0] == "npm" {
			// npm updates the lockfile over peer dependencies that no
			// longer agree, and says so only in a warning.
			steps[i].Notice = peerWarnings
		}
	}
	return steps
}

// installCommands is the package manager's own install, as a user runs it
// to get a project ready to build: npm install, pnpm install, yarn install
// (Yarn 1 and 2+ alike), or bun install. It fills node_modules (or Yarn's
// cache and Plug'n'Play files), updates the lockfile when the manifests
// changed, and runs the packages' install scripts, as the tool does on its
// own. In CI, pnpm and Yarn 2+ refuse to update a lockfile that is behind
// unless told to, which is what a restore is for. It runs once for a workspace, in its root, and creates the lockfile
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
	case "", "npm":
		if project.Lockfile != "" && writesLock(project.Lockfile) {
			if missingTool("npm") && !missingTool("bun") {
				// Bun installs what package-lock.json locks; --no-save keeps
				// it from writing a bun.lock beside it.
				return []ecosystem.Command{{Dir: dir, Argv: []string{"bun", "install", "--no-save"}}}, true
			}
			c := npmCommand(dir, "install")
			c.Or = []string{"bun"}
			return []ecosystem.Command{c}, true
		}
		return []ecosystem.Command{npmCommand(dir, "install")}, true
	case "pnpm", "yarn", "bun":
	default:
		return nil, false
	}
	c := ecosystem.Command{Dir: dir, Argv: []string{toolName(tool), "install"}, Env: quietEnv(tool)}
	switch tool {
	case "pnpm":
		c.Argv = append(c.Argv, "--no-frozen-lockfile")
	case "yarn":
		c.Env = append(c.Env, "YARN_ENABLE_IMMUTABLE_INSTALLS=0") // Yarn 1 has no such setting, nor the flag
	}
	return []ecosystem.Command{c}, true
}

// LookPath finds a tool on PATH, for the restore of a package-lock.json
// project where npm is missing; tests replace it.
var LookPath = exec.LookPath

func missingTool(name string) bool {
	_, err := LookPath(name)
	return err != nil
}

// quietEnv turns off what pnpm and Yarn ask the network for that guget
// has no use for: pnpm's check for a newer pnpm (its updateNotifier
// setting, read from pnpm_config_* since pnpm 11 and npm_config_* before),
// and Yarn 2+'s telemetry (enableTelemetry, which Yarn reads from
// YARN_ENABLE_TELEMETRY; Yarn 1 ignores it). Neither runs an audit on
// install, and Bun does neither. npm's are in npmCommand.
func quietEnv(tool string) []string {
	switch tool {
	case "pnpm":
		return []string{"npm_config_update_notifier=false", "pnpm_config_update_notifier=false"}
	case "yarn":
		return []string{"YARN_ENABLE_TELEMETRY=0"}
	}
	return nil
}

// npmCommand is npm run with args in dir, without the network requests
// guget has no use for: --no-audit skips the audit report npm asks the
// registry for after an install (guget checks vulnerabilities itself, from
// the registry's advisories, and npm's own audit can take a minute on a
// slow network), --no-fund the funding message, and
// npm_config_update_notifier=false the check for a newer npm. Renovate's
// lockfile updates pass --no-audit too. None of them changes what npm
// resolves or writes.
func npmCommand(dir string, args ...string) ecosystem.Command {
	argv := append(append([]string{"npm"}, args...), "--no-audit", "--no-fund")
	return ecosystem.Command{Dir: dir, Argv: argv, Env: []string{"npm_config_update_notifier=false"}}
}

// refreshCommands is the package manager command that brings project's
// lockfile in line with its manifests, run in the lockfile's directory (the
// workspace root for a workspace member). Each command resolves only what
// changed and keeps every other locked version; none runs install scripts.
//
//   - npm: npm install --package-lock-only --ignore-scripts --no-audit
//     --no-fund (writes only package-lock.json, leaving node_modules
//     alone; npmCommand).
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
		return []ecosystem.Command{npmCommand(filepath.Dir(project.Lockfile), "install", "--package-lock-only", "--ignore-scripts")}, true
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
	return []ecosystem.Command{{Dir: filepath.Dir(project.Lockfile), Argv: argv, Env: quietEnv(argv[0])}}, true
}
