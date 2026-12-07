package main

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/model"
	ui "github.com/nulifyer/guget/internal/ui"
)

// A package action never waits for a package manager. It writes its
// manifest edit and reloads at once, so the row shows the change; the
// lockfile commands the edit needs (npm install --package-lock-only, a
// lockfile move such as npm update react --package-lock-only) run after it
// in the background, as one tool job at a time.
//
// Edits saved while a job runs wait for it and then run together: each
// lockfile's moves are joined into as few tool runs as its tool allows,
// and each lockfile is updated once for all the edits since its last
// update. However many packages are updated meanwhile, a lockfile is
// updated at most twice: the run that was going, and one more for what
// came after it.
//
// The tools' lockfile-only commands never write the manifests (checked for
// npm, pnpm, Yarn 1 and 2+, Bun, Cargo, uv and Poetry), so an edit may
// write a manifest while its lockfile command runs; the next run brings
// the lockfile along. Other tools may write them (go mod tidy rewrites
// go.mod), so their projects' package actions wait for the command, as
// they do for a restore of the project (manifestConflict).

// lockfileEdit is a saved package change whose lockfile commands wait or
// run.
type lockfileEdit struct {
	// key and title are the key that made the change and its history
	// title ("remove lodash"; empty for the default), for the history.
	key, title string
	// subject is the package changed, and eco its ecosystem.
	subject string
	eco     ecosystem.ID
	// done is the status once its commands alone succeed, as the change
	// words it with the lockfile counted: "Updated react to 19.3.1 (2
	// files)".
	done string
	// saved is set when the change wrote manifests; savedAs says what it
	// did to the package ("removed"), or "saved" when empty.
	saved   bool
	savedAs string
	// logged is set when a "Saved" line already reported the change: the
	// run that brings its lockfile along then reports only the lockfile.
	logged bool
	// moves are the lockfile moves (an update inside the declared spec),
	// and refreshes the lockfile updates its manifest edits need, planned
	// from the files as written.
	moves, refreshes []lockfileRefresh
	// selection is where the cursor goes after the run's reload when the
	// run brings along this change alone.
	selection *reloadSelection
}

// manifests are the projects e's commands bring up to date.
func (e lockfileEdit) manifests() []string {
	var out []string
	for _, step := range append(slices.Clone(e.moves), e.refreshes...) {
		out = append(out, step.manifests...)
	}
	return out
}

// deferLockfile adds e to the lockfile work waiting for the next job.
func (m *App) deferLockfile(e lockfileEdit) {
	if len(e.moves) == 0 && len(e.refreshes) == 0 {
		return
	}
	m.lockWaiting = append(m.lockWaiting, e)
}

// lockfileBusy reports whether a job runs that the edits' lockfile work
// must wait for, or Ctrl+U runs, whose own job follows its edits.
func (m *App) lockfileBusy() bool {
	return m.refreshJob != nil || m.eco.refreshing > 0 || m.shown != nil
}

// pumpLockfiles starts the lockfile work that waits, once no tool job
// runs, nothing is being saved, and the workspace on screen is the one on
// disk; then a restore r or R asked for while the work ran.
func (m *App) pumpLockfiles() ui.Effect {
	if m.lockfileBusy() || m.ctx.Saving || m.workspaceStale {
		return nil
	}
	if len(m.lockWaiting) > 0 {
		return m.startWaitingLockfiles()
	}
	if len(m.restoreWaiting) > 0 {
		return m.startWaitingRestore()
	}
	return nil
}

