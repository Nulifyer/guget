package main

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/history"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/set"
	"github.com/nulifyer/guget/internal/toolrun"
	ui "github.com/nulifyer/guget/internal/ui"
	input "github.com/nulifyer/guget/internal/ui/input"
	spinner "github.com/nulifyer/guget/internal/ui/spinner"
	style "github.com/nulifyer/guget/internal/ui/style"
	viewport "github.com/nulifyer/guget/internal/ui/viewport"
)

const (
	logPanelLines       = 6
	logPanelOuterHeight = logPanelLines + 4 // borders(2) + title(1) + divider(1)
)

// The smallest terminal the TUI draws in. 70 columns leaves room for a
// window snapped to half of a 1280-pixel screen (77 columns in Windows
// Terminal); the panels shrink to fit (panelWidths).
const (
	minTerminalWidth  = 70
	minTerminalHeight = 12
)

// terminalTooSmall reports whether the terminal is smaller than the TUI
// can draw in; it then asks for a larger one.
func (m *App) terminalTooSmall() bool {
	return m.ctx.Width > 0 && (m.ctx.Width < minTerminalWidth || m.ctx.Height < minTerminalHeight)
}

// layoutWidth returns the effective width for the main content area.
func (m *App) layoutWidth() int {
	if m.ctx.Width < minTerminalWidth {
		return minTerminalWidth
	}
	return m.ctx.Width
}

type App struct {
	host      ui.Host
	ctx       *AppContext
	lifecycle context.Context
	// firstScan is set until the first workspace scan returns.
	firstScan bool

	projectDir string
	// scanOptions decides which directories reloads and the watcher search.
	scanOptions workspaceScanOptions
	send        func(ui.Event)
	mouse       bool
	// mouseCapture takes drags and the release after a press in a
	// region that drags (mouseRegion.drag).
	mouseCapture mouseHandler

	// updateTarget is the update-target policy for rows and quick updates.
	updateTarget UpdateTarget

	updateVersion        string
	updateChecksDisabled bool
	updateCachePath      string

	focus focusPanel

	// eco holds the workspace's projects, every ecosystem's.
	eco ecoState

	projects projectPanel
	packages packagePanel
	detail   detailPanel
	log      logPanel

	search        packageSearch
	confirmRemove confirmRemove
	confirmUpdate confirmUpdate
	// detailUpdates are what u and v write for detailRow, the row the
	// detail panel shows, by the version picked, "" for u (settleDetail).
	// New rows drop them.
	detailUpdates map[string]*ecoUpdate
	detailRow     *ecoRow
	confirmShown  confirmShown
	confirmQuit   confirmQuit
	ecoPicker     ecoVersionPicker
	ecoChoice     ecoChooser
	depTree       depTreeOverlay
	releaseNotes  releaseNotesOverlay
	sources       sourcesOverlay
	help          helpOverlay

	workspaceGeneration int
	// pendingReloadLog is the finished reload's log line, held until the
	// projects it found have loaded and can be counted; reloadIgnored is
	// how many paths its scan left out for .gitignore.
	pendingReloadLog string
	reloadIgnored    int
	activeReload     reloadRequestedMsg
	pendingReload    reloadRequestedMsg
	hasPendingReload bool
	watchInputs      *workspaceWatchInputs
	workspaceStale   bool
	loadFailure      string // the status of the failed load that set workspaceStale
	// lastWalk is the directory walk of the last snapshot shown, or nil
	// after a failed reload.
	lastWalk *workspaceTree

	resizeDebounceID     int
	requestID            int
	logRefreshPending    bool
	lastWriteNotice      string
	lastWriteNoticeUntil time.Time
	// queuedRestore is the restore r or R asked for during a save: the
	// NuGet projects it restores; it starts once the save is done.
	queuedRestore []*ecoProject
	// pendingRestoreChanges are files changed by package edits that no
	// successful restore has covered yet. The restore planner uses them to
	// restore affected consumers and regenerate locked lock files.
	pendingRestoreChanges []string
	// pendingElsewhere names the edited projects guget cannot restore.
	pendingElsewhere []string
	// pendingLocksBehind are the packages.lock.json files those edits left
	// behind: guget did not write them with the edit.
	pendingLocksBehind []string
	// restoringProjects is how many projects the running restore covers.
	restoringProjects int
	// savingSince is when the latest save started.
	savingSince time.Time
	// clock replaces time.Now in tests of time-dependent behavior.
	clock func() time.Time
	// restoreJob and refreshJob are the running dotnet restore and
	// lockfile update, for the footer and esc; lastToolJob numbers them.
	restoreJob, refreshJob *toolJob
	lastToolJob            int
	// toolTimeout limits each restore or lockfile command: the
	// tool-timeout setting, 0 for the default, negative for no limit.
	toolTimeout time.Duration
	// jobBatch collects the results of jobs that overlap, for one summary
	// when the last ends.
	jobBatch *jobBatch
	// failedProjects are the projects whose last restore or lockfile
	// update failed, by manifest, with what failed, for the Projects
	// panel.
	failedProjects map[string]string
	// refreshWrites are the files the running lockfile commands may
	// write; heldWatchChanges, those of them the watcher saw change while
	// the commands ran.
	refreshWrites, heldWatchChanges []string
	// runningSteps are the steps of the running lockfile job.
	runningSteps []lockfileRefresh
	// flash is a status set while a busy line covers the status row: the
	// busy line shows it until flashUntil.
	flash      string
	flashIsErr bool
	flashUntil time.Time
	// flashQueued marks the flash as the reply to a press that was queued:
	// it reads the queue as it is now, "queued: vite, react".
	flashQueued bool
	// statusAt is when setStatus last set the status row.
	statusAt time.Time
	// actionQueue are the package actions pressed while another change
	// ran, oldest first.
	actionQueue []queuedAction
	// readingUpdate is set while an update's dependencies are read before
	// it is written (readForUpdate), and updateRead is what they gave while
	// that update runs again.
	readingUpdate bool
	updateRead    *updateRead
	// settles are the settles of updates under way (tui_key_settle.go), and
	// needsReads counts the background reads (readRowNeeds).
	settles    keySettles
	needsReads readCount
	// acting is the Projects panel item a queued action was pressed in, while
	// it runs: another may be selected by then.
	acting *string
	// unreadNote says what the reads could not read, for the status
	// of the update that goes ahead without it (takeUnreadNote).
	unreadNote string
	// updating is the package whose update (u, U, v) runs: from its
	// save through its lockfile command and the reload, until its row has
	// loaded again. A press of an update key on it meanwhile is dropped.
	updating *updatingPackage
	// adopting names the package whose files are being checked before u
	// offers to add it to its manifest (tui_ecosystem_adopt.go).
	adopting string
	// heldUpdate is set while the repeats of a held u, or presses of
	// it again, arrive during the update of the package under the cursor;
	// any other key clears it. A lockfile command that ends then leaves
	// the cursor's row to walk on (asyncReloadSelection).
	heldUpdate bool
	// droppedOnStop are the queued changes esc dropped while it stopped
	// running commands, for the stop's summary.
	droppedOnStop []string
	// noRestore names the projects R found no restore for, for its
	// summary: "requirements.txt has no restore".
	noRestore []string
	// lastShownUntil is when the reloads that the writes of the last
	// Ctrl+U cause stop counting as its own in the log.
	lastShownUntil time.Time
	// shown is the running Ctrl+U (tui_update_shown.go).
	shown *shownUpdate

	// History (tui_history.go). actionKey is the key of the event being
	// handled, or of the save or queued restore whose result it is;
	// actionTitle is what that key does, when it names it ("restore
	// all"); keyAction is the action the event began, which every job it
	// starts joins. All three are cleared when the event is handled.
	actionKey, actionTitle string
	keyAction              *history.Action
	// saveKey and queuedRestoreKey are the keys that started the running
	// save and the queued restore; saveTitle, when set, is the save's
	// history title ("remove eslint").
	saveKey, queuedRestoreKey, saveTitle string
	// editKey and editTitle, when set, name the next save in the history
	// by what was asked for, not the key that confirmed it: "v" and
	// "typescript 5.9.1-rc" rather than "enter". writeEcoChanges takes
	// them.
	editKey, editTitle string
	// liveActions are the actions still running, for the running block.
	liveActions []*history.Action
	// logFile receives each action's start line, each command's start
	// line, and the action when it ends; nil without --log-file.
	logFile io.Writer
}

