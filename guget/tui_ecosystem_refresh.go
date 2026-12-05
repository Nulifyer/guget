package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/history"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/toolrun"
	ui "github.com/nulifyer/guget/internal/ui"
	style "github.com/nulifyer/guget/internal/ui/style"
)

// guget edits manifests itself but cannot resolve a lockfile without the
// package manager's resolver, so r runs the tool for the selected project
// (and R for every project). Workspace members share their root's lockfile,
// so each command runs once however many projects need it.

type lockfilesRefreshedMsg struct {
	// action is the history entry the commands are steps of.
	action       *history.Action
	runs, failed int
	// restores counts the runs that restore LibMan libraries rather than
	// update a lockfile.
	restores int
	only     string // the lockfile of a single run
	err      error
	// updated are the manifests whose lockfile is now up to date; failed
	// manifests, those whose update failed.
	updated, failedManifests []string
	// failedNames are the lockfiles whose update failed, a timed-out one
	// as "package-lock.json timed out after 8s (tool-timeout setting)". failedCommand is the
	// last failed command line, and reason the first line of its error
	// output that says what went wrong.
	failedNames   []string
	failedCommand string
	reason        string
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
	// an update's "Updated serde to 1.0.200 in Cargo.lock"; subject is
	// then the package updated, which a failure names.
	success, subject string
	// wrote are the revisions, read once the commands ended, of the files
	// the commands may have written: guget's own changes, which the file
	// watcher must not reload a second time.
	wrote map[string]watchedFileState
	// ends say how each planned step ended, in order.
	ends []stepEnd
}

// stepEnd is how one step of a lockfile job ended. A step that neither
// succeeded nor failed was stopped, or not started after a stop.
type stepEnd struct {
	ok bool
	// problem says why it failed: "npm update failed", "cargo update
	// timed out after 8s (tool-timeout setting)", or that the tool is not
	// installed.
	problem string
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
	return m.runLockfileSteps(steps, "", "")
}

// runLockfileSteps runs steps' commands off the event loop as one tool job,
// one step after another, continuing past failures. Esc stops them. With
// success set, it is the status when every step succeeds, and subject the
// package the steps update.
func (m *App) runLockfileSteps(steps []lockfileRefresh, success, subject string) ui.Effect {
	if m.eco.refreshing > 0 {
		return m.errorStatus("Lockfile not updated: wait for " + m.refreshWait() + " to finish, then try again")
	}
	m.eco.refreshing = len(steps)
	m.eco.restoring = allRestore(steps)
	targets := make([]string, len(steps))
	for i, step := range steps {
		targets[i] = m.workspacePath(step.path)
	}
	verb, many := "update", "lockfiles"
	if m.eco.restoring {
		verb, many = "restore", "LibMan projects"
	}
	m.beginJobBatch()
	job, ctx, report := m.startToolJob(actionTitleFor(verb, targets, many), len(steps), toolCommandText(steps[0].commands[0].Argv), targets[0])
	m.refreshJob = job
	job.manifests = map[string][]string{}
	for i, step := range steps {
		job.manifests[targets[i]] = append(job.manifests[targets[i]], step.manifests...)
	}
	m.refreshWrites = lockfileWritePaths(steps)
	logging.Debug("%s started: %s", strings.ToUpper(steps[0].gerund()[:1])+steps[0].gerund()[1:], strings.Join(targets, ", "))
	timeout := m.toolTimeout
	return func() ui.Event {
		result := lockfilesRefreshedMsg{action: history.FromContext(ctx), planned: len(steps), success: success, subject: subject}
		result.ends = make([]stepEnd, len(steps))
		var ran []lockfileRefresh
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
			ran = append(ran, step)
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
				result.failedNames = append(result.failedNames, step.lockfile+" "+timedOutText(timedOut.Limit))
				result.failedManifests = append(result.failedManifests, step.manifests...)
				result.failedCommand = command
				result.ends[i].problem = shortCommand(command) + " " + timedOutText(timedOut.Limit)
			case run.Err != nil:
				result.failed++
				result.err = run.Err
				result.failedNames = append(result.failedNames, step.lockfile)
				result.failedManifests = append(result.failedManifests, step.manifests...)
				result.failedCommand, result.reason = command, toolErrorLine(run.Tail, run.Err)
				result.ends[i].problem = shortCommand(command) + " failed"
				var missing *toolrun.NotFoundError
				if errors.As(run.Err, &missing) {
					result.ends[i].problem = run.Err.Error()
				}
			default:
				result.ends[i].ok = true
				result.done++
				result.updated = append(result.updated, step.manifests...)
			}
			if result.stopped {
				break
			}
		}
		result.wrote, _ = readWatchedFileStates(nil, lockfileWritePaths(ran))
		return result
	}
}

