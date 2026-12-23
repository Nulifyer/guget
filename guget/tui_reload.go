package main

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/logging"
	ui "github.com/nulifyer/guget/internal/ui"
)

// SetSender wires the ui.Runtime's Send function into the App. It must be
// called exactly once, before startInitialLoad or any requestReload, and
// before the file watcher starts. After that, m.send is treated as read-only
// by background goroutines; ui.Runtime.Send is itself goroutine-safe, so no
// further locking is required.
func (m *App) SetSender(send func(ui.Event)) {
	m.send = send
}

func (m *App) requestReload(req reloadRequestedMsg) {
	if m.send == nil {
		return
	}

	if m.ctx.Reloading || m.ctx.Saving {
		if m.hasPendingReload {
			req = mergeReloadRequests(m.pendingReload, req)
		}
		m.pendingReload = req
		m.hasPendingReload = true
		if req.reason == manualReloadReason && !m.ctx.Loading && !m.ctx.Saving {
			m.noticeStatus("Reload queued")
		}
		return
	}

	m.ctx.Reloading = true
	m.firstScan = m.firstScan || req.reason == initialLoadReason
	m.activeReload = req
	keepNotice := m.keepWriteNotice(req)
	closed := m.closeReloadUnsafeOverlays()
	if keepNotice {
		m.ctx.StatusLine = m.lastWriteNotice
	}
	if closed != "" {
		// A question the user was reading went away: say so, and how to
		// get it back.
		m.noticeStatus(closed)
	}

	m.workspaceGeneration++
	generation := m.workspaceGeneration
	// Saves, lockfile commands and other disk changes keep what adapters
	// know of their sources, and the package data of projects that did
	// not change; a manual reload or a NuGet.Config change asks again, so
	// credentials and failed sources refresh.
	reuseSources := req.reason != manualReloadReason && req.reason != initialLoadReason
	for _, path := range req.paths {
		if strings.EqualFold(filepath.Base(path), "nuget.config") {
			reuseSources = false
			break
		}
	}
	if !reuseSources {
		m.eco.refreshSources = true
	}

	walk := m.reusableWalk(req)
	go func() {
		if req.automatic && len(req.paths) > 0 {
			logging.Debug("Workspace change detected: %s", formatReloadPaths(m.projectDir, req.paths))
		} else {
			logging.Debug("Reload requested: %s", reloadStatusText(req))
		}
		if walk != nil && !regularFiles(req.wrote) {
			walk = nil
		}
		snapshot, err := scanWorkspaceReusingWalk(m.projectDir, m.scanOptions, walk)
		if err == nil {
			err = validateWorkspaceSnapshot(snapshot)
		}
		if err != nil {
			logging.Error("Reload failed: %v", err)
		}
		m.send(workspaceReloadedMsg{
			generation: generation,
			snapshot:   snapshot,
			request:    req,
			err:        err,
		})
	}()
}

// reusableWalk is the walk of the last snapshot shown when req may scan
// on it instead of walking the workspace again, or nil. That is a reload
// guget's own save alone asked for, of files that walk lists: replacing a
// listed file leaves every directory listing as it was, so a walk now
// would find the same files. A reload any disk change, a manual reload or
// a failed save asked for, or one after a save that wrote any other file,
// such as one it created, walks again. An external change the watcher
// has not reported yet is not seen by a walk reused here; the watcher
// reports it, as it does one made just after a walk.
func (m *App) reusableWalk(req reloadRequestedMsg) *workspaceTree {
	walk := m.lastWalk
	if walk == nil || len(req.wrote) == 0 || len(req.paths) > 0 || req.automatic || req.saveError != nil ||
		req.reason == manualReloadReason || req.reason == initialLoadReason {
		return nil
	}
	for _, path := range req.wrote {
		if !walk.lists(path) {
			return nil
		}
	}
	return walk
}

// regularFiles reports whether every path is a regular file now: a file
// guget wrote and then found removed is a change the walk must see.
func regularFiles(paths []string) bool {
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			return false
		}
	}
	return true
}