func (m *App) nextRequestID() int {
	m.requestID++
	return m.requestID
}

// overlays returns all overlay sections in priority order (highest first).
// Used for generic key dispatch and rendering.
func (m *App) overlays() []Overlay {
	return []Overlay{
		// Its question goes over T, which stays open under it.
		&m.confirmUpdate,
		&m.depTree, &m.releaseNotes, &m.sources, &m.help,
		&m.search, &m.ecoPicker, &m.ecoChoice,
		&m.confirmRemove, &m.confirmShown, &m.confirmQuit,
	}
}

func (m *App) anyOverlayActive() bool {
	for _, o := range m.overlays() {
		if o.IsActive() {
			return true
		}
	}
	return false
}

func NewApp(projectDir string, snapshot *workspaceSnapshot, initialLogLines []string, flags BuiltFlags) *App {
	sp := spinner.New()
	sp.Spinner = spinner.Dot
	sp.Style = styleAccent

	dv := viewport.New(viewport.WithWidth(40), viewport.WithHeight(20))
	lv := viewport.New(viewport.WithWidth(80), viewport.WithHeight(logPanelLines))

	ti := input.New()
	ti.Placeholder = "Type a package name..."
	ti.CharLimit = 100
	ti.SetWidth(44)

	sortMode, sortDir := parseSortFlag(flags.SortBy)

	ctx := &AppContext{
		PendingPackages: set.New[string](),
		Spinner:         sp,
		Log:             logLines(initialLogLines...),
	}

	m := &App{
		ctx:                  ctx,
		lifecycle:            toolrun.WithLimit(context.Background(), flags.ToolTimeout),
		projectDir:           projectDir,
		scanOptions:          workspaceScanOptions{IncludeIgnored: flags.IncludeIgnored, AllowEcosystemOnly: true},
		mouse:                !flags.NoMouse,
		updateTarget:         updateTargetOrDefault(flags.UpdateTarget),
		toolTimeout:          flags.ToolTimeout,
		updateChecksDisabled: flags.NoUpdateCheck,
		projects: projectPanel{
			sectionBase: sectionBase{baseWidth: 30, minWidth: 10},
			items:       []projectItem{{name: "All Projects"}},
		},
		packages: packagePanel{
			sortMode: sortMode,
			sortDir:  sortDir,
			atTop:    true,
		},
		detail: detailPanel{
			sectionBase: sectionBase{baseWidth: 50, minWidth: 10},
			vp:          dv,
		},
		log: logPanel{vp: lv},
		search: packageSearch{
			sectionBase: sectionBase{baseWidth: 90, minWidth: 56, maxMargin: 4},
			input:       ti,
		},
		sources: sourcesOverlay{
			sectionBase: sectionBase{baseWidth: 90, minWidth: 40, maxMargin: 4},
			vp:          viewport.New(),
		},
		help: helpOverlay{
			// 104 columns keeps most notes on one line; a narrower
			// terminal caps it.
			sectionBase: sectionBase{baseWidth: 104, minWidth: 72, maxMargin: 4},
			vp:          viewport.New(viewport.WithWidth(60), viewport.WithHeight(20)),
		},
	}
	// Set back-pointers so sections can access the App.
	m.projects.app = m
	m.packages.app = m
	m.log.app = m
	m.detail.app = m
	m.search.app = m
	m.sources.app = m
	m.help.app = m
	return m
}

