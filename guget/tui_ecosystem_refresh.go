package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/toolrun"
	ui "github.com/nulifyer/guget/internal/ui"
)

// guget edits manifests itself but cannot resolve a lockfile without the
// package manager's resolver, so r runs the tool for the selected project
// (and R for every project). Workspace members share their root's lockfile,
// so each command runs once however many projects need it.

type lockfilesRefreshedMsg struct {
	runs, failed int
	// restores counts the runs that restore LibMan libraries rather than
	// update a lockfile.
	restores int
	only     string // the lockfile of a single run
	err      error
	// updated are the manifests whose lockfile is now up to date.
	updated []string
	// planned counts the runs the update was to make; done, those that
	// succeeded.
	planned, done int
	// stopped is set when esc stopped the update, during stoppedCommand on
	// stoppedTarget after stoppedAfter.
	stopped                       bool
	stoppedCommand, stoppedTarget string
	stoppedAfter                  time.Duration
	// timedOut names the lockfile whose command passed timeout.
	timedOut string
	timeout  time.Duration
	// success, when set, is the status after every run succeeds, such as
	// an update's "Updated serde to 1.0.200 in Cargo.lock".
	success string
}

// refreshLockfiles runs the refresh commands of projects off the event loop,
// one after another, continuing past failures. Esc stops them.
func (m *App) refreshLockfiles(projects []*ecoProject) ui.Effect {
	steps := lockfileRefreshes(projects, m.eco.edited)
	if len(steps) == 0 {
		return nil
	}
	if m.ctx.Saving {
		// The tool would read manifests guget is still writing.
		return m.errorStatus("Lockfiles not updated: wait for the save to finish, then press r again")
	}
	return m.runLockfileSteps(steps, "")
}

// runLockfileSteps runs steps' commands off the event loop as one tool job,
// one step after another, continuing past failures. Esc stops them. With
// success set, it is the status when every step succeeds.
func (m *App) runLockfileSteps(steps []lockfileRefresh, success string) ui.Effect {
	if m.eco.refreshing > 0 {
		return m.errorStatus("Lockfile not updated: wait for " + m.refreshWait() + " to finish, then try again")
	}
	m.eco.refreshing = len(steps)
	m.eco.restoring = allRestore(steps)
	targets := make([]string, len(steps))
	for i, step := range steps {
		targets[i] = m.workspacePath(step.path)
	}
	job, ctx, report := m.startToolJob(len(steps), toolCommandText(steps[0].commands[0].Argv), targets[0])
	m.refreshJob = job
	logging.Info("%s started: %s", strings.ToUpper(steps[0].gerund()[:1])+steps[0].gerund()[1:], strings.Join(targets, ", "))
	timeout := m.toolTimeout
	return func() ui.Event {
		result := lockfilesRefreshedMsg{planned: len(steps), success: success}
		for i, step := range steps {
			if ctx.Err() != nil {
				result.stopped = true
				result.stoppedCommand, result.stoppedTarget = toolCommandText(step.commands[0].Argv), targets[i]
				break
			}
			result.runs++
			result.only = step.lockfile
			if step.restores {
				result.restores++
			}
			var command string
			run := runRefreshWith(ctx, step, refreshRun{timeout: timeout, starting: func(c ecosystem.Command) {
				command = toolCommandText(c.Argv)
				report(i+1, command, targets[i])
			}})
			var timedOut *toolrun.TimeoutError
			switch {
			case run.Stopped():
				result.runs--
				result.stopped = true
				result.stoppedCommand, result.stoppedTarget, result.stoppedAfter = command, targets[i], run.Duration
			case errors.As(run.Err, &timedOut):
				result.failed++
				result.err = run.Err
				result.timedOut, result.timeout = step.lockfile, timedOut.Limit
			case run.Err != nil:
				result.failed++
				result.err = run.Err
			default:
				result.done++
				result.updated = append(result.updated, step.manifests...)
			}
			if result.stopped {
				break
			}
		}
		return result
	}
}

func (m *App) handleLockfilesRefreshed(msg lockfilesRefreshedMsg) ui.Effect {
	m.eco.refreshing = 0
	endToolJob(&m.refreshJob)
	for _, manifest := range msg.updated {
		delete(m.eco.edited, manifest)
	}
	var effects []ui.Effect
	if msg.done > 0 || msg.stopped {
		// A stopped tool may have written part of its work; the reload
		// shows the files as they are.
		m.requestReload(reloadRequestedMsg{reason: "lockfiles updated", selection: m.rowReloadSelection()})
	}
	status, isErr := lockfileRefreshSummary(msg)
	logActionEnd(status, isErr)
	effects = append(effects, m.setStatus(status, isErr))
	return ui.Batch(effects...)
}

