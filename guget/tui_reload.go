package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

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
		if !m.ctx.Loading && !m.ctx.Saving && !m.keepWriteNotice(req) {
			m.noticeStatus("Reload queued")
		}
		return
	}

	m.ctx.Reloading = true
	m.firstScan = m.firstScan || req.reason == initialLoadReason
	m.activeReload = req
	keepNotice := m.keepWriteNotice(req)
	m.closeReloadUnsafeOverlays()
	if keepNotice {
		m.ctx.StatusLine = m.lastWriteNotice
	}

	m.workspaceGeneration++
	generation := m.workspaceGeneration
	// Saves and other disk changes keep what adapters know of their
	// sources; a manual reload or a NuGet.Config change asks again, so
	// credentials and failed sources refresh.
	reuseSources := req.reason == "package files changed" || req.automatic && len(req.paths) > 0
	for _, path := range req.paths {
		if strings.EqualFold(filepath.Base(path), "nuget.config") {
			reuseSources = false
			break
		}
	}
	if !reuseSources {
		m.eco.refreshSources = true
	}

	go func() {
		if req.automatic && len(req.paths) > 0 {
			logging.Info("Workspace change detected: %s", formatReloadPaths(m.projectDir, req.paths))
		} else {
			logging.Info("Reload requested: %s", reloadStatusText(req))
		}
		snapshot, err := scanWorkspaceWith(m.projectDir, m.scanOptions)
		if err == nil {
			err = validateWorkspaceSnapshot(snapshot)
		}
		if err != nil {
			logging.Warn("Reload failed: %v", err)
		}
		m.send(workspaceReloadedMsg{
			generation: generation,
			snapshot:   snapshot,
			request:    req,
			err:        err,
		})
	}()
}

// initialLoadReason is the reload the app starts with.
const initialLoadReason = "initial load"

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

func (m *App) handleWorkspaceReloaded(msg workspaceReloadedMsg) {
	if msg.generation != m.workspaceGeneration {
		return
	}
	m.firstScan = false
	if msg.err != nil {
		m.ctx.Reloading = false
		m.workspaceStale = true
		m.setStatus("▲ Reload failed; fix files and Ctrl+R: "+msg.err.Error(), true)
		m.maybeStartQueuedReload()
		return
	}
	m.applyWorkspaceSnapshot(msg.snapshot)
	m.startEcosystemLoad(msg.snapshot)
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
	if m.activeReload.reason == initialLoadReason {
		logging.Info("Workspace loaded")
	} else {
		logging.Info("Workspace %s (%s)", reloadStatusText(m.activeReload), m.activeReload.reason)
	}
	if m.activeReload.saveError != nil {
		m.setStatus(m.saveFailureText(m.activeReload.saveError), true)
		if m.hasPendingReload && m.pendingReload.automatic {
			m.pendingReload.saveError = m.activeReload.saveError
		}
	} else if !m.keepWriteNotice(m.activeReload) {
		m.setStatus("✓ "+reloadStatusText(m.activeReload), false)
	}
	m.maybeStartQueuedReload()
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
// they're reading.
func (m *App) closeReloadUnsafeOverlays() {
	if m.search.app != nil {
		m.search.closeOverlay()
		m.search.input.Blur()
	}
	if m.ecoPicker.app != nil {
		m.ecoPicker.closeOverlay()
	}
	if m.ecoChoice.app != nil {
		m.ecoChoice.closeOverlay()
	}
	m.eco.awaiting = ecoAwait{}

	if m.confirmRemove.app != nil {
		m.confirmRemove.closeOverlay()
		m.confirmRemove.ecoRefs = nil
	}
	if m.confirmUpdate.app != nil {
		m.confirmUpdate.closeOverlay()
	}
	m.confirmUpdate.update = nil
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
		if rel, err := filepath.Rel(rootDir, path); err == nil {
			parts = append(parts, rel)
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
	if !previous.automatic && previous.reason != "package files changed" && (next.automatic || next.reason == "package files changed") {
		next.reason = previous.reason
	}
	next.automatic = next.automatic && previous.automatic
	return next
}

func (m *App) handleWatchedWorkspaceChange(msg watchedWorkspaceChangeMsg) {
	paths := make([]string, 0, len(msg.paths))
	for _, path := range msg.paths {
		state, exists := msg.states[path]
		if !m.watchInputs.isAcknowledged(path, state, exists) {
			paths = append(paths, path)
		}
	}
	if len(paths) > 0 {
		m.requestReload(reloadRequestedMsg{reason: "disk changes detected", paths: paths, automatic: true})
	}
}