func (m *App) Connect() ui.Effect {
	return ui.Batch(m.ctx.Spinner.Tick, m.checkForUpdate())
}

// redrawContent builds the content of the open views again, for a new width
// or theme.
func (m *App) redrawContent() {
	offset := m.detail.vp.YOffset()
	m.refreshDetail()
	m.detail.vp.SetYOffset(offset)
	if m.help.active {
		m.help.refreshView()
	}
	if m.releaseNotes.active {
		m.releaseNotes.resizeViewport()
	}
	if m.depTree.active {
		m.depTree.refreshContent()
	}
}

func (m *App) HandleEvent(msg ui.Event) ui.Effect {
	previousFooterLines, previousFocus := m.footerLines(), m.focus
	defer func() {
		m.settleRows()
		m.endEvent()
		m.profileReady()
		// A narrow terminal shows the detail in place of the Projects
		// panel while it has the focus.
		if m.footerLines() != previousFooterLines || (m.narrowLayout() && m.focus != previousFocus) {
			m.relayout()
		}
	}()
	var cmds []ui.Effect

	switch msg := msg.(type) {
	case ui.PasteEvent:
		if m.search.active && !m.terminalTooSmall() {
			cmds = append(cmds, m.search.handleInput(msg))
		}

	case selfUpdateNoticeMsg:
		m.updateVersion = msg.version

	case ui.ResizeEvent:
		m.ctx.Width = msg.Width
		m.ctx.Height = msg.Height
		// Resize allocations and reflow detail text immediately. Help content
		// is rebuilt after the terminal size settles.
		m.relayout()
		m.resizeDebounceID++
		id := m.resizeDebounceID
		cmds = append(cmds, ui.Tick(50*time.Millisecond, func(t time.Time) ui.Event {
			return resizeDebounceMsg{id: id}
		}))

	case resizeDebounceMsg:
		if msg.id == m.resizeDebounceID {
			m.redrawContent()
		}

	case ui.BackgroundEvent:
		// Only the auto theme asks (main), and started with the colors
		// COLORFGBG calls for.
		if msg.Dark != style.HasDarkBackground() {
			setTheme(autoTheme(msg.Dark))
			m.ctx.Spinner.Style = styleAccent
			m.redrawContent()
		}

	case spinner.TickMsg:
		var cmd ui.Effect
		m.ctx.Spinner, cmd = m.ctx.Spinner.Update(msg)
		cmds = append(cmds, cmd)
		m.spinnerTick()
		m.noteSilentJobs()
		if len(m.liveActions) > 0 {
			// The running block's times and the running entries move on.
			m.refreshLiveLog()
		}

	case watchedWorkspaceChangeMsg:
		m.handleWatchedWorkspaceChange(msg)

	case ecosystemsLoadedMsg:
		cmds = append(cmds, m.handleEcosystemsLoaded(msg))

	case ecosystemProgressMsg:
		cmds = append(cmds, m.handleEcosystemProgress(msg))

	case progressRowsMsg:
		m.showProgress()

	case ecosystemAssessedMsg:
		m.handleEcosystemAssessed(msg)

	case ecosystemDetailMsg:
		m.handleEcosystemDetail(msg)

	case ecoRegistriesMsg:
		m.handleEcoRegistries(msg)

	case reloadRequestedMsg:
		m.requestReload(msg)

	case workspaceReloadedMsg:
		m.handleWorkspaceReloaded(msg)

	case rowsSettledMsg:
		m.rowsSettled(msg)

	case rowNeedsReadMsg:
		m.rowNeedsRead(msg)

	case keySettledMsg:
		cmds = append(cmds, m.keySettled(msg))

	case updateReadMsg:
		m.updateReadEnded(msg)

	case shownWrittenMsg:
		cmds = append(cmds, m.handleShownWritten(msg))

	case writeResultMsg:
		m.actionKey, m.actionTitle = m.saveKey, m.saveTitle
		m.ctx.Saving = false
		if msg.err == nil && msg.refused == "" {
			for _, name := range msg.replaces.names {
				m.eco.moves = m.eco.moves.without(msg.replaces.eco, name, msg.replaces.manifests)
			}
			// Moves inside the declared spec wait for the project's
			// restore; nothing runs a tool until r or R.
			for _, move := range msg.moves {
				m.eco.moves = m.eco.moves.add(move)
			}
		}
		if msg.refused != "" {
			cmds = append(cmds, m.refusalStatus(msg.refused, msg.problem))
		} else if msg.notice != "" {
			cmds = append(cmds, m.noticeStatus(msg.notice))
		} else if msg.err != nil {
			m.queuedRestore = nil
			msg.selection = nil
			cmds = append(cmds, m.setStatus(m.saveFailureStatus(msg.err), true))
		} else if len(msg.moves) > 0 && msg.written == 0 {
			// Only lockfile moves: the row says it waits for r.
			cmds = append(cmds, m.noticeStatus(msg.movesDone))
			m.refreshDetail()
		} else {
			m.notePendingRestore(msg.changed)
			m.noteEcoPendingRestore(msg.touched, msg.files, msg.locked)
			status := "✓ Saved"
			if msg.written > 0 && msg.skipped > 0 {
				status = fmt.Sprintf("✓ Saved %d, %d pinned skipped", msg.written, msg.skipped)
			} else if msg.skipped > 0 {
				status = fmt.Sprintf("%d pinned skipped", msg.skipped)
			}
			if msg.summary != "" {
				status = msg.summary
			}
			if msg.written > 0 {
				saved := "Saved: " + strings.TrimPrefix(strings.TrimPrefix(status, "✓ "), "▲ ")
				if !m.shownLog(logging.LevelInfo, saved) {
					logging.Info("%s", saved)
				}
			} else if !m.shownLog(logging.LevelInfo, status) {
				logging.Info("%s", status)
			}
			cmds = append(cmds, m.setStatus(status, false))
			m.lastWriteNotice = m.ctx.StatusLine
			m.lastWriteNoticeUntil = time.Now().Add(5 * time.Second)
		}
		if msg.reload {
			req := reloadRequestedMsg{reason: "package files changed", selection: msg.selection, saveError: msg.err}
			if msg.err == nil {
				req.wrote = msg.files
			}
			m.requestReload(req)
		} else {
			m.maybeStartQueuedReload()
		}

	case toolStepMsg:
		m.handleToolStep(msg)

	case lockfilesRefreshedMsg:
		cmds = append(cmds, m.handleLockfilesRefreshed(msg))

	case restoreResultMsg:
		m.ctx.Restoring = false
		endToolJob(&m.restoreJob)
		if msg.err == nil && !msg.stopped {
			covered := m.lockfilesBehindEdits(msg.covered)
			m.pendingLocksBehind = slices.DeleteFunc(m.pendingLocksBehind, func(lock string) bool { return slices.Contains(covered, lock) })
			m.pendingRestoreChanges = slices.DeleteFunc(m.pendingRestoreChanges, func(path string) bool { return slices.Contains(msg.covered, path) })
		}
		m.restoringProjects = 0
		m.markProjects(msg.failedManifests, msg.doneManifests, "restore failed")
		cmds = append(cmds, m.finishJob(restoreOutcome(msg)))

	case searchDebounceMsg:
		if m.search.active && msg.requestID == m.search.requestID && msg.id == m.search.debounceID && msg.query == m.search.lastQuery && msg.query != "" {
			m.search.loading = true
			cmds = append(cmds, m.search.doSearchCmd(msg.query))
		}

	case searchResultsMsg:
		if m.search.active && msg.requestID == m.search.requestID && msg.id == m.search.debounceID && msg.query == m.search.lastQuery {
			m.search.showResults(msg)
		}
		// A replaced search was canceled: reading on lets it end.
		cmds = append(cmds, msg.next)

	case logBatchMsg:
		for _, line := range msg.lines {
			m.appendLog(line)
		}
		if m.ctx.ShowLogs && !m.logRefreshPending {
			m.logRefreshPending = true
			cmds = append(cmds, ui.Tick(50*time.Millisecond, func(time.Time) ui.Event { return logRefreshMsg{} }))
		}

	case logRefreshMsg:
		m.logRefreshPending = false
		if m.ctx.ShowLogs {
			m.refreshLogView()
		}

	case openURLRequestedMsg:
		cmds = append(cmds, openURLCmd(m.lifecycle, msg.url))

	case openURLResultMsg:
		if msg.err != nil {
			cmds = append(cmds, m.errorStatus("▲ "+msg.err.Error()))
		} else {
			cmds = append(cmds, m.noticeStatus("Opened "+shortURLHost(msg.url)))
		}

	case releaseListReadyMsg:
		if !m.releaseNotes.active || msg.requestID != m.releaseNotes.requestID {
			break
		}
		m.releaseNotes.ghLoading = false
		if msg.owner != "" {
			m.releaseNotes.ghOwner = msg.owner
			m.releaseNotes.ghRepo = msg.repo
		}
		// Apply piggy-backed nuspec release notes if present.
		if msg.nuspecVer != "" {
			m.releaseNotes.versionNotesReady(msg.nuspecVer, msg.nuspecNotes, msg.nuspecErr)
		}
		if msg.err != nil {
			m.releaseNotes.ghErr = msg.err
			// Auto-switch to NuSpec if GitHub failed and NuSpec is available.
			if m.releaseNotes.nsAvailable || len(m.releaseNotes.nsVersions) > 0 {
				m.releaseNotes.activeTab = tabNuSpec
			}
			m.releaseNotes.updateViewportContent()
			break
		}
		m.releaseNotes.ghReleases = msg.releases
		m.releaseNotes.ghAvailable = len(msg.releases) > 0
		if len(msg.releases) == 0 {
			if m.releaseNotes.nsAvailable || len(m.releaseNotes.nsVersions) > 0 {
				m.releaseNotes.activeTab = tabNuSpec
			}
			m.releaseNotes.updateViewportContent()
			break
		}
		m.releaseNotes.ghCursor = 0
		m.releaseNotes.ghLoading = true
		cmds = append(cmds, m.releaseNotes.fetchReleaseNotesCmd(msg.releases[0]))

	case releaseNotesReadyMsg:
		if !m.releaseNotes.active || msg.requestID != m.releaseNotes.requestID || msg.tag != m.releaseNotes.selectedGitHubTag() {
			break
		}
		m.releaseNotes.ghLoading = false
		if msg.err != nil {
			m.releaseNotes.ghNotes = ""
		} else {
			m.releaseNotes.ghNotes = msg.body
			m.releaseNotes.ghNotesURL = msg.htmlURL
		}
		m.releaseNotes.updateViewportContent()

	case nuspecVersionNotesReadyMsg:
		if !m.releaseNotes.active || msg.requestID != m.releaseNotes.requestID {
			break
		}
		if m.releaseNotes.versionNotesReady(msg.version, msg.notes, msg.err) {
			m.releaseNotes.updateViewportContent()
		}

	case ecoPackageMsg:
		cmds = append(cmds, m.handleEcoPackage(msg))

	case ecoMarksMsg:
		m.handleEcoMarks(msg)

	case adoptPlannedMsg:
		cmds = append(cmds, m.handleAdoptPlanned(msg))

	case ecoPlacesMsg:
		cmds = append(cmds, m.handleEcoPlaces(msg))

	case searchSourcesMsg:
		m.search.sourcesReady(msg)

	case sourcesReadyMsg:
		if m.sources.active && msg.requestID == m.sources.requestID {
			m.sources.loading, m.sources.eco = false, msg.eco
		}

	case graphLayoutMsg:
		m.depTree.handleGraphLayout(msg)

	case transitiveFixMsg:
		cmds = append(cmds, m.handleTransitiveFix(msg))

	case ecoTreeReadyMsg:
		cmds = append(cmds, m.handleEcoTreeReady(msg))

	case depTreeCommandMsg:
		if m.depTree.active && m.depTree.loading && msg.requestID == m.depTree.requestID {
			m.depTree.command, m.depTree.since = msg.command, m.timeNow()
		}

	case mouseInputMsg:
		cmds = append(cmds, m.handleMouse(msg))

	case ui.KeyRelease:
		return nil

	case ui.KeyPress:
		if msg.String() == "ctrl+c" {
			return ui.Quit
		}
		m.actionKey = mainKey(msg.String())
		if !msg.IsRepeat {
			m.heldUpdate = false
		}
		if m.terminalTooSmall() {
			switch {
			case mainKey(msg.String()) == "ctrl+c", mainKey(msg.String()) == "q":
				return ui.Quit
			case msg.String() == "esc" && len(m.toolJobs()) > 0:
				return m.stopToolJobs()
			}
			return nil
		}
		if o := m.activeOverlay(); o != nil {
			// Reconcile before dispatch as a prior event may have opened a dialog.
			footer := m.renderFooter()
			m.host.Reconcile(m.componentNodes(footer, style.Height(footer)))
			cmds = append(cmds, m.host.HandleKey(msg))
		} else {
			cmds = append(cmds, m.handleKey(msg))
		}
	}

	if len(m.queuedRestore) > 0 && !m.ctx.Saving && !m.ctx.Reloading && !m.ctx.Restoring && !m.workspaceStale {
		projects := m.queuedRestore
		m.queuedRestore = nil
		m.endEvent()
		m.actionKey = m.queuedRestoreKey
		cmds = append(cmds, m.startRestore(projects))
	}
	cmds = append(cmds, m.settleShown())
	m.settleUpdating()
	if len(m.actionQueue) > 0 {
		cmds = append(cmds, m.runQueuedActions())
		cmds = append(cmds, m.settleShown())
	}
	return ui.Batch(cmds...)
}