// lockfileWritePaths are the files steps' commands may write: each
// lockfile and the manifests it covers (go mod tidy rewrites go.mod).
func lockfileWritePaths(steps []lockfileRefresh) []string {
	var paths []string
	for _, step := range steps {
		if step.path != "" && !step.restores {
			paths = append(paths, step.path)
		}
		paths = append(paths, step.manifests...)
	}
	slices.Sort(paths)
	return slices.Compact(paths)
}

func (m *App) handleLockfilesRefreshed(msg lockfilesRefreshedMsg) ui.Effect {
	m.eco.refreshing = 0
	endToolJob(&m.refreshJob)
	for _, manifest := range msg.updated {
		delete(m.eco.edited, manifest)
	}
	problem := "lockfile update failed"
	if msg.restores == msg.runs && msg.runs > 0 {
		problem = "LibMan restore failed"
	}
	m.markProjects(msg.failedManifests, msg.updated, problem)
	held := m.heldWatchChanges
	m.refreshWrites, m.heldWatchChanges = nil, nil
	// The runs of Ctrl+U or Ctrl+A end with the run's one reload, also for
	// the manifests it wrote before them.
	shown := m.shown != nil && msg.action == m.shown.action
	if shown {
		m.shownRunsEnded(msg)
	}
	if msg.done > 0 || msg.stopped || (shown && m.shown.wrote) {
		// The files the commands wrote are guget's own from now on, also
		// to a watcher change that arrives before the reload below ends.
		m.watchInputs.acknowledge(msg.wrote)
		// A stopped tool may have written part of its work; the reload
		// shows the files as they are, and says why without claiming an
		// update that did not happen. The files the tool wrote are guget's
		// own change: the watcher must not reload them again.
		reason := "lockfiles updated"
		switch {
		case msg.done > 0:
		case msg.stopped:
			reason = "lockfile command stopped"
		default:
			reason = "package files changed"
		}
		m.requestReload(reloadRequestedMsg{reason: reason, selection: m.asyncReloadSelection(), acknowledge: msg.wrote})
	} else if len(held) > 0 {
		// Nothing succeeded, yet the files changed: show them as they are.
		m.requestReload(reloadRequestedMsg{reason: "disk changes detected", paths: held, automatic: true})
	}
	status, isErr := m.lockfileRefreshStatus(msg)
	return m.finishJob(lockfileOutcome(msg, status, isErr))
}

// lockfileRefreshStatus is lockfileRefreshSummary with a failure's reason
// fitted to the status row: the reason last, or, when the row cannot hold
// it, the pointer to the log first.
func (m *App) lockfileRefreshStatus(msg lockfilesRefreshedMsg) (string, bool) {
	status, isErr := lockfileRefreshSummary(msg)
	if !isErr || msg.reason == "" || msg.stopped || msg.timedOut != "" || msg.runs != 1 {
		return status, isErr
	}
	head := strings.TrimSuffix(status, "; l for logs")
	reason := m.relativeText(msg.reason)
	if text := head + " (" + reason + "); l for logs"; style.Width(text) <= m.layoutWidth()-6 {
		return text, true
	}
	return head + " (l for logs): " + reason, true
}