// initialLoadReason is the reload the app starts with; manualReloadReason
// is Ctrl+R. Only a manual reload says on the status row that it reloaded:
// a reload guget starts after its own action (a save, a lockfile update, a
// restore) leaves that action's result in place.
const (
	initialLoadReason  = "initial load"
	manualReloadReason = "manual reload"
)

// awaitingWorkspace reports whether the first scan, or the load of the
// other ecosystems' projects it found, is still running with nothing to
// show. The panels then stay empty rather than say the workspace has no
// packages, and the footer does not offer keys of an ecosystem the
// workspace may not have.
func (m *App) awaitingWorkspace() bool {
	if m.firstScan {
		return true
	}
	return m.eco.loading && len(m.eco.projects) == 0
}

// reloadProblem is err for the status row: a project Guget cannot read
// as "PATH: REASON", and every path inside the workspace relative to it, so
// the file's name and the reason fit.
func (m *App) reloadProblem(err error) string {
	text := err.Error()
	var unreadable *projectReadError
	if errors.As(err, &unreadable) {
		text = unreadable.Path + ": " + unreadable.Reason()
	}
	return m.workspaceRelative(text)
}

// workspaceRelative writes the paths inside the workspace in text relative
// to it.
func (m *App) workspaceRelative(text string) string {
	if m.projectDir == "" {
		return text
	}
	return strings.ReplaceAll(text, strings.TrimSuffix(m.projectDir, string(filepath.Separator))+string(filepath.Separator), "")
}

// loadFailedStatus is the status row for a scan that failed: on the first
// load the problem alone, on a later one after "Reload failed", and then
// the way out.
func (m *App) loadFailedStatus(err error, first bool) string {
	problem := m.reloadProblem(err)
	if first {
		var unreadable *projectReadError
		if errors.As(err, &unreadable) {
			return "▲ Cannot read " + problem + "; fix and Ctrl+R"
		}
		return "▲ Not loaded: " + problem + "; fix and Ctrl+R"
	}
	return "▲ Reload failed: " + problem + "; fix and Ctrl+R"
}

// unreadableStatus is the status row for the files the projects' load
// could not read (ecosystem.UnreadableWarning), or "" when it read them all.
func (m *App) unreadableStatus(warnings []string) string {
	var files []string
	var first string
	for _, warning := range warnings {
		path, reason, ok := ecosystem.UnreadableFile(warning)
		if !ok {
			continue
		}
		if first == "" {
			first = m.workspaceRelative(path) + ": " + m.workspaceRelative(reason)
		}
		files = append(files, path)
	}
	switch len(files) {
	case 0:
		return ""
	case 1:
		return "▲ Cannot read " + first
	}
	return fmt.Sprintf("▲ Cannot read %d files (l for logs): %s", len(files), first)
}

// noteUnreadableFiles puts the files the projects' load could not read on
// the status row, unless the row already shows a failure. Their packages
// are missing from the list, so an empty list is not the whole story.
func (m *App) noteUnreadableFiles(warnings []string) {
	if status := m.unreadableStatus(warnings); status != "" && !m.ctx.StatusIsErr {
		m.setStatus(status, true)
	}
}

// staleStatus refuses an update while the last reload failed.
const staleStatus = "Workspace is out of date; fix files and Ctrl+R before updating"

func (m *App) handleWorkspaceReloaded(msg workspaceReloadedMsg) {
	if msg.generation != m.workspaceGeneration {
		return
	}
	first := m.firstScan
	m.firstScan = false
	if msg.err != nil {
		m.ctx.Reloading = false
		m.workspaceStale = true
		m.lastWalk = nil
		m.loadFailure = m.loadFailedStatus(msg.err, first)
		m.setStatus(m.loadFailure, true)
		m.maybeStartQueuedReload()
		return
	}
	m.applyWorkspaceSnapshot(msg.snapshot)
	m.lastWalk = msg.snapshot.walk
	m.reloadIgnored = msg.snapshot.GitIgnored
	m.startEcosystemLoad(msg.snapshot)
	if m.workspaceStale && (m.ctx.StatusLine == staleStatus || m.ctx.StatusLine == m.loadFailure) {
		m.setStatus("", false) // no longer so
	}
	m.workspaceStale = false
	// Disk state is authoritative now. The projects load and their
	// packages are assessed in the background.
	m.finishReloadSuccess()
}

