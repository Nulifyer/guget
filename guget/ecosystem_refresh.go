package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/toolrun"
)

// guget edits manifests and writes the lockfiles it can itself; the TUI's r
// and R and the CLI's restore run the tool: its own install (npm install,
// uv sync), which makes the project ready to build and brings a lockfile
// guget left behind up to date. Nothing else runs a tool. An update inside
// the declared spec of such a lockfile changes no manifest at all; it waits
// as a pendingMove and runs with the project's restore.
// Workspace members share their root's lockfile, so each command runs once
// however many projects need it.

// pendingMove is an update inside the declared spec that only the
// lockfile takes: the package manager's own move (npm update react
// --package-lock-only, cargo update -p serde --precise 1.0.200), planned
// by the adapter's UpdateVersion. guget runs it as part of the project's
// next restore (ecosystem.WithMoves), never on its own; until then the
// manifest and the lockfile stay as they are.
type pendingMove struct {
	eco ecosystem.ID
	// name is the package, and version the version the move reaches.
	name, version string
	// lockfile is the lockfile the move changes, and manifests the
	// projects whose declarations it moves.
	lockfile  string
	manifests []string
	commands  []ecosystem.Command
	// transitive is set for a package the projects do not declare, which a
	// fix moves (transitiveFix).
	transitive bool
	// edited is set when the declaration was edited to version too, a picked
	// one (ecosystem.PickUpdater).
	edited bool
}

// pendingMoves are the moves waiting for a restore, in the order they
// were asked for.
type pendingMoves []pendingMove

// add records move in place of an earlier move of the same package in the
// same lockfile, which the newer choice replaces.
func (ms pendingMoves) add(move pendingMove) pendingMoves {
	out := slices.DeleteFunc(slices.Clone(ms), func(old pendingMove) bool {
		return old.eco == move.eco && old.lockfile == move.lockfile && samePackage(old.eco, old.name, move.name)
	})
	return append(out, move)
}

// without drops the moves of package name (ecosystem id) in the projects
// of manifests: an edit of the manifest takes the package past them.
func (ms pendingMoves) without(id ecosystem.ID, name string, manifests []string) pendingMoves {
	return slices.DeleteFunc(slices.Clone(ms), func(move pendingMove) bool {
		return move.eco == id && samePackage(id, move.name, name) && slices.ContainsFunc(move.manifests, func(m string) bool { return slices.Contains(manifests, m) })
	})
}

// movesReplaced names the waiting moves an update takes the place of: those
// of names (ecosystem eco) in the projects of manifests.
type movesReplaced struct {
	eco              ecosystem.ID
	names, manifests []string
}

// covering are the moves of any of manifests.
func (ms pendingMoves) covering(manifests []string) pendingMoves {
	var out pendingMoves
	for _, move := range ms {
		if slices.ContainsFunc(move.manifests, func(m string) bool { return slices.Contains(manifests, m) }) {
			out = append(out, move)
		}
	}
	return out
}

// done drops the moves whose lockfile a restore of manifests brought up to
// date.
func (ms pendingMoves) done(manifests []string) pendingMoves {
	return slices.DeleteFunc(slices.Clone(ms), func(move pendingMove) bool {
		return slices.ContainsFunc(move.manifests, func(m string) bool { return slices.Contains(manifests, m) })
	})
}

// of is the move of package name (ecosystem id) in manifest, or nil.
func (ms pendingMoves) of(id ecosystem.ID, name, manifest string) *pendingMove {
	for i, move := range ms {
		if move.eco == id && samePackage(id, move.name, name) && slices.Contains(move.manifests, manifest) {
			return &ms[i]
		}
	}
	return nil
}

// lockfiles counts the distinct lockfiles ms move.
func (ms pendingMoves) lockfiles() int {
	var paths []string
	for _, move := range ms {
		if !slices.Contains(paths, move.lockfile) {
			paths = append(paths, move.lockfile)
		}
	}
	return len(paths)
}