// relativeText shortens the workspace's paths in a tool's message.
func (m *App) relativeText(text string) string {
	if m.projectDir == "" || m.projectDir == "." {
		return text
	}
	root := strings.TrimRight(m.projectDir, `/\`)
	text = strings.ReplaceAll(text, root+string(filepath.Separator), "")
	return strings.ReplaceAll(text, root+"/", "")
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
		if msg.subject != "" && msg.done < msg.planned {
			text += "; " + msg.subject + " not updated"
		}
		return text, msg.failed > 0
	case msg.subject != "" && msg.timedOut != "" && msg.runs == 1:
		return "✗ " + msg.subject + " not updated: " + shortCommand(msg.failedCommand) + " " + timedOutText(msg.timeout) + "; l for logs", true
	case msg.timedOut != "" && msg.runs == 1:
		return "✗ " + gerund + " " + msg.only + " " + timedOutText(msg.timeout) + "; l for logs", true
	case msg.timedOut != "":
		return fmt.Sprintf("✗ %d of %d failed (%s timed out after %s, the tool-timeout setting); l for logs", msg.failed, msg.runs, msg.timedOut, toolrun.FormatDuration(msg.timeout)), true
	case msg.err != nil && msg.runs == 1 && strings.Contains(msg.err.Error(), "not installed"):
		if msg.subject != "" {
			return "✗ " + msg.subject + " not updated: " + msg.err.Error(), true
		}
		return "✗ Could not " + verb + " " + msg.only + ": " + msg.err.Error(), true
	case msg.err != nil && msg.runs == 1 && msg.subject != "":
		return "✗ " + msg.subject + " not updated: " + shortCommand(msg.failedCommand) + " failed; l for logs", true
	case msg.err != nil && msg.runs == 1:
		return "✗ " + gerund + " " + msg.only + " failed; l for logs", true
	case msg.err != nil && msg.subject != "":
		return fmt.Sprintf("✗ %s not updated in %d of %d lockfiles%s; l for logs", msg.subject, msg.failed, msg.runs, parenList(msg.failedNames)), true
	case msg.err != nil && msg.restores == 0:
		return fmt.Sprintf("✗ %d of %d lockfiles failed to update%s; l for logs", msg.failed, msg.runs, parenList(msg.failedNames)), true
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
	anyRestore := slices.ContainsFunc(m.eco.projects, restores)
	// Every render asks, so this reads no file: a lockfile is enough.
	anyLockfile := slices.ContainsFunc(m.eco.projects, func(p *ecoProject) bool { return !restores(p) && p.project.Lockfile != "" })
	if eco := m.selectedEco(); eco != nil {
		// r does the selected project's part; R everything, as on All
		// Projects.
		switch {
		case restores(eco) && anyLockfile:
			return kv{"r/R", "restore/all + lockfiles"}
		case restores(eco):
			return kv{"r/R", "restore/all"}
		case anyRestore:
			return kv{"r/R", "lockfile/all + restore"}
		}
		return kv{"r/R", "lockfile/all"}
	}
	switch {
	case anyRestore && anyLockfile:
		return kv{"r/R", "restore + lockfiles"}
	case anyLockfile:
		return kv{"r/R", "lockfiles"}
	}
	return kv{"r/R", "restore/all"}
}

// restoreEverything is R: restore every .NET project and update every other
// ecosystem's lockfiles, each when there is something to do and it is not
// already running. key is the key pressed: r on All Projects does what R
// does, and an answer names the key the user pressed.
func (m *App) restoreEverything(key string) ui.Effect {
	hasDotnet := len(m.nugetProjects()) > 0
	hasLockfiles := len(lockfileRefreshes(m.eco.projects, nil)) > 0
	if !hasDotnet && !hasLockfiles {
		return m.refusalStatus("Not restored", "this workspace has no .NET projects and no lockfiles Guget can update")
	}
	// While either half of an R runs, a second R starts nothing: the
	// restore that ended has nothing new to restore, since changes wait
	// for the lockfile half too, and running it again would only repeat
	// it.
	var running []string
	if m.ctx.Restoring {
		running = append(running, "the restore")
	}
	if m.eco.refreshing > 0 {
		running = append(running, m.refreshWait())
	}
	if len(running) > 0 {
		// Said on the running line, which hides the status row.
		verb := " is"
		if len(running) > 1 {
			verb = " are"
		}
		return m.noticeStatus(key + ": " + joinAnd(running) + verb + " already running; esc stops it")
	}
	// The restore and the lockfile updates are one entry of the history.
	m.actionTitle = "restore all"
	var effects []ui.Effect
	if hasDotnet {
		effects = append(effects, m.restore(scopeAll))
	}
	if hasLockfiles {
		effects = append(effects, m.refreshLockfiles(m.eco.projects))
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
