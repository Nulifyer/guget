package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/logging"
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
		refresher, ok := p.adapter.(ecosystem.LockfileRefresher)
		if !ok {
			continue
		}
		commands, ok := refresher.RefreshCommands(p.project, pending.indexes(p))
		if !ok || len(commands) == 0 || len(commands[0].Argv) == 0 {
			continue
		}
		var key strings.Builder
		for _, c := range commands {
			key.WriteString(c.Dir + "\x00" + strings.Join(c.Argv, "\x00") + "\x00" + strings.Join(c.Env, "\x00") + "\x01")
		}
		if i, seen := byKey[key.String()]; seen {
			out[i].manifests = append(out[i].manifests, p.project.Manifest)
			continue
		}
		byKey[key.String()] = len(out)
		lockfile := filepath.Base(p.project.Lockfile)
		restores := p.project.Ecosystem == ecosystem.LibMan
		switch {
		case restores:
			lockfile = ecoProjectName(p) + "'s LibMan libraries"
		case p.project.Lockfile == "":
			lockfile = p.project.Tool + " lockfile"
		}
		out = append(out, lockfileRefresh{commands: commands, lockfile: lockfile, restores: restores, manifests: []string{p.project.Manifest}})
	}
	return out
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

// runRefresh runs step's commands in order, stopping at the first failure,
// and logs their output.
func runRefresh(ctx context.Context, step lockfileRefresh) error {
	return runRefreshTo(ctx, step, nil)
}

// runRefreshTo runs step's commands in order, stopping at the first
// failure. With output set, the tools write to it as they run; otherwise
// their output is logged when one fails.
func runRefreshTo(ctx context.Context, step lockfileRefresh, output io.Writer) error {
	for _, c := range step.commands {
		logging.Info("%s %s: %s (in %s)", step.gerund(), step.lockfile, strings.Join(c.Argv, " "), c.Dir)
		cmd := exec.CommandContext(ctx, c.Argv[0], c.Argv[1:]...)
		cmd.Dir = c.Dir
		if len(c.Env) > 0 {
			cmd.Env = append(os.Environ(), c.Env...)
		}
		// A daemon the tool leaves running, such as Gradle's on Windows, can
		// keep the output pipes open after the tool exits.
		cmd.WaitDelay = ecosystem.ToolWaitDelay
		var out []byte
		var err error
		if output != nil {
			cmd.Stdout, cmd.Stderr = output, output
			err = cmd.Run()
		} else {
			out, err = cmd.CombinedOutput()
		}
		err = ecosystem.ToolErr(err)
		switch {
		case errors.Is(err, exec.ErrNotFound):
			err = fmt.Errorf("%s is not installed or not on PATH", c.Argv[0])
			logging.Warn("%s %s failed: %v", step.gerund(), step.lockfile, err)
			return err
		case err != nil:
			logging.Warn("%s %s failed: %s: %v\n%s", step.gerund(), step.lockfile, strings.Join(c.Argv, " "), err, strings.TrimSpace(string(out)))
			return err
		}
	}
	return nil
}
