package main

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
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

// layoutWidth returns the effective width for the main content area.
func (m *App) layoutWidth() int {
	const minLayoutWidth = 80
	if m.ctx.Width < minLayoutWidth {
		return minLayoutWidth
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

	// updateTarget is the update-target policy for rows and quick updates.
	updateTarget UpdateTarget

	updateVersion        string
	updateChecksDisabled bool
	updateCachePath      string

	focus focusPanel

	// eco holds the projects of ecosystems other than NuGet.
	eco ecoState

	projects projectPanel
	packages packagePanel
	detail   detailPanel
	log      logPanel

	picker        versionPicker
	search        packageSearch
	confirmRemove confirmRemove
	confirmUpdate confirmUpdate
	locationPick  locationPicker
	projectPick   projectPicker
	ecoPicker     ecoVersionPicker
	ecoChoice     ecoChooser
	depTree       depTreeOverlay
	releaseNotes  releaseNotesOverlay
	sources       sourcesOverlay
	help          helpOverlay

	workspaceGeneration  int
	sourceSignature      string
	activeReload         reloadRequestedMsg
	pendingReload        reloadRequestedMsg
	hasPendingReload     bool
	watchInputs          *workspaceWatchInputs
	workspaceStale       bool
	sourceInputRevisions map[string][32]byte

	resizeDebounceID      int
	requestID             int
	logRefreshPending     bool
	metadataCancel        context.CancelFunc
	packageRefreshPending bool
	lastWriteNotice       string
	lastWriteNoticeUntil  time.Time
	queuedRestore         []*ParsedProject
	// pendingRestoreChanges are files changed by package edits that no
	// successful restore has covered yet. The restore planner uses them to
	// restore affected consumers and regenerate locked lock files.
	pendingRestoreChanges []string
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
}

func (m *App) nextRequestID() int {
	m.requestID++
	return m.requestID
}

// overlays returns all overlay sections in priority order (highest first).
// Used for generic key dispatch and rendering.
func (m *App) overlays() []Overlay {
	return []Overlay{
		&m.depTree, &m.releaseNotes, &m.sources, &m.help,
		&m.search, &m.picker, &m.ecoPicker, &m.locationPick, &m.projectPick, &m.ecoChoice,
		&m.confirmRemove, &m.confirmUpdate,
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

	projItems := buildProjectItems(snapshot.ParsedProjects, snapshot.PropsProjects)
	for i := 1; i < len(projItems); i++ {
		projItems[i].ecosystem = ecosystem.NuGet
	}

	dv := viewport.New(viewport.WithWidth(40), viewport.WithHeight(20))
	lv := viewport.New(viewport.WithWidth(80), viewport.WithHeight(logPanelLines))

	ti := input.New()
	ti.Placeholder = "Type a package name..."
	ti.CharLimit = 100
	ti.SetWidth(44)

	sortMode, sortDir := parseSortFlag(flags.SortBy)

	ctx := &AppContext{
		ParsedProjects:  snapshot.ParsedProjects,
		PropsProjects:   snapshot.PropsProjects,
		NugetServices:   snapshot.NugetServices,
		Sources:         snapshot.Sources,
		SourceMapping:   snapshot.SourceMapping,
		PendingPackages: set.New[string](),
		Spinner:         sp,
		Results:         make(map[string]nugetResult),
		LogLines:        initialLogLines,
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
		sourceSignature:      workspaceSourceSignature(snapshot.Sources, snapshot.SourceMapping),
		sourceInputRevisions: snapshot.InputRevisions,
		projects: projectPanel{
			sectionBase: sectionBase{baseWidth: 30, minWidth: 10},
			items:       projItems,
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
			sectionBase: sectionBase{basePct: 60, minWidth: 56, maxMargin: 4},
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

func (m *App) HandleEvent(msg ui.Event) ui.Effect {
	previousFooterLines := m.footerLines()
	defer func() {
		if m.footerLines() != previousFooterLines {
			m.relayout()
		}
	}()
	var cmds []ui.Effect

	switch msg := msg.(type) {
	case ui.PasteEvent:
		if m.search.active && m.ctx.Width >= 80 && m.ctx.Height >= 12 {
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

	case spinner.TickMsg:
		var cmd ui.Effect
		m.ctx.Spinner, cmd = m.ctx.Spinner.Update(msg)
		cmds = append(cmds, cmd)

	case packageReadyMsg:
		if msg.generation != m.workspaceGeneration {
			break
		}
		m.ctx.Results[msg.name] = msg.result
		if m.ctx.PendingPackages != nil {
			m.ctx.PendingPackages.Remove(msg.name)
		}
		if m.ctx.LoadingTotal > 0 {
			m.ctx.LoadingDone++
			if m.ctx.LoadingDone >= m.ctx.LoadingTotal {
				m.ctx.Loading = false
			}
		}
		if !m.packageRefreshPending {
			m.packageRefreshPending = true
			cmds = append(cmds, ui.Tick(25*time.Millisecond, func(time.Time) ui.Event { return packageRowsRefreshMsg{} }))
		}

	case packageAuditedMsg:
		// Only metadata still shown gains the vulnerabilities; a newer
		// fetch of the package already has its own.
		if result, ok := m.ctx.Results[msg.name]; ok && msg.generation == m.workspaceGeneration && result.pkg == msg.base {
			result.pkg = msg.info
			m.ctx.Results[msg.name] = result
			if !m.packageRefreshPending {
				m.packageRefreshPending = true
				cmds = append(cmds, ui.Tick(25*time.Millisecond, func(time.Time) ui.Event { return packageRowsRefreshMsg{} }))
			}
		}

	case packageRowsRefreshMsg:
		m.packageRefreshPending = false
		selectedPackage := m.packageSelection().name
		offset := m.detail.vp.YOffset()
		m.packages.atTop = m.packages.atTop && m.packages.cursor == m.firstSelectableRow()
		m.rebuildPackageRows()
		if !m.packages.atTop {
			m.selectPackageByName(selectedPackage)
		}
		m.refreshDetail()
		if strings.EqualFold(selectedPackage, m.packageSelection().name) {
			m.detail.vp.SetYOffset(offset)
		}

	case watchedWorkspaceChangeMsg:
		m.handleWatchedWorkspaceChange(msg)

	case ecosystemsLoadedMsg:
		m.handleEcosystemsLoaded(msg)

	case ecosystemAssessedMsg:
		m.handleEcosystemAssessed(msg)

	case mutationReconciledMsg:
		cmds = append(cmds, m.handleMutationReconciled(msg))

	case reloadRequestedMsg:
		m.requestReload(msg)

	case workspaceReloadedMsg:
		m.handleWorkspaceReloaded(msg)

	case writeResultMsg:
		m.ctx.Saving = false
		if msg.refused != "" {
			cmds = append(cmds, m.refusalStatus(msg.refused, msg.problem))
		} else if msg.notice != "" {
			cmds = append(cmds, m.noticeStatus(msg.notice))
		} else if msg.err != nil {
			m.queuedRestore = nil
			msg.selection = nil
			cmds = append(cmds, m.setStatus(m.saveFailureStatus(msg.err), true))
		} else if len(msg.moves) > 0 && msg.written == 0 {
			// Only the lockfile moves: its command's footer takes over.
			cmds = append(cmds, m.runLockfileSteps(msg.moves, msg.movesDone))
		} else {
			if len(msg.moves) > 0 {
				cmds = append(cmds, m.runLockfileSteps(msg.moves, msg.movesDone))
			}
			m.pendingRestoreChanges = append(m.pendingRestoreChanges, msg.changed...)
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
				logging.Info("Saved: %s", strings.TrimPrefix(status, "✓ "))
			} else {
				logging.Info("%s", status)
			}
			cmds = append(cmds, m.setStatus(status, false))
			m.lastWriteNotice = m.ctx.StatusLine
			m.lastWriteNoticeUntil = time.Now().Add(5 * time.Second)
		}
		if msg.reload {
			m.requestReload(reloadRequestedMsg{reason: "package files changed", selection: msg.selection, saveError: msg.err})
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
			m.pendingRestoreChanges = slices.DeleteFunc(m.pendingRestoreChanges, func(path string) bool { return slices.Contains(msg.covered, path) })
		}
		m.restoringProjects = 0
		status, isErr := restoreSummary(msg)
		logActionEnd(status, isErr)
		cmds = append(cmds, m.setStatus(status, isErr))

	case searchDebounceMsg:
		if m.search.active && msg.requestID == m.search.requestID && msg.id == m.search.debounceID && msg.query == m.search.lastQuery && msg.query != "" {
			m.search.loading = true
			cmds = append(cmds, m.search.doSearchCmd(msg.query))
		}

	case searchResultsMsg:
		if m.search.active && msg.requestID == m.search.requestID && msg.id == m.search.debounceID && msg.query == m.search.lastQuery {
			m.search.loading = false
			m.search.err = msg.err
			if msg.err == nil {
				m.search.results = msg.results
				m.search.ecoResults = msg.ecoResults
			}
			m.search.cursor = 0
		}

	case packageFetchedMsg:
		if !m.search.active || msg.requestID != m.search.requestID || !m.search.fetchingVersion {
			break
		}
		m.search.fetchingVersion = false
		if msg.err != nil || msg.info == nil {
			m.search.err = msg.err
			break
		}
		m.search.fetchedInfo = msg.info
		m.search.fetchedSource = msg.source
		m.search.closeOverlay()
		m.search.input.Blur()
		proj := m.selectedProject()
		if proj != nil {
			m.picker = newVersionPicker(m, msg.info.ID, msg.info.Versions, proj.TargetFrameworks, proj, true)
		} else {
			// "All Projects" — collect union of all target frameworks.
			allTFMs := set.New[TargetFramework]()
			for _, p := range m.ctx.ParsedProjects {
				for fw := range p.TargetFrameworks {
					allTFMs.Add(fw)
				}
			}
			m.picker = newVersionPicker(m, msg.info.ID, msg.info.Versions, allTFMs, nil, true)
		}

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
			if msg.nuspecNotes != "" {
				m.releaseNotes.nsAvailable = true
			}
			if m.releaseNotes.nsNotesCache == nil {
				m.releaseNotes.nsNotesCache = make(map[string]string)
			}
			m.releaseNotes.nsNotesCache[msg.nuspecVer] = msg.nuspecNotes
			if msg.nuspecVer == m.releaseNotes.selectedNuSpecVersion() {
				m.releaseNotes.nsLoading = false
				m.releaseNotes.nsNotes = msg.nuspecNotes
			}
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
		if msg.notes != "" {
			m.releaseNotes.nsAvailable = true
		}
		if m.releaseNotes.nsNotesCache == nil {
			m.releaseNotes.nsNotesCache = make(map[string]string)
		}
		m.releaseNotes.nsNotesCache[msg.version] = msg.notes
		if msg.version == m.releaseNotes.selectedNuSpecVersion() {
			m.releaseNotes.nsLoading = false
			m.releaseNotes.nsNotes = msg.notes
			m.releaseNotes.updateViewportContent()
		}

	case ecoPackageMsg:
		cmds = append(cmds, m.handleEcoPackage(msg))

	case ecoTreeReadyMsg:
		m.handleEcoTreeReady(msg)

	case depTreeReadyMsg:
		if !m.depTree.active || msg.requestID != m.depTree.requestID {
			break
		}
		m.depTree.loading = false
		m.depTree.err = msg.err
		if msg.err == nil {
			m.depTree.dotnetProjects = parseDotnetListOutput(msg.content)
			m.depTree.content = m.depTree.renderParsedDotnetList(m.depTree.dotnetProjects)
		}
		m.depTree.vp.SetContent(m.depTree.buildContent())

	case mouseInputMsg:
		cmds = append(cmds, m.handleMouse(msg))

	case ui.KeyRelease:
		return nil

	case ui.KeyPress:
		if msg.String() == "ctrl+c" {
			return ui.Quit
		}
		if m.ctx.Width > 0 && (m.ctx.Width < 80 || m.ctx.Height < 12) {
			switch mainKey(msg.String()) {
			case "ctrl+c", "esc", "q":
				return ui.Quit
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
		cmds = append(cmds, m.startRestore(projects))
	}
	return ui.Batch(cmds...)
}

func (m *App) setStatus(text string, isErr bool) ui.Effect {
	// Strip newlines and truncate to keep the status on a single line.
	if i := strings.IndexByte(text, '\n'); i >= 0 {
		text = text[:i]
	}
	maxW := m.layoutWidth() - 6 // padding + border
	if style.Width(text) > maxW && maxW > 3 {
		text = truncate(text, maxW)
	}
	m.ctx.StatusLine = text
	m.ctx.StatusIsErr = isErr
	return nil
}

// noticeStatus sets a plain status line and records it in the log: the
// outcome of an action, or why a request did not start yet.
func (m *App) noticeStatus(text string) ui.Effect {
	logging.Info("%s", strings.TrimPrefix(text, "✓ "))
	return m.setStatus(text, false)
}

// errorStatus sets an error status line and records it in the log, so the
// log keeps every refusal and failure the status row showed.
func (m *App) errorStatus(text string) ui.Effect {
	logging.Warn("%s", strings.TrimPrefix(text, "▲ "))
	return m.setStatus(text, true)
}

// saveFailureStatus logs a failed or refused save in full and returns its
// status line. A refusal explains what to do instead, and that part must not
// be lost when the status row cuts the sentence short.
func (m *App) saveFailureStatus(err error) string {
	logging.Warn("Save failed: %v", err)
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
	if msg.String() == "esc" && len(m.toolJobs()) > 0 {
		// Esc stops running commands instead of quitting; q and ctrl+c
		// still quit, and stop them too.
		return m.stopToolJobs()
	}
	switch mainKey(msg.String()) {
	case "ctrl+x":
		return m.dismissUpdateNotice()
	case "ctrl+c":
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
		m.ctx.ShowLogs = !m.ctx.ShowLogs
		if !m.ctx.ShowLogs && m.focus == focusLog {
			m.focus = focusPackages
		}
		if m.ctx.ShowLogs {
			m.updateLogView()
		}
		m.relayout()

	case "s":
		m.sources.active = !m.sources.active
		if m.sources.active {
			m.sources.eco = nil
			if len(m.eco.projects) > 0 {
				m.sources.eco = ecoRegistries(m.eco.projects)
			}
			m.sources.requestID = m.nextRequestID()
			m.ctx.StatusLine = ""
		}

	case "?":
		m.help.active = !m.help.active
		if m.help.active {
			m.help.requestID = m.nextRequestID()
			m.ctx.StatusLine = ""
			m.help.refreshView()
		}

	case "r":
		if eco := m.selectedEco(); eco != nil {
			if problem := ecoRefreshRefusal(eco); problem != "" {
				if eco.project.Ecosystem == ecosystem.LibMan {
					return m.refusalStatus("Not restored", problem)
				}
				return m.refusalStatus("Not updated", problem)
			}
			if m.eco.refreshing == 0 {
				return m.refreshLockfiles([]*ecoProject{eco})
			}
			logging.Info("r: %s is already running; esc stops it", m.refreshWait())
			return nil
		}
		if m.selectedProject() == nil {
			return m.restoreEverything()
		}
		if !m.ctx.Restoring {
			return m.restore(scopeSelected)
		}
		logging.Info("r: the restore is already running; esc stops it")

	case "R":
		return m.restoreEverything()

	case "e":
		return m.cycleEcosystemFilter(1)

	case "E":
		return m.cycleEcosystemFilter(-1)

	case "ctrl+r":
		m.requestReload(reloadRequestedMsg{reason: "manual reload"})

	case "T":
		if eco := m.selectedEco(); eco != nil {
			return m.openEcoGraph(eco)
		}
		if problem := m.nugetProjectRefusal("The dependency tree"); problem != "" {
			return m.refusalStatus("No tree", problem)
		}
		return m.openTransitiveDepTree()

	case "/":
		choices, first := m.searchEcosystems()
		if len(choices) == 0 {
			if problem := m.nugetProjectRefusal("Search"); problem != "" {
				return m.refusalStatus("No search", problem)
			}
		}
		effect := m.openSearch()
		m.search.ecoChoices, m.search.eco = choices, first
		m.search.ecoProjects = m.searchProjects(first)
		m.search.resetSources()
		return effect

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

func (m *App) resizeFocused(delta int) {
	const (
		borders = 6
		minW    = 10
	)
	lw := m.layoutWidth()
	switch m.focus {
	case focusProjects:
		maxW := lw - (m.detail.baseWidth + m.detail.widthOffset) - borders - minW
		adjustOffset(&m.projects.widthOffset, delta, m.projects.baseWidth, minW, maxW)
	case focusPackages:
		maxW := lw - (m.projects.baseWidth + m.projects.widthOffset) - borders - minW
		adjustOffset(&m.detail.widthOffset, -delta, m.detail.baseWidth, minW, maxW)
		m.refreshDetail()
	case focusDetail:
		maxW := lw - (m.projects.baseWidth + m.projects.widthOffset) - borders - minW
		adjustOffset(&m.detail.widthOffset, delta, m.detail.baseWidth, minW, maxW)
		m.refreshDetail()
	}
}

func (m *App) selectedProject() *ParsedProject {
	if m.projects.cursor >= 0 && m.projects.cursor < len(m.projects.items) {
		return m.projects.items[m.projects.cursor].project
	}
	return nil
}

func (m *App) rowByName(name string) *packageRow {
	for i := range m.packages.rows {
		if strings.EqualFold(m.packages.rows[i].ref.Name, name) {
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
	if m.ctx.Width < 80 || m.ctx.Height < 12 {
		lines := []string{"Resize terminal to at least 80 x 12.", "esc / q / ctrl+c quit"}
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