// startWaitingLockfiles runs the waiting lockfile work as one job: the
// moves, joined per lockfile, then each lockfile's update once.
func (m *App) startWaitingLockfiles() ui.Effect {
	edits := m.lockWaiting
	m.lockWaiting = nil
	steps := m.lockfileRunSteps(edits)
	if len(steps) == 0 {
		return nil
	}
	var subjects []string
	saved, savedAs := false, edits[0].savedAs
	for _, e := range edits {
		if !slices.Contains(subjects, e.subject) {
			subjects = append(subjects, e.subject)
		}
		saved = saved || e.saved
		if e.savedAs != savedAs {
			savedAs = ""
		}
	}
	job := lockfileJob{subject: joinAnd(subjects), saved: saved, savedAs: savedAs}
	if len(edits) == 1 && !edits[0].logged {
		// The change's own result, as when nothing else ran: "Updated
		// react to 19.3.1 (2 files)".
		job.success, job.selection = edits[0].done, edits[0].selection
	} else {
		job.success = "Updated " + lockfilesText(steps) + " for " + joinAnd(subjects)
	}
	// The job is an action of its own, under the key of the change it
	// brings along first.
	key, title, action := m.actionKey, m.actionTitle, m.keyAction
	m.actionKey, m.actionTitle, m.keyAction = edits[0].key, "", nil
	if len(edits) == 1 {
		m.actionTitle = edits[0].title
	}
	effect := m.runLockfileSteps(steps, job)
	if m.refreshJob != nil {
		m.lockRunning = edits
		if len(edits) > 1 || edits[0].logged {
			m.refreshJob.action.Note(logging.LevelInfo, "Brings the lockfile along for "+joinAnd(subjects))
		}
	}
	m.actionKey, m.actionTitle, m.keyAction = key, title, action
	return effect
}

// lockfilesText names the lockfiles steps update: "package-lock.json",
// or "2 lockfiles".
func lockfilesText(steps []lockfileRefresh) string {
	var paths []string
	for _, step := range steps {
		if !slices.Contains(paths, step.path) {
			paths = append(paths, step.path)
		}
	}
	if len(paths) == 1 {
		return steps[0].lockfile
	}
	return plural(len(paths), "lockfile")
}

// lockfileRunSteps are the commands that bring edits' lockfiles along:
// the moves of each lockfile joined into as few runs as its tool allows
// (ecosystem.BatchMoves), in the order the lockfiles were first edited,
// then each lockfile's update once. A lockfile's update planned after
// another edit supersedes the one planned before it: it was planned from
// the manifests with both edits written, and with every pending change.
func (m *App) lockfileRunSteps(edits []lockfileEdit) []lockfileRefresh {
	type group struct {
		eco   ecosystem.ID
		moves []lockfileRefresh
	}
	var groups []*group
	byLock := map[string]*group{}
	for _, e := range edits {
		for _, move := range e.moves {
			key := move.path + "\x00" + move.lockfile
			g := byLock[key]
			if g == nil {
				g = &group{eco: e.eco}
				byLock[key] = g
				groups = append(groups, g)
			}
			g.moves = append(g.moves, move)
		}
	}
	var steps []lockfileRefresh
	for _, g := range groups {
		lists := make([][]ecosystem.Command, len(g.moves))
		for i, move := range g.moves {
			lists[i] = move.commands
		}
		for _, run := range ecosystem.BatchMoves(m.adapterOf(g.eco), lists) {
			step := g.moves[run.Moves[0]]
			step.commands = run.Commands
			step.manifests = nil
			for _, k := range run.Moves {
				for _, manifest := range g.moves[k].manifests {
					if !slices.Contains(step.manifests, manifest) {
						step.manifests = append(step.manifests, manifest)
					}
				}
			}
			steps = append(steps, step)
		}
	}
	var refreshes []lockfileRefresh
	at := map[string]int{}
	for _, e := range edits {
		for _, step := range e.refreshes {
			i, seen := at[step.path]
			if !seen {
				at[step.path] = len(refreshes)
				refreshes = append(refreshes, step)
				continue
			}
			manifests := refreshes[i].manifests
			refreshes[i] = step
			for _, manifest := range manifests {
				if !slices.Contains(refreshes[i].manifests, manifest) {
					refreshes[i].manifests = append(slices.Clone(refreshes[i].manifests), manifest)
				}
			}
		}
	}
	return append(steps, refreshes...)
}