// lockfileRefresh is the commands that bring one lockfile up to date, or
// restore one project: install its packages (npm install), or for LibMan,
// which keeps no lockfile, its library files.
type lockfileRefresh struct {
	commands []ecosystem.Command
	// fallbacks are ecosystem.RestoreStep.Fallbacks, and locks the
	// lockfile a refused command leaves as it was.
	fallbacks map[int][]ecosystem.Command
	locks     string
	// lockfile is what the commands bring up to date, for messages: the
	// lockfile's base name, the project's name for an install, or
	// "<project>'s LibMan libraries".
	lockfile string
	// restores is set when the commands restore the project rather than
	// only update its lockfile: an install, or LibMan's library files.
	restores bool
	// installs is set for an install (ecosystem.RestoreStep.Installs),
	// which may write the lockfile too; scripts when the commands run code
	// the project or its packages provide (ecosystem.RestoreStep.Scripts).
	installs, scripts bool
	manifests         []string // the projects it brings up to date
	// path is the lockfile the footer names while the commands run, or
	// the manifest for a restore or a project with no lockfile.
	path string
	// writes are the files an install may write besides the manifests:
	// the project's inputs, among them a lockfile it creates.
	writes []string
	// notice reads a successful run's output (ecosystem.RestoreStep.
	// Notice); nil reads nothing.
	notice func(output []string) string
}

// noticeOf is what step's successful run hides from a plain success, such
// as install scripts the tool skipped: the short text for a status row,
// and the whole text with how to fix it. Both are empty when there is
// nothing.
func (r lockfileRefresh) noticeOf(result toolrun.Result) (short, full string) {
	if r.notice == nil || result.Err != nil {
		return "", ""
	}
	full = r.notice(result.Tail)
	short, _, _ = strings.Cut(full, "; ")
	return short, full
}

// verb is what the commands do to step.lockfile, in the present tense:
// "update", or "restore" for library files.
func (r lockfileRefresh) verb() string {
	if r.restores {
		return "restore"
	}
	return "update"
}

// gerund is verb's -ing form, for progress messages.
func (r lockfileRefresh) gerund() string {
	if r.restores {
		return "restoring"
	}
	return "updating"
}

// String is the commands as the CLI reports them: each with the
// variables that change its result before it (ecosystem.Command.ShownEnv).
func (r lockfileRefresh) String() string {
	parts := make([]string, len(r.commands))
	for i, c := range r.commands {
		parts[i] = strings.Join(append(append([]string(nil), c.ShownEnv...), c.Argv...), " ")
	}
	return strings.Join(parts, " && ")
}

// pendingChanges are the dependencies guget edited in each manifest since
// its lockfile was last updated, by name and kind, so tools that can limit
// an update to them (Gradle's --update-locks) do.
type pendingChanges map[string]map[string]bool

func pendingKey(dep ecosystem.Dependency) string { return dep.Name + "\x00" + dep.Kind }

func (c pendingChanges) add(p *ecoProject, index int) {
	manifest := p.project.Manifest
	if c[manifest] == nil {
		c[manifest] = make(map[string]bool)
	}
	c[manifest][pendingKey(p.project.Dependencies[index])] = true
}

// clone is a copy of c that the event loop's later edits leave alone, for
// planning off the loop.
func (c pendingChanges) clone() pendingChanges {
	out := make(pendingChanges, len(c))
	for manifest, keys := range c {
		out[manifest] = maps.Clone(keys)
	}
	return out
}

// indexes maps p's pending changes to its current dependencies.
func (c pendingChanges) indexes(p *ecoProject) []int {
	keys := c[p.project.Manifest]
	if len(keys) == 0 {
		return nil
	}
	var out []int
	for i, dep := range p.project.Dependencies {
		if keys[pendingKey(dep)] {
			out = append(out, i)
		}
	}
	return out
}