func (m *App) applyWorkspaceSnapshot(snapshot *workspaceSnapshot) {
	if m.watchInputs != nil {
		// Keep watching the projects' inputs; their load after this
		// snapshot replaces the list.
		m.watchInputs.setPaths(mergeWorkspaceInputPaths(workspaceInputPaths(m.projectDir, snapshot), m.eco.inputs), snapshot.FileRevisions)
		// A file guget's tool wrote just before this reload may be too new
		// for the load to take as a baseline; it is still guget's own.
		m.watchInputs.acknowledge(m.activeReload.acknowledge)
	}
	selection := m.activeReload.selection
	if selection != nil && selection.origin == m.packageSelection() {
		if selection.keepRow {
			// The rows change when the load and assessment arrive; the
			// cursor keeps its row through those.
			m.eco.keepRow, m.eco.keepRowAt = len(m.eco.projects) > 0, m.packages.cursor
		} else {
			// The package may be listed only once the projects load.
			m.packages.atTop = false
			m.eco.selectName = selection.name
			m.selectPackageByName(selection.name)
		}
	}
	// Apply an action's selection once. Later watcher reloads preserve whatever
	// the user is reading, and metadata replies preserve the resulting package.
	m.activeReload.selection = nil
}

func (m *App) selectPackageByName(name string) {
	if name == "" {
		if m.packages.cursor >= len(m.packages.rows) {
			m.packages.cursor = imax(0, len(m.packages.rows)-1)
		}
		m.clampOffset()
		return
	}
	for i, row := range m.packages.rows {
		if row.rule == nil && strings.EqualFold(row.name, name) {
			m.packages.cursor = i
			m.clampOffset()
			return
		}
	}
	m.packages.cursor = min(max(0, m.packages.cursor), max(0, len(m.packages.rows)-1))
	m.clampOffset()
}

// Keep a completed action visible while its disk changes reconcile in the background.
func (m *App) keepWriteNotice(req reloadRequestedMsg) bool {
	return (req.automatic || req.reason == "package files changed") && m.lastWriteNotice != "" &&
		m.ctx.StatusLine == m.lastWriteNotice && time.Now().Before(m.lastWriteNoticeUntil)
}

func (m *App) finishReloadSuccess() {
	m.ctx.Reloading = false
	m.noteReloaded(m.activeReload)
	if m.activeReload.saveError != nil {
		m.setStatus(m.saveFailureText(m.activeReload.saveError), true)
		if m.hasPendingReload && m.pendingReload.automatic {
			m.pendingReload.saveError = m.activeReload.saveError
		}
	} else if m.activeReload.reason == manualReloadReason {
		m.setStatus("✓ "+reloadStatusText(m.activeReload), false)
	} else if m.activeReload.automatic && !m.ctx.StatusIsErr && !m.keepWriteNotice(m.activeReload) && !m.statusJustShown() {
		// Someone else changed the files. A failure on the status row
		// stays: it is still what the user needs to read; so does what a
		// key just answered, such as a refusal or a hint.
		m.setStatus("✓ "+reloadStatusText(m.activeReload), false)
	}
	m.maybeStartQueuedReload()
}

// statusJustShownFor is how long a status row stays ahead of the
// watcher's "✓ reloaded after 1 disk change".
const statusJustShownFor = 5 * time.Second

// statusJustShown reports whether the status row holds something set in
// the last statusJustShownFor, other than an earlier reload's line or a
// write's notice, which keepWriteNotice times.
func (m *App) statusJustShown() bool {
	status := m.ctx.StatusLine
	if status == "" || strings.HasPrefix(status, "✓ reloaded") || status == m.lastWriteNotice {
		return false
	}
	return m.timeNow().Sub(m.statusAt) < statusJustShownFor
}

func (m *App) maybeStartQueuedReload() {
	if !m.hasPendingReload {
		return
	}
	req := m.pendingReload
	m.pendingReload = reloadRequestedMsg{}
	m.hasPendingReload = false
	m.requestReload(req)
}