func (m *App) setStatus(text string, isErr bool) ui.Effect {
	// Strip newlines and truncate to keep the status on a single line.
	if i := strings.IndexByte(text, '\n'); i >= 0 {
		text = text[:i]
	}
	if m.captureShown(text, isErr) {
		// A package of Ctrl+U reports to the run's summary.
		return nil
	}
	maxW := m.layoutWidth() - 6 // padding + border
	if style.Width(text) > maxW && maxW > 3 {
		text = fitStatus(text, maxW)
	}
	m.ctx.StatusLine = text
	m.ctx.StatusIsErr = isErr
	m.statusAt = m.timeNow()
	if text != "" && m.busyLine() {
		// The busy line covers the status row; it shows this for a while.
		m.flash, m.flashIsErr, m.flashUntil, m.flashQueued = text, isErr, m.timeNow().Add(flashFor), false
	}
	return nil
}

// statusLogPointer ends a status line whose detail is in the log.
const statusLogPointer = " · l for logs"

// fitStatus shortens a status line to width cells and keeps its way
// forward: the log pointer at its end, and the "; r restores" or "; edit
// package.json to change it" before that. The cut is marked with "…".
func fitStatus(text string, width int) string {
	if style.Width(text) <= width {
		return text
	}
	body, pointer := text, ""
	if rest, ok := strings.CutSuffix(text, statusLogPointer); ok {
		body, pointer = rest, statusLogPointer
	}
	room := width - style.Width(pointer)
	const minHead = 12 // what happened, before the way forward
	if room < minHead {
		return clipText(text, width)
	}
	if style.Width(body) <= room {
		return body + pointer
	}
	if i := strings.LastIndex(body, "; "); i > 0 {
		tail := body[i:]
		if headRoom := room - style.Width(tail); headRoom >= minHead {
			return clipText(body[:i], headRoom) + tail + pointer
		}
	}
	return clipText(body, room) + pointer
}

