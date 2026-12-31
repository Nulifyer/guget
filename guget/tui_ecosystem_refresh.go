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
// package manager's resolver, so r runs the tool's install for the selected
// project (and R for every project), which brings its lockfile up to date
// and makes the moves that wait for it (tui_lockfile_pending.go). Nothing
// else runs a tool. Workspace members share their root's lockfile, so each
// command runs once however many projects need it.

type lockfilesRefreshedMsg struct {
	// action is the history entry the commands are steps of.
	action       *history.Action
	runs, failed int
	// restores counts the runs that restore a project (an install, or
	// LibMan's libraries) rather than only update a lockfile; allRestore
	// is set when every planned run does, whether or not it ran.
	restores   int
	allRestore bool
	only       string // the lockfile of a single run
	err        error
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
	// wrote are the revisions, read once the commands ended, of the files
	// the commands may have written: guget's own changes, which the file
	// watcher must not reload a second time.
	wrote map[string]watchedFileState
	// ends say how each planned step ended, in order.
	ends []stepEnd
	// notices are what successful runs hide that the user must know, such
	// as install scripts an install skipped (lockfileRefresh.noticeOf),
	// each "web: npm skipped esbuild's install script (allowScripts)".
	notices []string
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

// restoreEcoProjects is r and R for projects of every ecosystem but NuGet:
// it runs their restore commands (npm install, uv sync, cargo fetch, libman
// restore) off the event loop, one after another, continuing past
// failures, with the lockfile moves that wait for them. Esc stops them.
func (m *App) restoreEcoProjects(projects []*ecoProject) ui.Effect {
	steps := restoreRefreshes(projects, m.eco.edited, m.eco.moves)
	if len(steps) == 0 {
		return nil
	}
	if m.ctx.Saving {
		// The tool would read manifests guget is still writing.
		return m.errorStatus("Not restored: wait for the save to finish, then press r again")
	}
	var manifests []string
	for _, step := range steps {
		manifests = append(manifests, step.manifests...)
	}
	moves := m.eco.moves.covering(manifests)
	effect := m.runLockfileSteps(steps)
	if len(moves) > 0 && m.refreshJob != nil {
		parts := make([]string, len(moves))
		for i, move := range moves {
			parts[i] = move.name + " " + move.version + " in " + m.relativePath(move.lockfile)
		}
		m.refreshJob.action.Note(logging.LevelInfo, "Makes the lockfile moves that waited for r: "+strings.Join(parts, ", "))
	}
	return effect
}

// runLockfileSteps runs steps' commands off the event loop as one tool job,
// one step after another, continuing past failures. Esc stops them.
func (m *App) runLockfileSteps(steps []lockfileRefresh) ui.Effect {
	if m.eco.refreshing > 0 {
		return m.errorStatus("Lockfile not updated: wait for " + m.refreshWait() + " to finish, then try again")
	}
	m.eco.refreshing = len(steps)
	m.eco.restoring = allRestore(steps)
	m.runningSteps = steps
	targets := make([]string, len(steps))
	for i, step := range steps {
		targets[i] = m.workspacePath(step.path)
	}
	verb, many := "update", "lockfiles"
	if m.eco.restoring {
		verb, many = "restore", "projects"
	}
	m.beginJobBatch()
	toolJob, ctx, report := m.startToolJob(actionTitleFor(verb, targets, many), len(steps), toolCommandText(steps[0].commands[0].Argv), targets[0])
	m.refreshJob = toolJob
	toolJob.manifests = map[string][]string{}
	for i, step := range steps {
		toolJob.manifests[targets[i]] = append(toolJob.manifests[targets[i]], step.manifests...)
	}
	m.refreshWrites = lockfileWritePaths(steps)
	logging.Debug("%s started: %s", strings.ToUpper(steps[0].gerund()[:1])+steps[0].gerund()[1:], strings.Join(targets, ", "))
	timeout, restoring := m.toolTimeout, m.eco.restoring
	root, projects, moves := m.projectDir, slices.Clone(m.eco.projects), slices.Clone(m.eco.moves)
	return func() ui.Event {
		result := lockfilesRefreshedMsg{action: history.FromContext(ctx), planned: len(steps), allRestore: restoring}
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
				if step.restores {
					result.restores--
				}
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
				if short, full := step.noticeOf(run); short != "" {
					result.notices = append(result.notices, step.lockfile+": "+short)
					history.FromContext(ctx).Note(logging.LevelWarn, step.lockfile+": "+full)
				}
				if waited := moves.covering(step.manifests); len(waited) > 0 {
					for _, missed := range missedMoves(ctx, root, projects, waited) {
						result.notices = append(result.notices, step.lockfile+": "+missed.name+" stays at "+missed.at)
						history.FromContext(ctx).Note(logging.LevelWarn, missed.String())
					}
				}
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
// lockfile and the manifests it covers (go mod tidy rewrites go.mod). An
// install may write any of its project's inputs, such as the lockfile it
// creates; node_modules and virtual environments are no inputs, and the
// watcher does not walk them.
func lockfileWritePaths(steps []lockfileRefresh) []string {
	var paths []string
	for _, step := range steps {
		if step.path != "" && !step.restores {
			paths = append(paths, step.path)
		}
		paths = append(paths, step.writes...)
		paths = append(paths, step.manifests...)
	}
	slices.Sort(paths)
	return slices.Compact(paths)
}

func (m *App) handleLockfilesRefreshed(msg lockfilesRefreshedMsg) ui.Effect {
	m.eco.refreshing = 0
	m.runningSteps = nil
	endToolJob(&m.refreshJob)
	// A restore that succeeded brought its lockfile up to date with the
	// manifests and made the moves that waited for it.
	for _, manifest := range msg.updated {
		delete(m.eco.edited, manifest)
		delete(m.eco.unrestored, manifest)
	}
	m.eco.moves = m.eco.moves.done(msg.updated)
	problem := "lockfile update failed"
	if msg.restoring() {
		problem = "restore failed"
	}
	m.markProjects(msg.failedManifests, msg.updated, problem)
	held := m.heldWatchChanges
	m.refreshWrites, m.heldWatchChanges = nil, nil
	selection := m.asyncReloadSelection()
	if msg.done > 0 || msg.stopped {
		// The files the commands wrote are guget's own from now on, also
		// to a watcher change that arrives before the reload below ends.
		m.watchInputs.acknowledge(msg.wrote)
		// A stopped tool may have written part of its work; the reload
		// shows the files as they are, and says why without claiming an
		// update that did not happen. The files the tool wrote are guget's
		// own change: the watcher must not reload them again.
		reason := "lockfiles updated"
		switch {
		case msg.done > 0 && msg.restoring():
			reason = "projects restored"
		case msg.done > 0:
		case msg.stopped && msg.restoring():
			reason = "restore stopped"
		case msg.stopped:
			reason = "lockfile command stopped"
		default:
			reason = "package files changed"
		}
		m.requestReload(reloadRequestedMsg{reason: reason, selection: selection, acknowledge: msg.wrote})
	} else if len(held) > 0 {
		// Nothing succeeded, yet the files changed: show them as they are.
		m.requestReload(reloadRequestedMsg{reason: "disk changes detected", paths: held, automatic: true})
	}
	status, isErr := m.lockfileRefreshStatus(msg)
	o := lockfileOutcome(msg, status, isErr)
	if !isErr && !msg.stopped && len(msg.notices) > 0 {
		// Alone, one run's notice needs no name: "✓ Restored web · npm
		// skipped esbuild's install script (allowScripts); l for logs". In
		// a combined summary each names its project.
		o.notice = strings.Join(msg.notices, " · ")
		alone := o.notice
		if msg.runs == 1 {
			_, alone, _ = strings.Cut(alone, ": ")
		}
		o.status += " · " + alone + "; l for logs"
	}
	return m.finishJob(o)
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
	if strings.Contains(head, reason) {
		// "Restoring web failed: npm is not installed or not on PATH"
		// says it already.
		return status, true
	}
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

// restoring reports whether the commands restore projects rather than
// update lockfiles: every planned run does, or every run that ran.
func (msg lockfilesRefreshedMsg) restoring() bool {
	return msg.allRestore || (msg.restores == msg.runs && msg.runs > 0)
}

func lockfileRefreshSummary(msg lockfilesRefreshedMsg) (string, bool) {
	verb, gerund := "update", "Updating"
	if msg.restoring() || msg.restores == msg.runs {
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
		return "✗ " + gerund + " " + msg.only + " " + timedOutText(msg.timeout) + "; l for logs", true
	case msg.timedOut != "":
		return fmt.Sprintf("✗ %d of %d failed (%s timed out after %s, the tool-timeout setting); l for logs", msg.failed, msg.runs, msg.timedOut, toolrun.FormatDuration(msg.timeout)), true
	case msg.err != nil && msg.runs == 1 && strings.Contains(msg.err.Error(), "not installed"):
		return "✗ " + gerund + " " + msg.only + " failed: " + msg.err.Error(), true
	case msg.err != nil && msg.runs == 1:
		return "✗ " + gerund + " " + msg.only + " failed; l for logs", true
	case msg.err != nil && msg.restores == 0:
		return fmt.Sprintf("✗ %d of %d lockfiles failed to update%s; l for logs", msg.failed, msg.runs, parenList(msg.failedNames)), true
	case msg.err != nil && msg.restoring():
		return fmt.Sprintf("✗ %d of %d restores failed%s; l for logs", msg.failed, msg.runs, parenList(msg.failedNames)), true
	case msg.err != nil:
		return fmt.Sprintf("✗ %d of %d lockfile updates and restores failed; l for logs", msg.failed, msg.runs), true
	case msg.runs == 1:
		return "✓ " + strings.ToUpper(verb[:1]) + verb[1:] + "d " + msg.only, false
	case msg.restores == 0:
		return fmt.Sprintf("✓ Updated %d lockfiles", msg.runs), false
	case msg.restores == msg.runs:
		return fmt.Sprintf("✓ Restored %d projects", msg.runs), false
	}
	return fmt.Sprintf("✓ Updated %s and restored %s", plural(msg.runs-msg.restores, "lockfile"), plural(msg.restores, "project")), false
}

// allRestore reports whether every step restores a project (an install,
// or LibMan's libraries) rather than only updating a lockfile.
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
		return "the restore"
	}
	return "the lockfile update"
}

// ecoRefreshKeys is the footer label of r/R: every ecosystem restores, the
// selected project with r and every project with R. While lockfile moves
// wait for a restore it says how many: "restore/all · 2 moves wait".
func (m *App) ecoRefreshKeys() kv {
	key := tuiActionKey("r/R")
	if note := m.pendingMovesNote(); note != "" {
		key.v += " · " + note
	}
	return key
}

// restoreEverything is R: restore every .NET project and every other
// ecosystem's projects (npm install, uv sync, ...), each when there is
// something to do and it is not already running. key is the key pressed: r on All Projects does what R
// does, and an answer names the key the user pressed.
func (m *App) restoreEverything(key string) ui.Effect {
	hasDotnet := len(m.nugetProjects()) > 0
	hasOthers := len(restoreRefreshes(m.eco.projects, nil, m.eco.moves)) > 0
	if !hasDotnet && !hasOthers {
		if at := slices.IndexFunc(m.eco.projects, func(p *ecoProject) bool { return restoreRefusal(p) != "" }); at >= 0 {
			return m.refusalStatus("Not restored", restoreRefusal(m.eco.projects[at]))
		}
		return m.refusalStatus("Not restored", "this workspace has no project Guget can restore")
	}
	// While either half of an R runs, a second R starts nothing: the
	// restore that ended has nothing new to restore, since changes wait
	// for the other half too, and running it again would only repeat it.
	var running []string
	if m.ctx.Restoring {
		running = append(running, "the restore")
	}
	if m.eco.refreshing > 0 && !slices.Contains(running, m.refreshWait()) {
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
	// The .NET restore and the others are one entry of the history. The
	// summary names what R leaves, such as a requirements file with no
	// compile command.
	m.actionTitle = "restore all"
	m.noRestore = nil
	for _, p := range m.eco.projects {
		if !p.project.Imported && !canRestore(p) {
			m.noRestore = append(m.noRestore, m.relativePath(p.project.Manifest))
		}
	}
	var effects []ui.Effect
	if hasDotnet {
		effects = append(effects, m.restore(scopeAll))
	}
	if hasOthers {
		effects = append(effects, m.restoreEcoProjects(m.eco.projects))
	}
	return ui.Batch(effects...)
}

// refreshingStatus is the footer text while lockfile commands run; restoring
// is set when they all restore projects (allRestore).
func refreshingStatus(count int, restoring bool) string {
	switch {
	case restoring:
		return restoringStatus(count)
	case count > 1:
		return fmt.Sprintf(" updating %d lockfiles...", count)
	}
	return " updating lockfile..."
}
