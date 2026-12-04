package main

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/set"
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

func (m *App) startInitialLoad() {
	m.workspaceGeneration++
	names := distinctPackageNames(m.ctx.ParsedProjects, m.ctx.PropsProjects)
	if m.ctx.Results == nil {
		m.ctx.Results = make(map[string]nugetResult, len(names))
	}
	m.startPackageFetch(names, true)
	m.rebuildPackageRows()
	m.refreshDetail()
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
	if m.metadataCancel != nil {
		m.metadataCancel()
	}
	var previous *workspaceSnapshot
	reuseServices := req.reason == "package files changed" || req.automatic && len(req.paths) > 0
	for _, path := range req.paths {
		if strings.EqualFold(filepath.Base(path), "nuget.config") {
			reuseServices = false
			break
		}
	}
	if reuseServices {
		previous = &workspaceSnapshot{Sources: m.ctx.Sources, NugetServices: m.ctx.NugetServices}
	}

	go func() {
		if req.automatic && len(req.paths) > 0 {
			logging.Info("Workspace change detected: %s", formatReloadPaths(m.projectDir, req.paths))
		} else {
			logging.Info("Reload requested: %s", reloadStatusText(req))
		}
		snapshot, err := loadWorkspaceReusingServices(m.lifecycle, m.projectDir, m.scanOptions, previous)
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
	return m.eco.loading && len(m.eco.projects) == 0 && len(m.ctx.ParsedProjects) == 0 && len(m.ctx.PropsProjects) == 0
}

func (m *App) handleWorkspaceReloaded(msg workspaceReloadedMsg) {
	if msg.generation != m.workspaceGeneration {
		return
	}
	m.firstScan = false
	if msg.err != nil {
		m.ctx.Reloading = false
		m.workspaceStale = true
		// The prior generation was canceled when the reload began. Resume its
		// unresolved packages against the workspace that remains on screen.
		names := make([]string, 0, len(m.ctx.PendingPackages))
		for name := range m.ctx.PendingPackages {
			names = append(names, name)
		}
		m.startPackageFetch(names, false)
		m.setStatus("▲ Reload failed; fix files and Ctrl+R: "+msg.err.Error(), true)
		m.maybeStartQueuedReload()
		return
	}

	currentSourceSig := m.sourceSignature
	nextSourceSig := workspaceSourceSignature(msg.snapshot.Sources, msg.snapshot.SourceMapping)
	invalidateAll := currentSourceSig != "" && currentSourceSig != nextSourceSig
	if invalidateAll {
		go logging.Info("NuGet source configuration changed; refreshing all package metadata")
	}

	before := m.packageSelection()
	offset := m.detail.vp.YOffset()
	previousScopes := packageScopesFor(m.ctx.SourceMapping, m.ctx.ParsedProjects, m.ctx.PropsProjects)
	m.applyWorkspaceSnapshot(msg.snapshot)
	m.startEcosystemLoad(msg.snapshot)
	m.workspaceStale = false
	m.sourceSignature = nextSourceSig

	nextResults, toFetch := planPackageReload(msg.snapshot, m.ctx.Results, invalidateAll, previousScopes)
	m.ctx.Results = nextResults
	m.startPackageFetch(toFetch, false)
	selectedPackage := m.packageSelection().name
	m.rebuildPackageRows()
	m.selectPackageByName(selectedPackage)
	m.refreshDetail()
	if samePackageIdentity(m.packageSelection(), before) {
		m.detail.vp.SetYOffset(offset)
	}

	// Disk state is authoritative now. Metadata continues independently so a
	// slow package source cannot prevent actions on packages already resolved.
	m.finishReloadSuccess()
}

func (m *App) applyWorkspaceSnapshot(snapshot *workspaceSnapshot) {
	selection := m.activeReload.selection
	applySelection := selection != nil && selection.origin == m.packageSelection()
	selectedProjectKey := m.selectedItemKey()

	selectedPackage := ""
	if m.packages.cursor >= 0 && m.packages.cursor < len(m.packages.rows) {
		selectedPackage = m.packages.rows[m.packages.cursor].ref.Name
	}

	if m.watchInputs != nil {
		// Keep watching the other ecosystems' inputs; their load after this
		// snapshot replaces the list.
		m.watchInputs.setPaths(mergeWorkspaceInputPaths(workspaceInputPaths(m.projectDir, snapshot), m.eco.inputs), snapshot.FileRevisions)
	}
	m.sourceInputRevisions = snapshot.InputRevisions
	m.ctx.ParsedProjects = snapshot.ParsedProjects
	m.ctx.PropsProjects = snapshot.PropsProjects
	m.ctx.NugetServices = snapshot.NugetServices
	m.ctx.Sources = snapshot.Sources
	m.ctx.SourceMapping = snapshot.SourceMapping
	m.projects.items = m.projectItems()
	m.selectProjectByKey(selectedProjectKey)

	m.rebuildPackageRows()
	if applySelection && selection.keepRow {
		m.packages.cursor = min(selection.origin.cursor, max(0, len(m.packages.rows)-1))
		m.clampOffset()
		// The other ecosystems' rows change when their load and assessment
		// arrive; the cursor keeps its row through those too.
		m.eco.keepRow, m.eco.keepRowAt = len(m.eco.projects) > 0, m.packages.cursor
	} else if applySelection {
		m.packages.atTop = false
		m.selectPackageByName(selection.name)
	} else {
		m.selectPackageByName(selectedPackage)
	}
	// Apply an action's selection once. Later watcher reloads preserve whatever
	// the user is reading, and metadata replies preserve the resulting package.
	m.activeReload.selection = nil
}

func buildProjectItems(parsedProjects []*ParsedProject, propsProjects []*ParsedProject) []projectItem {
	items := []projectItem{{name: "All Projects", project: nil}}
	for _, p := range parsedProjects {
		items = append(items, projectItem{name: p.FileName, project: p})
	}
	for _, p := range propsProjects {
		items = append(items, projectItem{name: p.FileName, project: p})
	}
	slices.SortStableFunc(items[1:], func(a, b projectItem) int {
		return strings.Compare(filepath.Dir(a.project.FilePath), filepath.Dir(b.project.FilePath))
	})
	return items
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
		if strings.EqualFold(row.ref.Name, name) {
			m.packages.cursor = i
			m.clampOffset()
			return
		}
	}
	m.packages.cursor = min(max(0, m.packages.cursor), max(0, len(m.packages.rows)-1))
	m.clampOffset()
}