// restoreRefreshes returns the distinct restore steps of projects, which
// make each ready to build and bring its lockfile up to date: npm install,
// uv sync, cargo fetch, libman restore, as r and R run them. Workspace
// members that share a lockfile share one step. NuGet projects restore
// together, planned across the workspace (workspaceRestore), and have none
// here. moves are the lockfile moves waiting for a restore; each step makes
// those of its projects as part of it (ecosystem.WithMoves), and a project
// with moves but no restore of its own gets a step of the moves alone.
func restoreRefreshes(projects []*ecoProject, pending pendingChanges, moves pendingMoves) []lockfileRefresh {
	var steps []ecosystem.RestoreStep
	owner := make(map[string]*ecoProject)
	for _, p := range projects {
		if workspaceRestore(p) {
			continue
		}
		step, ok := p.refreshStep(pending.indexes(p))
		if !ok || len(step.Commands) == 0 || len(step.Commands[0].Argv) == 0 || len(step.Manifests) == 0 {
			if len(moves.covering([]string{p.project.Manifest})) == 0 {
				continue
			}
			step = ecosystem.LockfileStep(p.project, nil)
		}
		steps = append(steps, step)
		if owner[p.project.Manifest] == nil {
			owner[p.project.Manifest] = p
		}
	}
	merged := ecosystem.MergeSteps(steps)
	out := make([]lockfileRefresh, 0, len(merged))
	for _, step := range merged {
		p := owner[step.Manifests[0]]
		var commands [][]ecosystem.Command
		seen := map[string]bool{}
		for _, move := range moves.covering(step.Manifests) {
			if key := ecosystem.CommandsKey(move.commands); !seen[key] {
				seen[key] = true
				commands = append(commands, move.commands)
			}
		}
		step = ecosystem.WithMoves(p.adapter, step, commands)
		if len(step.Commands) == 0 {
			continue
		}
		out = append(out, refreshOf(p, step))
	}
	return out
}

// asWritten is touched as their manifests now read on disk. Each adapter
// loads again over the files it loaded before: every project's manifest
// and the inputs it wants that exist. A project the load does not find
// again, a NuGet project, which restores across the workspace, and one
// whose adapter plans no lockfile update stay as they were. Loading reads
// files only.
func asWritten(root string, all, touched []*ecoProject) []*ecoProject {
	out := slices.Clone(touched)
	// One adapter loads each ecosystem; an adapter's dynamic type need
	// not be comparable, so the ecosystem stands for it.
	var ids []ecosystem.ID
	adapters := map[ecosystem.ID]ecosystem.Adapter{}
	for _, p := range touched {
		if _, restores := p.adapter.(ecosystem.Restorer); restores && !workspaceRestore(p) && adapters[p.project.Ecosystem] == nil {
			ids = append(ids, p.project.Ecosystem)
			adapters[p.project.Ecosystem] = p.adapter
		}
	}
	for _, id := range ids {
		adapter := adapters[id]
		var files []string
		for _, p := range append(slices.Clone(all), touched...) {
			if p.project.Ecosystem != id {
				continue
			}
			files = append(files, p.project.Manifest)
			for _, input := range p.project.Inputs {
				// Inputs name files that may appear; the walk found
				// only those that exist.
				if adapter.Wants(filepath.Base(input)) && regularFile(input) {
					files = append(files, input)
				}
			}
		}
		slices.Sort(files)
		loaded, _ := loadAdapter(adapter, root, slices.Compact(files))
		for i, p := range touched {
			if p.project.Ecosystem != id {
				continue
			}
			for _, project := range loaded {
				if samePath(project.Manifest, p.project.Manifest) {
					project.Manifest = p.project.Manifest
					out[i] = &ecoProject{adapter: p.adapter, project: project, updateTarget: p.updateTarget, path: p.path, tree: p.tree}
					break
				}
			}
		}
	}
	return out
}