// clipWords is clipText cut after a whole word when one ends in the last
// half of n: "skipped 1…" rather than "skipped 1 pinn…".
func clipWords(s string, n int) string {
	clipped := clipText(s, n)
	if clipped == s || strings.ContainsRune(s, '\x1b') {
		return clipped
	}
	head := strings.TrimSuffix(clipped, "…")
	if strings.HasPrefix(s[len(head):], " ") {
		// The cut fell between words already.
		return clipped
	}
	if i := strings.LastIndex(head, " "); i > 0 && style.Width(head[:i]) >= n/2 {
		return strings.TrimRight(head[:i], " ·;,") + "…"
	}
	return clipped
}

// clipText is clipStyled for text that may have no style: plain text stays
// plain, with "…" where it was cut and no space or separator before that.
func clipText(s string, n int) string {
	if strings.ContainsRune(s, '\x1b') {
		return clipStyled(s, n)
	}
	if style.Width(s) <= n {
		return s
	}
	w := 0
	for i, r := range s {
		rw := style.Width(string(r))
		if w+rw > n-1 {
			return strings.TrimRight(s[:i], " ·;,") + "…"
		}
		w += rw
	}
	return s
}

// statusStyle is the colour of a status line: red for an error, yellow
// for a stop ("■ Stopped npm install …"), which is neither a success nor
// a failure, and green for the rest.
func statusStyle(text string, isErr bool) style.Style {
	switch {
	case isErr:
		return styleRed
	case strings.HasPrefix(text, "■ "):
		return styleYellow
	}
	return styleGreen
}

