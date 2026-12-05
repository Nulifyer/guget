package main

import (
	"context"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/toolrun"
)

// guget edits manifests itself but cannot resolve a lockfile without the
// package manager's resolver, so the TUI's r and R and the CLI's restore run
// the tool. Workspace members share their root's lockfile, so each command
// runs once however many projects need it.

// lockfileRefresh is the commands that bring one lockfile up to date, or,
// for LibMan, which keeps no lockfile, restore a project's library files.
type lockfileRefresh struct {
	commands []ecosystem.Command
	// lockfile is what the commands bring up to date, for messages: the
	// lockfile's base name, or "<project>'s LibMan libraries".
	lockfile  string
	restores  bool     // the commands restore library files (LibMan)
	manifests []string // the projects it brings up to date
	// path is the lockfile, or for LibMan the libman.json, the footer
	// names while the commands run.
	path string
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

// lockfileRefreshes returns the distinct restore steps of projects.
// Workspace members that share a lockfile share one entry. NuGet projects
// restore together, planned across the workspace (workspaceRestore), and
// have none here.
func lockfileRefreshes(projects []*ecoProject, pending pendingChanges) []lockfileRefresh {
	var steps []ecosystem.RestoreStep
	owner := make(map[string]*ecoProject)
	for _, p := range projects {
		if workspaceRestore(p) {
			continue
		}
		step, ok := p.refreshStep(pending.indexes(p))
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
	if step.Files || path == "" {
		path = p.project.Manifest
	}
	return lockfileRefresh{commands: step.Commands, lockfile: step.Label, restores: step.Files, manifests: step.Manifests, path: path}
}

// ecoRefreshRefusal explains why r cannot refresh p's lockfile, or is empty.
func ecoRefreshRefusal(p *ecoProject) string {
	if len(lockfileRefreshes([]*ecoProject{p}, nil)) > 0 {
		return ""
	}
	if p.project.Ecosystem == ecosystem.LibMan {
		return ecoProjectName(p) + " has no libman.json libraries to restore"
	}
	if p.project.Lockfile == "" {
		return ecoProjectName(p) + " has no lockfile to update"
	}
	return "Guget does not know how to update " + filepath.Base(p.project.Lockfile)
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

// runRefreshTo runs step's commands in order with the default time limit,
// stopping at the first failure. With output set, the tools write to it as
// they run.
func runRefreshTo(ctx context.Context, step lockfileRefresh, output io.Writer) error {
	return runRefreshWith(ctx, step, refreshRun{output: output}).Err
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