// closeReloadUnsafeOverlays closes only the overlays that mutate project state
// or hold references to specific projects/packages that may disappear on reload.
// Read-only overlays (depTree, releaseNotes, help, sources) stay open so an
// auto-reload triggered by a disk change doesn't yank the user out of what
// they're reading. A pin question whose update queues stays open too: it
// plans again when it runs. closed is the status for a pin question it
// closed, or "".
func (m *App) closeReloadUnsafeOverlays() (closed string) {
	// Only an open overlay is closed: closing one clears the status, and
	// a reload must not clear the result of what caused it.
	if m.search.app != nil && m.search.active {
		m.search.closeOverlay()
		m.search.input.Blur()
	}
	if m.ecoPicker.app != nil && m.ecoPicker.active {
		m.ecoPicker.closeOverlay()
	}
	if m.ecoChoice.app != nil && m.ecoChoice.active {
		m.ecoChoice.closeOverlay()
	}
	m.eco.awaiting = ecoAwait{}

	if m.confirmRemove.app != nil && m.confirmRemove.active {
		m.confirmRemove.closeOverlay()
	}
	m.confirmRemove.ecoRefs = nil
	switch {
	case m.confirmUpdate.app != nil && m.confirmUpdate.active && m.confirmUpdate.queues:
		// Left open: y queues the change, which finds its package again.
	case m.confirmUpdate.app != nil && m.confirmUpdate.active:
		m.confirmUpdate.closeOverlay()
		m.confirmUpdate.update = nil
		closed = m.confirmUpdate.pkgName + ": question closed by a reload"
		if m.confirmUpdate.key != "" {
			closed += "; press " + m.confirmUpdate.key + " again"
		}
	default:
		m.confirmUpdate.update = nil
	}
	if m.confirmShown.app != nil && m.confirmShown.active {
		m.confirmShown.closeOverlay()
	}
	return closed
}

func reloadStatusText(req reloadRequestedMsg) string {
	if req.automatic {
		if n := len(req.paths); n > 0 {
			if n == 1 {
				return "reloaded after 1 disk change"
			}
			return fmt.Sprintf("reloaded after %d disk changes", n)
		}
		return "reloaded after disk changes"
	}
	return "reloaded from disk"
}

func formatReloadPaths(rootDir string, paths []string) string {
	if len(paths) == 0 {
		return "workspace files changed"
	}

	parts := make([]string, 0, len(paths))
	for _, path := range paths {
		// Written as relativePath writes paths, with "/" on every system.
		if rel, err := filepath.Rel(rootDir, path); err == nil && !strings.HasPrefix(rel, "..") {
			parts = append(parts, filepath.ToSlash(rel))
		} else {
			parts = append(parts, path)
		}
	}

	if len(parts) > 4 {
		return strings.Join(parts[:4], ", ") + fmt.Sprintf(" (+%d more)", len(parts)-4)
	}
	return strings.Join(parts, ", ")
}

// mergeReloadRequests retains every invalidation, including configuration refresh
// and error provenance, while allowing the newest explicit selection to win.
func mergeReloadRequests(previous, next reloadRequestedMsg) reloadRequestedMsg {
	paths := make(map[string]struct{}, len(previous.paths)+len(next.paths))
	for _, path := range previous.paths {
		paths[path] = struct{}{}
	}
	for _, path := range next.paths {
		paths[path] = struct{}{}
	}
	next.paths = make([]string, 0, len(paths))
	for path := range paths {
		next.paths = append(next.paths, path)
	}
	slices.Sort(next.paths)
	if next.selection == nil {
		next.selection = previous.selection
	}
	if next.saveError == nil {
		next.saveError = previous.saveError
	}
	// A merged reload reuses the last walk only if each request could.
	if len(previous.wrote) == 0 || len(next.wrote) == 0 {
		next.wrote = nil
	} else {
		next.wrote = mergeWorkspaceInputPaths(previous.wrote, next.wrote)
	}
	if len(previous.acknowledge) > 0 {
		merged := make(map[string]watchedFileState, len(previous.acknowledge)+len(next.acknowledge))
		maps.Copy(merged, previous.acknowledge)
		maps.Copy(merged, next.acknowledge)
		next.acknowledge = merged
	}
	if !previous.automatic && previous.reason != "package files changed" && (next.automatic || next.reason == "package files changed") ||
		previous.reason == manualReloadReason {
		next.reason = previous.reason
	}
	next.automatic = next.automatic && previous.automatic
	return next
}