func (m *App) startPackageFetch(names []string, initial bool) {
	if m.metadataCancel != nil {
		m.metadataCancel()
		m.metadataCancel = nil
	}
	m.ctx.LoadingDone = 0
	m.ctx.LoadingTotal = len(names)
	m.ctx.PendingPackages = set.New[string]()
	for _, name := range names {
		m.ctx.PendingPackages.Add(name)
	}

	if initial {
		m.ctx.Loading = len(names) > 0
	} else {
		m.ctx.Loading = false
	}

	if len(names) == 0 {
		m.ctx.Loading = false
		return
	}

	ctx, cancel := context.WithCancel(m.lifecycle)
	m.metadataCancel = cancel
	scopes := packageScopesFor(m.ctx.SourceMapping, m.ctx.ParsedProjects, m.ctx.PropsProjects)
	fetchPackageMetadataAsync(ctx, m.send, m.workspaceGeneration, m.ctx.NugetServices, m.ctx.SourceMapping, scopes, names)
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
	if m.picker.app != nil {
		m.picker.closeOverlay()
	}
	m.picker.addMode = false
	m.picker.targetProject = nil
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
	m.confirmUpdate.project = nil

	if m.locationPick.app != nil {
		m.locationPick.closeOverlay()
	}
	m.locationPick.targetProject = nil
	m.locationPick.targets = nil

	if m.projectPick.app != nil {
		m.projectPick.closeOverlay()
	}
	m.projectPick.items = nil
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