func lockfileRefreshSummary(msg lockfilesRefreshedMsg) (string, bool) {
	verb, gerund := "update", "Updating"
	if msg.restores == msg.runs {
		verb, gerund = "restore", "Restoring"
	}
	switch {
	case msg.stopped:
		text := "■ " + stoppedText(msg.stoppedCommand, msg.stoppedTarget, msg.stoppedAfter)
		if msg.planned > 1 {
			text += fmt.Sprintf("; %d of %d done", msg.done, msg.planned)
		}
		if msg.failed > 0 {
			text += fmt.Sprintf(", %d failed; l for logs", msg.failed)
		}
		return text, msg.failed > 0
	case msg.timedOut != "" && msg.runs == 1:
		return "✗ " + gerund + " " + msg.only + " timed out after " + toolrun.FormatDuration(msg.timeout) + "; l for logs", true
	case msg.timedOut != "":
		return fmt.Sprintf("✗ %d of %d failed (%s timed out after %s); l for logs", msg.failed, msg.runs, msg.timedOut, toolrun.FormatDuration(msg.timeout)), true
	case msg.err != nil && msg.runs == 1:
		if strings.Contains(msg.err.Error(), "not installed") {
			return "✗ Could not " + verb + " " + msg.only + ": " + msg.err.Error(), true
		}
		return "✗ " + gerund + " " + msg.only + " failed; l for logs", true
	case msg.err != nil && msg.restores == 0:
		return fmt.Sprintf("✗ %d of %d lockfiles failed to update; l for logs", msg.failed, msg.runs), true
	case msg.err != nil:
		return fmt.Sprintf("✗ %d of %d lockfile updates and LibMan restores failed; l for logs", msg.failed, msg.runs), true
	case msg.success != "":
		return "✓ " + msg.success, false
	case msg.runs == 1:
		return "✓ " + strings.ToUpper(verb[:1]) + verb[1:] + "d " + msg.only, false
	case msg.restores == 0:
		return fmt.Sprintf("✓ Updated %d lockfiles", msg.runs), false
	case msg.restores == msg.runs:
		return fmt.Sprintf("✓ Restored the LibMan libraries of %d projects", msg.runs), false
	}
	return fmt.Sprintf("✓ Updated %s and restored the LibMan libraries of %s", plural(msg.runs-msg.restores, "lockfile"), plural(msg.restores, "project")), false
}

// allRestore reports whether every step restores LibMan libraries rather
// than updating a lockfile.
func allRestore(steps []lockfileRefresh) bool {
	for _, step := range steps {
		if !step.restores {
			return false
		}
	}
	return len(steps) > 0
}

// refreshWait names what an edit waits for while lockfile commands run.
func (m *App) refreshWait() string {
	if m.eco.restoring {
		return "the LibMan restore"
	}
	return "the lockfile update"
}

// ecoRefreshKeys is the footer label of r/R for the selected project, or in
// All Projects for every project: NuGet and LibMan restore; the others
// update lockfiles.
func (m *App) ecoRefreshKeys() kv {
	restores := func(p *ecoProject) bool { return p.project.Ecosystem == ecosystem.LibMan || workspaceRestore(p) }
	if eco := m.selectedEco(); eco != nil {
		if restores(eco) {
			return kv{"r/R", "restore/all"}
		}
		return kv{"r/R", "lockfile/all"}
	}
	if len(m.eco.projects) > 0 && !slices.ContainsFunc(m.eco.projects, func(p *ecoProject) bool { return !restores(p) }) {
		return kv{"r/R", "restore/all"}
	}
	return kv{"r/R", "lockfile/all"}
}

// restoreEverything is R: restore every .NET project and update every other
// ecosystem's lockfiles, each when there is something to do and it is not
// already running.
func (m *App) restoreEverything() ui.Effect {
	hasDotnet := len(m.nugetProjects()) > 0
	hasLockfiles := len(lockfileRefreshes(m.eco.projects, nil)) > 0
	if !hasDotnet && !hasLockfiles {
		return m.refusalStatus("Not restored", "this workspace has no .NET projects and no lockfiles Guget can update")
	}
	var effects []ui.Effect
	if hasDotnet && !m.ctx.Restoring {
		effects = append(effects, m.restore(scopeAll))
	} else if hasDotnet {
		logging.Info("R: the restore is already running; esc stops it")
	}
	if hasLockfiles && m.eco.refreshing == 0 {
		effects = append(effects, m.refreshLockfiles(m.eco.projects))
	} else if hasLockfiles {
		logging.Info("R: %s is already running; esc stops it", m.refreshWait())
	}
	return ui.Batch(effects...)
}

// refreshingStatus is the footer text while lockfile commands run; restoring
// is set when they all restore LibMan libraries.
func refreshingStatus(count int, restoring bool) string {
	switch {
	case restoring && count > 1:
		return fmt.Sprintf(" restoring %d LibMan projects...", count)
	case restoring:
		return " restoring LibMan libraries..."
	case count > 1:
		return fmt.Sprintf(" updating %d lockfiles...", count)
	}
	return " updating lockfile..."
}