// regularFile reports whether path names a regular file.
func regularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// refreshOf is step as the TUI and CLI run it. The footer names p's
// lockfile, or its manifest for a Files step or before a lockfile exists.
func refreshOf(p *ecoProject, step ecosystem.RestoreStep) lockfileRefresh {
	path := p.project.Lockfile
	if step.Files || step.Installs || path == "" {
		path = p.project.Manifest
	}
	r := lockfileRefresh{commands: step.Commands, fallbacks: step.Fallbacks, locks: p.project.Lockfile, lockfile: step.Label, restores: step.Files || step.Installs,
		installs: step.Installs, scripts: step.Scripts, manifests: step.Manifests, path: path, notice: step.Notice}
	if step.Installs {
		r.writes = append(slices.Clone(p.project.Inputs), p.project.Lockfile)
		r.writes = slices.DeleteFunc(r.writes, func(path string) bool { return path == "" })
	}
	return r
}

// restoreStep is r as the CLI's restore plan describes it.
func (r lockfileRefresh) restoreStep() ecosystem.RestoreStep {
	return ecosystem.RestoreStep{Commands: r.commands, Fallbacks: r.fallbacks, Label: r.lockfile, Manifests: r.manifests,
		Files: r.restores && !r.installs, Installs: r.installs, Scripts: r.scripts, Notice: r.notice}
}

// ecoRefreshRefusal explains why r cannot restore p, or is empty.
func ecoRefreshRefusal(p *ecoProject) string {
	if refusal := restoreRefusal(p); refusal != "" {
		return refusal
	}
	if len(restoreRefreshes([]*ecoProject{p}, nil, nil)) > 0 {
		return ""
	}
	if p.project.Ecosystem == ecosystem.LibMan {
		return ecoProjectName(p) + " has no libman.json libraries to restore"
	}
	if p.project.Lockfile == "" {
		return ecoProjectName(p) + " has no lockfile, and Guget knows no command that restores it"
	}
	return "Guget does not know how to restore with " + filepath.Base(p.project.Lockfile)
}

// canRestore reports whether guget restore, --restore, and r restore p.
func canRestore(p *ecoProject) bool {
	return restoresWithDotnet(p) || ecoRefreshRefusal(p) == ""
}

// restoreRefusal is why the tool that restores p's ecosystem does not restore
// p, or is empty: dotnet restore on a packages.config project.
func restoreRefusal(p *ecoProject) string {
	if adapter, ok := p.adapter.(*nuget.Adapter); ok && adapter.UsesPackagesConfig(p.project) {
		return ecoProjectName(p) + ": " + nuget.PackagesConfigRestore
	}
	return ""
}

// restoresWithDotnet reports whether dotnet restore restores p.
func restoresWithDotnet(p *ecoProject) bool { return workspaceRestore(p) && restoreRefusal(p) == "" }

// leavesRestore reports whether an update of touched leaves guget restore
// something to do: nothing does when guget restores none of them.
func leavesRestore(touched []*ecoProject) bool {
	return len(touched) == 0 || slices.ContainsFunc(touched, func(p *ecoProject) bool { return restoreRefusal(p) == "" })
}

// missesPackages reports whether a package that p's packages.config lists once
// changes are written is not in the packages folder, where guget puts none.
func missesPackages(p *ecoProject, changes []edit.Change) bool {
	adapter, ok := p.adapter.(*nuget.Adapter)
	return ok && restoreRefusal(p) != "" && adapter.MissingPackages(p.project, changes)
}

