package main

import (
	"context"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/toolrun"
)

// guget edits manifests itself but cannot resolve a lockfile without the
// package manager's resolver, so the TUI's r and R and the CLI's restore run
// the tool: its own install (npm install, uv sync), which makes the project
// ready to build. After an edit the TUI runs the lockfile-only command
// (npm install --package-lock-only --ignore-scripts --no-audit --no-fund,
// uv lock) by itself.
// Workspace members share their root's lockfile, so each command runs once
// however many projects need it.

// lockfileRefresh is the commands that bring one lockfile up to date, or
// restore one project: install its packages (npm install), or for LibMan,
// which keeps no lockfile, its library files.
type lockfileRefresh struct {
	commands []ecosystem.Command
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

func (r lockfileRefresh) String() string {
	parts := make([]string, len(r.commands))
	for i, c := range r.commands {
		parts[i] = strings.Join(c.Argv, " ")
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

// lockfileRefreshes returns the distinct lockfile steps of projects, which
// update each lockfile and install nothing. Workspace members that share a
// lockfile share one entry. NuGet projects restore together, planned
// across the workspace (workspaceRestore), and have none here.
func lockfileRefreshes(projects []*ecoProject, pending pendingChanges) []lockfileRefresh {
	return plannedRefreshes(projects, pending, false)
}

// restoreRefreshes returns the distinct restore steps of projects, which
// make each ready to build: npm install, uv sync, cargo fetch, libman
// restore, as r and R run them.
func restoreRefreshes(projects []*ecoProject, pending pendingChanges) []lockfileRefresh {
	return plannedRefreshes(projects, pending, true)
}

// editRefreshes are the lockfile steps guget runs by itself after an edit
// of projects' manifests: those that only update a lockfile and run no
// code of the project or its packages. LibMan's restore and Gradle's lock
// update, which runs the build script, wait for r.
func editRefreshes(projects []*ecoProject, pending pendingChanges) []lockfileRefresh {
	return slices.DeleteFunc(lockfileRefreshes(projects, pending), func(step lockfileRefresh) bool {
		return step.restores || step.scripts
	})
}

// editRefreshesAsWritten is editRefreshes for touched, planned once the
// edit is written, from the manifests as they now read (asWritten): Go's
// go get must name the version an update wrote and the module an add
// declared, which the projects as loaded before the edit do not hold.
// all are every project loaded with touched, so a workspace member loads
// again with its workspace; root is the workspace root.
func editRefreshesAsWritten(root string, all, touched []*ecoProject, pending pendingChanges) []lockfileRefresh {
	return editRefreshes(asWritten(root, all, touched), pending)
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
		loaded, _ := adapter.Load(root, slices.Compact(files))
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

func plannedRefreshes(projects []*ecoProject, pending pendingChanges, install bool) []lockfileRefresh {
	var steps []ecosystem.RestoreStep
	owner := make(map[string]*ecoProject)
	for _, p := range projects {
		if workspaceRestore(p) {
			continue
		}
		step, ok := p.refreshStep(pending.indexes(p), install)
		if !ok || len(step.Commands) == 0 || len(step.Commands[0].Argv) == 0 || len(step.Manifests) == 0 {
			continue
		}
		steps = append(steps, step)
		if owner[p.project.Manifest] == nil {
			owner[p.project.Manifest] = p
		}
	}
	merged := ecosystem.MergeSteps(steps)
	out := make([]lockfileRefresh, len(merged))
	for i, step := range merged {
		out[i] = refreshOf(owner[step.Manifests[0]], step)
	}
	return out
}

// lockfileStep is commands run for p's lockfile: an update's lockfile move.
func lockfileStep(p *ecoProject, commands []ecosystem.Command) lockfileRefresh {
	return refreshOf(p, ecosystem.LockfileStep(p.project, commands))
}

// refreshOf is step as the TUI and CLI run it. The footer names p's
// lockfile, or its manifest for a Files step or before a lockfile exists.
func refreshOf(p *ecoProject, step ecosystem.RestoreStep) lockfileRefresh {
	path := p.project.Lockfile
	if step.Files || step.Installs || path == "" {
		path = p.project.Manifest
	}
	r := lockfileRefresh{commands: step.Commands, lockfile: step.Label, restores: step.Files || step.Installs,
		installs: step.Installs, scripts: step.Scripts, manifests: step.Manifests, path: path, notice: step.Notice}
	if step.Installs {
		r.writes = append(slices.Clone(p.project.Inputs), p.project.Lockfile)
		r.writes = slices.DeleteFunc(r.writes, func(path string) bool { return path == "" })
	}
	return r
}

// restoreStep is r as the CLI's restore plan describes it.
func (r lockfileRefresh) restoreStep() ecosystem.RestoreStep {
	return ecosystem.RestoreStep{Commands: r.commands, Label: r.lockfile, Manifests: r.manifests,
		Files: r.restores && !r.installs, Installs: r.installs, Scripts: r.scripts, Notice: r.notice}
}

// ecoRefreshRefusal explains why r cannot restore p, or is empty.
func ecoRefreshRefusal(p *ecoProject) string {
	if len(restoreRefreshes([]*ecoProject{p}, nil)) > 0 {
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
// The result is the last command's. A missing tool's error says it is not
// installed or not on PATH.
func runRefreshWith(ctx context.Context, step lockfileRefresh, o refreshRun) toolrun.Result {
	label := strings.ToUpper(step.gerund()[:1]) + step.gerund()[1:] + " " + step.lockfile
	var result toolrun.Result
	for _, c := range step.commands {
		if o.starting != nil {
			o.starting(c)
		}
		result = toolrun.Run(ctx, toolrun.Command{Argv: c.Argv, Dir: c.Dir, Env: c.Env}, toolrun.Options{Label: label, Timeout: o.timeout, Output: o.output})
		if result.Err != nil {
			return result
		}
	}
	return result
}