func (m *App) handleWatchedWorkspaceChange(msg watchedWorkspaceChangeMsg) {
	paths := make([]string, 0, len(msg.paths))
	for _, path := range msg.paths {
		state, exists := msg.states[path]
		// While a load failed, a file put back as it was before is the
		// repair.
		if m.watchInputs.isAcknowledged(path, state, exists) && !m.workspaceStale {
			continue
		}
		if m.refreshJob != nil && slices.Contains(m.refreshWrites, path) {
			// The running lockfile command writes this file. Its end
			// reloads, or reloads these files if nothing succeeded.
			if !slices.Contains(m.heldWatchChanges, path) {
				m.heldWatchChanges = append(m.heldWatchChanges, path)
			}
			continue
		}
		paths = append(paths, path)
	}
	if len(paths) > 0 {
		m.requestReload(reloadRequestedMsg{reason: "disk changes detected", paths: paths, automatic: true})
	}
}

// noteReloaded logs a finished reload as one line, once the projects of
// every ecosystem have loaded and can be counted:
// "reloaded (lockfiles updated): 6 projects, 30 packages". The scan's own
// steps are debug entries.
func (m *App) noteReloaded(req reloadRequestedMsg) {
	what := "reloaded (" + req.reason + ")"
	switch {
	case req.reason == initialLoadReason:
		what = "loaded"
	case req.reason == "manual reload":
		what = "reloaded (ctrl+r)"
	case req.automatic && len(req.paths) > 0:
		what = "reloaded (" + formatReloadPaths(m.projectDir, req.paths) + " changed)"
	case req.automatic:
		what = "reloaded (workspace files changed)"
	}
	if key := m.shownReloadKey(); key != "" && req.reason != initialLoadReason && req.reason != "manual reload" {
		// The reload of a Ctrl+U run, and the watcher's of the files it
		// wrote just after it: one line, with its count, rather than one
		// per reason.
		what = "reloaded (" + key + " changes)"
	}
	m.pendingReloadLog = what
	if !m.eco.loading {
		m.logReloaded()
	}
}

// shownReloadAfter is how long after a Ctrl+U or Ctrl+A run its reloads,
// and the watcher's of the files it wrote, still count as the run's.
const shownReloadAfter = 5 * time.Second

// shownReloadKey is "ctrl+u" or "ctrl+a" while such a run, or the reloads
// just after it, run; otherwise "".
func (m *App) shownReloadKey() string {
	if m.shown != nil {
		return m.shown.key
	}
	if m.lastShownKey != "" && m.timeNow().Before(m.lastShownUntil) {
		return m.lastShownKey
	}
	return ""
}

// logReloaded writes the line noteReloaded held back for the projects to
// load.
func (m *App) logReloaded() {
	if m.pendingReloadLog == "" {
		return
	}
	line := fmt.Sprintf("%s: %s, %s", m.pendingReloadLog, plural(len(m.eco.projects), "project"), plural(m.workspacePackageCount(), "package"))
	if m.reloadIgnored > 0 {
		line += fmt.Sprintf("; %s excluded by .gitignore not searched (--%s searches them)", plural(m.reloadIgnored, "path"), includeIgnoredFlag)
	}
	m.pendingReloadLog = ""
	logging.Info("%s", line)
}

// workspacePackageCount is how many packages the workspace's projects
// declare, each counted once per ecosystem.
func (m *App) workspacePackageCount() int {
	seen := map[string]struct{}{}
	for _, p := range m.eco.projects {
		for _, dep := range p.project.Dependencies {
			seen[string(p.project.Ecosystem)+"\x00"+strings.ToLower(dep.Name)] = struct{}{}
		}
	}
	return len(seen)
}