// packagesConfigNote says how to restore projects, which miss packages of
// their packages.config, or is "" for none: "App.csproj: restore with
// nuget.exe or Visual Studio". It names at most limit of them, else counts.
func packagesConfigNote(projects []*ecoProject, limit int) string {
	var names []string
	for _, p := range projects {
		if name := ecoProjectName(p); !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	switch {
	case len(names) == 0:
		return ""
	case len(names) > limit:
		names = []string{plural(len(names), "project")}
	}
	return strings.Join(names, ", ") + ": " + packagesConfigRestore
}

// packagesConfigRestore says what restores a packages.config, and
// packagesConfigHint says it after the result of an edit.
const (
	packagesConfigRestore = "restore with nuget.exe or Visual Studio"
	packagesConfigHint    = "; " + packagesConfigRestore
)

// packagesConfigWarning is packagesConfigNote for the CLI, of those of edited
// that miss packages once changes are written.
func packagesConfigWarning(edited []*ecoProject, changes []edit.Change) string {
	return packagesConfigNote(slices.DeleteFunc(slices.Clone(edited), func(p *ecoProject) bool { return !missesPackages(p, changes) }), 3)
}

// addRefusal is why p takes no new package, or nil.
func addRefusal(p *ecoProject) error {
	if adapter, ok := p.adapter.(*nuget.Adapter); ok {
		if reason := adapter.AddRefusal(p.project); reason != "" {
			return errors.New(reason)
		}
	}
	return nil
}

// restoreHint ends warning, about p, with the command that restores p from
// root, when there is one that can.
func restoreHint(warning, root string, p *ecoProject) string {
	if !canRestore(p) {
		return warning
	}
	return strings.TrimSuffix(warning, ".") + ". Restore it with: " + restoreCommand(root, p.project.Manifest)
}

// refreshRun is how runRefreshWith runs one lockfile update.
type refreshRun struct {
	// output, when set, receives the tools' output as they run (the CLI's
	// stderr).
	output io.Writer
	// timeout limits each command; 0 is toolrun.DefaultTimeout and a
	// negative value means no limit.
	timeout time.Duration
	// starting, when set, is called as each command starts.
	starting func(ecosystem.Command)
}

// runRefreshWith runs step's commands in order through toolrun, which logs
// them and stops one past its time limit, and stops at the first failure.
// A command that makes lockfile moves and that the tool refused does not
// fail the step: its fallback runs instead (ecosystem.RestoreStep.
// Fallbacks), so the rest of the run still reaches the lockfile. The result
// is the last command's. A missing tool's error says it is not installed or
// not on PATH.
func runRefreshWith(ctx context.Context, step lockfileRefresh, o refreshRun) toolrun.Result {
	label := strings.ToUpper(step.gerund()[:1]) + step.gerund()[1:] + " " + step.lockfile
	run := func(commands []ecosystem.Command) (result toolrun.Result) {
		for _, c := range commands {
			if o.starting != nil {
				o.starting(c)
			}
			result = toolrun.Run(ctx, toolrun.Command{Argv: c.Argv, Dir: c.Dir, Env: c.Env, ShownEnv: c.ShownEnv, Or: c.Or}, toolrun.Options{Label: label, Timeout: o.timeout, Output: o.output})
			if result.Err != nil {
				return result
			}
		}
		return result
	}
	var result toolrun.Result
	for i, c := range step.commands {
		before, _ := os.ReadFile(step.locks)
		result = run([]ecosystem.Command{c})
		var exit *exec.ExitError
		if fallback, ok := step.fallbacks[i]; ok && errors.As(result.Err, &exit) && ctx.Err() == nil {
			// A tool that wrote the lockfile made the moves and failed
			// later, such as at a build.
			if after, _ := os.ReadFile(step.locks); bytes.Equal(before, after) {
				if o.output != nil {
					next := "going on without it"
					if len(fallback) > 0 {
						next = "running " + lockfileRefresh{commands: fallback}.String()
					}
					fmt.Fprintf(o.output, "guget: %s failed; %s\n", lockfileRefresh{commands: []ecosystem.Command{c}}, next)
				}
				result = run(fallback)
			}
		}
		if result.Err != nil {
			return result
		}
	}
	return result
}