// flashFor is how long a busy line shows a status set while it runs.
const flashFor = 3 * time.Second

// busyLine reports whether the status row shows what runs rather than
// the status: a command, a save, or a reload.
func (m *App) busyLine() bool {
	return len(m.toolJobs()) > 0 || m.ctx.Restoring || m.eco.refreshing > 0 || m.ctx.Saving || m.ctx.Reloading || m.readingUpdate || m.settles.waiting
}

// flashText is the status set while a busy line ran, while it lasts.
func (m *App) flashText() (string, bool) {
	if m.flash == "" || !m.timeNow().Before(m.flashUntil) {
		return "", false
	}
	if m.flashQueued {
		return m.queuedNote(), false
	}
	return m.flash, m.flashIsErr
}

// queuedNote is the running line's note of the queue, "queued: vite,
// react", or "" when nothing waits.
func (m *App) queuedNote() string {
	if queued := m.queuedNames(); len(queued) > 0 {
		return "queued: " + strings.Join(queued, ", ")
	}
	return ""
}

// flashingQueue reports whether the flash is the queue's reply, which the
// running line then shows in the answer's place rather than at its end.
func (m *App) flashingQueue() bool {
	text, _ := m.flashText()
	return m.flashQueued && text != ""
}

// noticeStatus sets a plain status line and records it in the log: the
// outcome of an action, or why a request did not start yet.
func (m *App) noticeStatus(text string) ui.Effect {
	if !m.shownLog(logging.LevelInfo, text) {
		logging.Info("%s", logStatusText(text))
	}
	return m.setStatus(text, false)
}