// adapterOf is the adapter that loads ecosystem id's projects, or nil.
func (m *App) adapterOf(id ecosystem.ID) ecosystem.Adapter {
	for _, p := range m.eco.projects {
		if p.project.Ecosystem == id {
			return p.adapter
		}
	}
	return nil
}

// lockfileRunEnded forgets the edits the ended job brought along, and
// keeps the pending changes of the manifests that edits still waiting
// will update.
func (m *App) lockfileRunEnded(updated []string) {
	m.lockRunning = nil
	for _, manifest := range updated {
		if !m.lockfileWaitsFor(manifest) {
			delete(m.eco.edited, manifest)
		}
	}
}

// lockfileWaitsFor reports whether waiting lockfile work updates manifest.
func (m *App) lockfileWaitsFor(manifest string) bool {
	for _, e := range m.lockWaiting {
		if slices.Contains(e.manifests(), manifest) {
			return true
		}
	}
	return false
}

// dropWaitingLockfiles is esc's part for the waiting lockfile work: it
// does not start, and the log says which saved changes keep their
// lockfiles behind.
func (m *App) dropWaitingLockfiles() {
	if len(m.lockWaiting) == 0 && len(m.restoreWaiting) == 0 {
		return
	}
	var names []string
	for _, e := range m.lockWaiting {
		if !slices.Contains(names, e.subject) {
			names = append(names, e.subject)
		}
	}
	if len(names) > 0 {
		logging.Info("esc: the lockfile update for %s does not run; the manifest changes stay saved, and r restores", joinAnd(names))
	}
	if len(m.restoreWaiting) > 0 {
		logging.Info("Dropped the restore queued after the lockfile update")
	}
	m.lockWaiting, m.restoreWaiting = nil, nil
}

// lockfileRowState says whether row's package has lockfile work: "running"
// while a job brings it along, "waiting" while the work waits for the job
// before it, or "".
func (m *App) lockfileRowState(row packageRow) string {
	if row.eco == nil {
		return ""
	}
	id := row.eco.project().project.Ecosystem
	has := func(edits []lockfileEdit) bool {
		return slices.ContainsFunc(edits, func(e lockfileEdit) bool { return e.eco == id && model.SamePackage(id, e.subject, row.name) })
	}
	switch {
	case has(m.lockRunning):
		return "running"
	case has(m.lockWaiting):
		return "waiting"
	}
	return ""
}

// lockfileRowNotice is the detail panel's note for a row whose lockfile
// work waits or runs, or "".
func (m *App) lockfileRowNotice(row packageRow) string {
	switch m.lockfileRowState(row) {
	case "running":
		command := ""
		if m.refreshJob != nil {
			command = " (" + m.refreshJob.command + ")"
		}
		return "Guget is bringing the lockfile along now" + command + "; the row shows the locked version when it ends."
	case "waiting":
		return "The change is saved. Its lockfile is updated once the running command ends, together with every change made meanwhile."
	}
	return ""
}

// manifestConflict is why a package action on projects (manifest paths)
// must wait, or "": a restore of one of them runs, or a lockfile command
// that may write their manifests (go mod tidy), or Ctrl+U, whose edits and
// lockfile runs are one batch. A save or reload waits app-wide, briefly
// (actionBusy).
func (m *App) manifestConflict(manifests []string) string {
	if m.shown != nil {
		return m.shown.key + " is running"
	}
	job := m.refreshJob
	if job == nil {
		return ""
	}
	for target, covered := range job.manifests {
		for _, manifest := range manifests {
			if !slices.Contains(covered, manifest) {
				continue
			}
			if m.eco.restoring {
				return "the restore of " + target + " is running"
			}
			if !m.lockfileStepKeepsManifests(target) {
				return shortCommand(job.command) + " may rewrite " + filepath.Base(manifest)
			}
		}
	}
	return ""
}

