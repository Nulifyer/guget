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

// lockfileRefreshes returns the distinct refresh commands of projects.
// Workspace members that share a lockfile share one entry.
func lockfileRefreshes(projects []*ecoProject, pending pendingChanges) []lockfileRefresh {
	var out []lockfileRefresh
	byKey := make(map[string]int)
	for _, p := range projects {
		commands, ok := p.refreshCommands(pending.indexes(p))
		if !ok || len(commands) == 0 || len(commands[0].Argv) == 0 {
			continue
		}
		key := commandsKey(commands)
		if i, seen := byKey[key]; seen {
			out[i].manifests = append(out[i].manifests, p.project.Manifest)
			continue
		}
		byKey[key] = len(out)
		step := lockfileStep(p, commands)
		if p.project.Ecosystem == ecosystem.LibMan {
			step.restores = true
			step.lockfile = ecoProjectName(p) + "'s LibMan libraries"
			step.path = p.project.Manifest
		}
		out = append(out, step)
	}
	return out
}

// commandsKey identifies a command list, so that projects sharing one run
// it once.
func commandsKey(commands []ecosystem.Command) string {
	var key strings.Builder
	for _, c := range commands {
		key.WriteString(c.Dir + "\x00" + strings.Join(c.Argv, "\x00") + "\x00" + strings.Join(c.Env, "\x00") + "\x01")
	}
	return key.String()
}

// lockfileStep is commands run for p's lockfile: a refresh, or an update's
// lockfile move.
func lockfileStep(p *ecoProject, commands []ecosystem.Command) lockfileRefresh {
	lockfile, path := filepath.Base(p.project.Lockfile), p.project.Lockfile
	if path == "" {
		lockfile, path = p.project.Tool+" lockfile", p.project.Manifest
	}
	return lockfileRefresh{commands: commands, lockfile: lockfile, manifests: []string{p.project.Manifest}, path: path}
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