// errorStatus sets an error status line and records it in the log, so the
// log keeps every refusal the status row showed. Its callers refuse a
// request, so the log entry is a warning.
func (m *App) errorStatus(text string) ui.Effect {
	if !m.shownLog(logging.LevelWarn, text) {
		logging.Warn("%s", logStatusText(text))
	}
	return m.setStatus(text, true)
}

// saveFailureStatus logs a failed or refused save in full and returns its
// status line. A refusal explains what to do instead, and that part must not
// be lost when the status row cuts the sentence short.
func (m *App) saveFailureStatus(err error) string {
	if !m.shownLog(logging.LevelError, "Save failed: "+err.Error()) {
		logging.Error("Save failed: %v", err)
	}
	return m.saveFailureText(err)
}

// saveFailureText shortens workspace paths in a save error and points at the
// log panel when the status row cannot hold the whole message.
func (m *App) saveFailureText(err error) string {
	message := err.Error()
	if i := strings.IndexByte(message, '\n'); i >= 0 {
		message = message[:i]
	}
	if m.projectDir != "" && m.projectDir != "." {
		message = strings.ReplaceAll(message, strings.TrimRight(m.projectDir, `/\`)+string(filepath.Separator), "")
	}
	if text := "▲ Save failed: " + message; style.Width(text) <= m.layoutWidth()-6 {
		return text
	}
	return "▲ Save failed (l for logs): " + message
}

func (m *App) handleKey(msg ui.KeyEvent) ui.Effect {
	if _, pressed := msg.(ui.KeyPress); !pressed {
		return nil
	}
	m.rememberFocusOutsideLog()
	if msg.String() == "esc" {
		return m.escape()
	}
	switch mainKey(msg.String()) {
	case "ctrl+x":
		return m.dismissUpdateNotice()
	case "ctrl+c":
		if msg.String() == "q" {
			// q asks first while lockfile moves wait for r; ctrl+c
			// quits at once.
			return m.pressQuit()
		}
		return ui.Quit

	case "tab":
		if m.compactLogs() {
			return nil
		}
		if m.ctx.ShowLogs {
			m.focus = (m.focus + 1) % 4
		} else {
			m.focus = (m.focus + 1) % 3
		}

	case "shift+tab":
		if m.compactLogs() {
			return nil
		}
		if m.ctx.ShowLogs {
			m.focus = (m.focus + 3) % 4
		} else {
			m.focus = (m.focus + 2) % 3
		}

	case "l":
		// Hidden, panel, full screen, hidden. A terminal too short for the
		// panel shows the log full screen at once.
		switch {
		case !m.ctx.ShowLogs:
			m.ctx.ShowLogs = true
		case !m.compactLogs():
			m.ctx.LogFull = true
			m.focus = focusLog
		default:
			m.ctx.ShowLogs, m.ctx.LogFull = false, false
		}
		if !m.ctx.ShowLogs && m.focus == focusLog {
			m.focus = m.focusAfterLog()
		}
		if m.ctx.ShowLogs {
			m.updateLogView()
		}
		m.relayout()
		if m.ctx.ShowLogs && m.log.unseenProblem {
			m.scrollLogToNewestProblem()
		}
		m.log.unseenProblem = false

	case "s":
		m.sources.active = !m.sources.active
		if m.sources.active {
			return m.openSources()
		}

	case "?":
		m.help.active = !m.help.active
		if m.help.active {
			m.help.requestID = m.nextRequestID()
			m.ctx.StatusLine = ""
			m.help.refreshView()
		}

	case "r":
		if eco := m.selectedEco(); eco != nil && workspaceRestore(eco) && canRestore(eco) {
			if !m.ctx.Restoring {
				return m.restore(scopeSelected)
			}
			return m.noticeStatus("r: the restore is already running; esc stops it")
		}
		if eco := m.selectedEco(); eco != nil {
			if problem := ecoRefreshRefusal(eco); problem != "" {
				return m.refusalStatus("Not restored", problem)
			}
			if m.eco.refreshing == 0 {
				return m.restoreEcoProjects([]*ecoProject{eco})
			}
			return m.noticeStatus("r: " + m.refreshWait() + " is already running; esc stops it")
		}
		return m.restoreEverything("r")

	case "R":
		return m.restoreEverything("R")

	case "e":
		return m.cycleEcosystemFilter(1)

	case "E":
		return m.cycleEcosystemFilter(-1)

	case "ctrl+r":
		// The reload asks every source again; its failures are news again.
		m.eco.loggedFailures = nil
		m.requestReload(reloadRequestedMsg{reason: manualReloadReason})

	case "T":
		if eco := m.selectedEco(); eco != nil {
			return m.openEcoGraph(eco)
		}
		return m.openWorkspaceGraph()

	case "/":
		choices, first := m.searchEcosystems()
		if len(choices) == 0 {
			return m.refusalStatus("No search", "this workspace has no projects whose registries Guget can search")
		}
		effect := m.openSearch()
		m.search.ecoChoices, m.search.eco = choices, first
		m.search.ecoProjects = m.searchProjects(first)
		return ui.Batch(effect, m.search.resetSources())

	case "[":
		m.resizeFocused(-2)
		m.relayout()
		return nil
	case "]":
		m.resizeFocused(2)
		m.relayout()
		return nil

	default:
		return m.focusedComponent().HandleKey(msg)
	}
	return nil
}

// escape is Esc on the main screen. It never quits, so a press meant to
// stop a command that has just ended cannot end the session: it stops the
// running commands and clears the queue, or else clears the status row.
// Only q and ctrl+c quit.
func (m *App) escape() ui.Effect {
	switch {
	case len(m.toolJobs()) > 0:
		// Stopping clears the queue too; q and ctrl+c also stop them.
		return m.stopToolJobs()
	case m.settles.waiting:
		return m.stopSettling()
	case len(m.actionQueue) > 0:
		n := m.clearActionQueue()
		return m.setStatus("■ Cleared "+plural(n, "queued action"), false)
	case m.ctx.ShowLogs && m.compactLogs():
		// The full-screen log goes back to its panel, or away when the
		// terminal is too short for the panel.
		m.ctx.LogFull = false
		if m.compactLogs() {
			m.ctx.ShowLogs = false
			m.focus = m.focusAfterLog()
		}
		m.updateLogView()
		m.relayout()
		return nil
	case m.focus == focusDetail:
		// Enter opened the detail (on a narrow terminal, in place of the
		// Projects panel); esc goes back to the package list at any width.
		m.focus = focusPackages
		return nil
	}
	m.ctx.StatusLine, m.ctx.StatusIsErr, m.flash = "", false, ""
	return nil
}

func (m *App) resizeFocused(delta int) {
	const (
		borders = 6
		minW    = 10
	)
	lw := m.layoutWidth()
	switch m.focus {
	case focusProjects:
		maxW := lw - (m.detailBaseWidth() + m.detail.widthOffset) - borders - minW
		adjustOffset(&m.projects.widthOffset, delta, m.projects.baseWidth, minW, maxW)
	case focusPackages:
		maxW := lw - (m.projects.baseWidth + m.projects.widthOffset) - borders - minW
		adjustOffset(&m.detail.widthOffset, -delta, m.detailBaseWidth(), minW, maxW)
		m.refreshDetail()
	case focusDetail:
		maxW := lw - (m.projects.baseWidth + m.projects.widthOffset) - borders - minW
		adjustOffset(&m.detail.widthOffset, delta, m.detailBaseWidth(), minW, maxW)
		m.refreshDetail()
	case focusLog:
		// ] makes the log taller, [ shorter, within the room the terminal
		// leaves; full screen has no size to change.
		if !m.compactLogs() {
			m.log.extra = m.logExtraRows() + delta
			m.log.extra = m.logExtraRows()
		}
	}
}

func (m *App) rowByName(name string) *packageRow {
	for i := range m.packages.rows {
		if m.packages.rows[i].rule == nil && strings.EqualFold(m.packages.rows[i].name, name) {
			return &m.packages.rows[i]
		}
	}
	return nil
}

func (m *App) Render() ui.Frame {
	v := ui.NewFrame("")

	if m.ctx.Width == 0 {
		v.SetContent("Initializing...")
		return v
	}
	if m.terminalTooSmall() {
		lines := []string{fmt.Sprintf("Resize terminal to at least %d x %d.", minTerminalWidth, minTerminalHeight), "q / ctrl+c quit"}
		for i := range lines {
			lines[i] = truncate(lines[i], max(0, m.ctx.Width))
		}
		v.SetContent(strings.Join(lines[:min(len(lines), max(0, m.ctx.Height))], "\n"))
		return v
	}

	footer := m.renderFooter()
	footerH := style.Height(footer)

	m.host.Reconcile(m.componentNodes(footer, footerH))
	v.SetContent(m.host.Draw(m.ctx.Width, m.ctx.Height))
	if o := m.activeOverlay(); o != nil {
		var regions []mouseRegion
		if provider, ok := o.(interface{ MouseRegions() []mouseRegion }); ok {
			regions = provider.MouseRegions()
		}
		m.bindMouse(&v, mouseLayout{modal: true, regions: regions})
	} else {
		left, mid, right := m.panelWidths()
		m.bindMouse(&v, m.mainMouseLayout(left, mid, right))
	}
	return v
}