// lockfileStepKeepsManifests reports whether every command of the running
// job on target is one whose lockfile-only mode never writes a manifest.
func (m *App) lockfileStepKeepsManifests(target string) bool {
	for _, step := range m.runningSteps {
		if m.workspacePath(step.path) != target {
			continue
		}
		for _, c := range step.commands {
			if !keepsManifests(c.Argv) {
				return false
			}
		}
	}
	return true
}

// keepsManifests reports whether argv is a lockfile command that never
// writes the manifests, as tried with each tool: npm install
// --package-lock-only and npm update --package-lock-only --no-save, pnpm
// install --lockfile-only, yarn install (1 and 2+), bun install
// --lockfile-only, cargo update, uv lock and poetry lock or update --lock.
// go mod tidy and go get rewrite go.mod; tools not tried (pdm,
// pip-compile) count as writing them.
func keepsManifests(argv []string) bool {
	if len(argv) < 2 {
		return false
	}
	has := func(flag string) bool { return slices.Contains(argv, flag) }
	switch filepath.Base(argv[0]) {
	case "npm", "npm.cmd":
		return (argv[1] == "install" || argv[1] == "update") && has("--package-lock-only") && (argv[1] == "install" || has("--no-save"))
	case "pnpm", "pnpm.cmd":
		return argv[1] == "install" && has("--lockfile-only")
	case "yarn", "yarn.cmd":
		return argv[1] == "install"
	case "bun", "bun.exe":
		return argv[1] == "install" && has("--lockfile-only")
	case "cargo", "cargo.exe":
		return argv[1] == "update"
	case "uv", "uv.exe":
		return argv[1] == "lock"
	case "poetry", "poetry.exe":
		return argv[1] == "lock" || (argv[1] == "update" && has("--lock"))
	}
	return false
}

// waitRestore queues r or R's restore of projects (key) behind the
// running lockfile job, which may be updating the same lockfiles.
func (m *App) waitRestore(key string, projects []*ecoProject) ui.Effect {
	m.restoreWaiting, m.restoreWaitingKey = slices.Clone(projects), key
	logging.Info("Queued %s until the lockfile update finishes", key)
	return m.noticeStatus(key + ": the restore starts once the lockfile update ends")
}

// startWaitingRestore starts the restore waitRestore queued, of the
// projects as they are now loaded.
func (m *App) startWaitingRestore() ui.Effect {
	var projects []*ecoProject
	for _, waiting := range m.restoreWaiting {
		for _, p := range m.eco.projects {
			if p.project.Manifest == waiting.project.Manifest && !slices.Contains(projects, p) {
				projects = append(projects, p)
			}
		}
	}
	key := m.restoreWaitingKey
	m.restoreWaiting, m.restoreWaitingKey = nil, ""
	if len(projects) == 0 {
		return nil
	}
	savedKey, title, action := m.actionKey, m.actionTitle, m.keyAction
	m.actionKey, m.actionTitle, m.keyAction = key, "", nil
	effect := m.restoreEcoProjects(projects)
	m.actionKey, m.actionTitle, m.keyAction = savedKey, title, action
	return effect
}

// editLockfileRunning reports whether the running lockfile job brings
// edits' lockfiles along, which a restore asked for meanwhile waits for.
func (m *App) editLockfileRunning() bool {
	return m.refreshJob != nil && len(m.lockRunning) > 0 && !m.eco.restoring
}

// lockWaitingNote is the running line's note of the saved changes whose
// lockfiles come next: "lockfile next: react-dom, vite", or "".
func (m *App) lockWaitingNote() string {
	var names []string
	for _, e := range m.lockWaiting {
		if !slices.Contains(names, e.subject) {
			names = append(names, e.subject)
		}
	}
	if len(names) == 0 {
		return ""
	}
	return "lockfile next: " + strings.Join(names, ", ")
}
