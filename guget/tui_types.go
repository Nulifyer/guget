package main

import (
	"context"
	"github.com/nulifyer/guget/internal/history"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/releasenotes"
	ui "github.com/nulifyer/guget/internal/ui"
	input "github.com/nulifyer/guget/internal/ui/input"
	style "github.com/nulifyer/guget/internal/ui/style"
	viewport "github.com/nulifyer/guget/internal/ui/viewport"
)

type focusPanel int

const (
	focusProjects focusPanel = iota
	focusPackages
	focusDetail
	focusLog
)

type actionScope int

const (
	scopeSelected actionScope = iota // this project (nil when "All Projects" → becomes all)
	scopeAll                         // always all projects
)

type packageSortMode int

const (
	sortByStatus    packageSortMode = iota // status then name (default)
	sortByName                             // name only
	sortBySource                           // source then name
	sortByCurrent                          // published date of installed version (newest first)
	sortByAvailable                        // published date of best available upgrade (newest first)
)

func (s packageSortMode) label() string {
	switch s {
	case sortByName:
		return "name"
	case sortByCurrent:
		return "requested"
	case sortByAvailable:
		return "available"
	case sortBySource:
		return "source"
	default:
		return "status"
	}
}

func (s packageSortMode) defaultDir() bool {
	switch s {
	case sortByCurrent, sortByAvailable:
		return false
	default:
		return true
	}
}

func (s packageSortMode) next() packageSortMode {
	return (s + 1) % 5
}

// model is the model's sort for the mode.
func (s packageSortMode) model() model.SortMode {
	switch s {
	case sortByName:
		return model.SortName
	case sortBySource:
		return model.SortSource
	case sortByCurrent:
		return model.SortCurrent
	case sortByAvailable:
		return model.SortAvailable
	default:
		return model.SortStatus
	}
}

func parseSortFlag(s string) (packageSortMode, bool) {
	name, dir, _ := strings.Cut(s, ":")
	mode := parseSortMode(name)
	switch strings.ToLower(dir) {
	case "asc":
		return mode, true
	case "desc":
		return mode, false
	default:
		return mode, mode.defaultDir()
	}
}

func parseSortMode(name string) packageSortMode {
	switch strings.ToLower(name) {
	case "name":
		return sortByName
	case "requested", "current":
		return sortByCurrent
	case "available":
		return sortByAvailable
	case "source":
		return sortBySource
	default:
		return sortByStatus
	}
}

// --- Message types ---

type reloadRequestedMsg struct {
	reason    string
	paths     []string
	automatic bool
	selection *reloadSelection
	saveError error
	// acknowledge are revisions guget's own tools wrote, which the file
	// watcher must take as shown once this reload's snapshot replaces its
	// baselines.
	acknowledge map[string]watchedFileState
	// wrote are the files guget's own save wrote, when nothing else asked
	// for this reload. Such a reload may reuse the last walk of the
	// workspace (reusableWalk).
	wrote []string
}

type workspaceReloadedMsg struct {
	generation int
	snapshot   *workspaceSnapshot
	request    reloadRequestedMsg
	err        error
}

type writeResultMsg struct {
	err       error
	summary   string
	changed   []string // files the transaction changed
	written   int      // number of changed files in the completed transaction
	skipped   int      // number of pinned refs skipped during scope=all update
	reload    bool
	selection *reloadSelection
	// refused names the status of a change that planning refused off the
	// event loop, such as "Not updated", and problem says why. Nothing was
	// written.
	refused, problem string
	// notice is the status of a change that needed no write.
	notice string
	// moves are an update's moves inside the declared spec, which wait
	// for the project's restore (pendingMove); movesDone is the status
	// that says so.
	moves     []pendingMove
	movesDone string
	// eco is the ecosystem of the package changed, and files the files
	// the write changed.
	eco   ecosystem.ID
	files []string
	// touched are the projects whose manifests the write edited, whose
	// lockfiles it leaves behind.
	touched []*ecoProject
	// locked are the lockfiles the write wrote with them.
	locked []string
	// replaces are the waiting moves the change takes the place of, unless
	// it was refused or its write failed.
	replaces movesReplaced
}

type restoreResultMsg struct {
	// action is the history entry the restore's commands are steps of.
	action *history.Action
	err    error
	// covered lists the pending package edits this restore planned for; they
	// stop affecting later restores once it succeeds.
	covered []string
	// projects counts the restores run; affected, those the planner added
	// for a package edit; regenerated, those run with --force-evaluate;
	// failed, those that failed. only names the project of a single restore.
	projects, affected, regenerated, failed int
	only                                    string
	// planned counts the restores the run was to make; done, those that
	// succeeded.
	planned, done int
	// stopped is set when esc stopped the run, during stoppedCommand on
	// stoppedTarget after stoppedAfter.
	stopped                       bool
	stoppedCommand, stoppedTarget string
	stoppedAfter                  time.Duration
	// timedOut names the project whose restore passed timeout.
	timedOut string
	timeout  time.Duration
	// failedNames are the projects whose restore failed, a timed-out one
	// as "Api.csproj (timed out after 10m, tool-timeout setting)"; failedManifests and
	// doneManifests are the project files of the failed and the
	// successful restores.
	failedNames                    []string
	failedManifests, doneManifests []string
}

type resizeDebounceMsg struct {
	id int
}

type searchDebounceMsg struct {
	requestID int
	id        int
	query     string
}

// searchResultsMsg is what a search found so far. While sources are
// still searching, pending names them and next waits for the next report;
// each report holds every result of the one before it.
type searchResultsMsg struct {
	requestID  int
	id         int
	ecoResults []ecoSearchResult
	query      string
	err        error
	pending    []string
	notes      []string // searchNotes
	next       ui.Effect
}

type logBatchMsg struct {
	lines []string
}

type logRefreshMsg struct{}

type openURLRequestedMsg struct {
	url string
}

type openURLResultMsg struct {
	url string
	err error
}

type releaseListReadyMsg struct {
	requestID   int
	releases    []releasenotes.GitHubRelease
	err         error
	owner       string // set when repo was discovered late (e.g. from nuspec)
	repo        string
	nuspecNotes string // piggy-backed registry release notes (avoids a second fetch)
	nuspecErr   error  // why the piggy-backed notes could not be read
	nuspecVer   string // version the registry notes belong to
}

type releaseNotesReadyMsg struct {
	requestID int
	tag       string
	body      string
	htmlURL   string
	err       error
}

// nuspecVersionNotesReadyMsg delivers the <releaseNotes> for a single version.
type nuspecVersionNotesReadyMsg struct {
	requestID int
	version   string
	notes     string
	err       error
}

// --- Panel state types ---

type projectPanel struct {
	sectionBase // baseWidth=30, minWidth=10
	cursor      int
	scroll      int // list scroll offset
	items       []projectItem
}

type packagePanel struct {
	sectionBase
	cursor   int
	scroll   int
	rows     []packageRow
	sortMode packageSortMode
	sortDir  bool
	// atTop is set while the cursor is on the top row because the list was
	// opened or re-sorted there, not because the user picked that row.
	// Metadata arriving then re-sorts the rows under the cursor, which
	// stays at the top. Once the user picks a row the cursor follows its
	// package instead.
	atTop bool
	// columns remembers the last column layout (packageColumns).
	columns packageColumnMemory
	// settled is what u writes for the rows (settleRows).
	settled settledRows
	// needs is the background read of what those versions need
	// (readRowNeeds).
	needs rowNeeds
}

type detailPanel struct {
	// queued is set while the text says that an action on the row waits.
	queued      bool
	sectionBase // baseWidth=50, minWidth=10
	vp          viewport.Model
	// head is the rows above vp: the package's name and source, which
	// stay while the content scrolls.
	head []string
}

type logPanel struct {
	sectionBase
	vp viewport.Model
	// extra is the rows [ and ] added to the panel's height.
	extra int
	// heights[i] is the number of panel rows entry i of ctx.Log takes at
	// wrapWidth and rows is their sum. They are kept in step with the log
	// entries while the panel is shown, and nil when they must be
	// recounted.
	heights   []int
	rows      int
	wrapWidth int
	// live are the actions whose rows were counted while they ran; each
	// refresh counts them again.
	live []*history.Action
	// contentHeight is the rows inside the panel at the last layout: the
	// running block's and the history's.
	contentHeight int
	// unseenProblem is set when a warning or an error was logged while
	// the panel was hidden; opening it then shows the newest one.
	unseenProblem bool
	// returnFocus is the panel that had the focus before the log took it;
	// closing the log gives it back.
	returnFocus focusPanel
}

// --- Overlay state types ---

type depTreeOverlay struct {
	ctx         context.Context
	cancel      context.CancelFunc
	sectionBase      // basePct=80, minWidth=40, maxMargin=4
	loading     bool // true while the adapter reads the tree
	// pending is true while more work for the shown tree runs, such as
	// T's vulnerability check; its content has a spinner.
	pending bool
	content string
	err     error
	// notice marks err as an expected state with a way forward, such as
	// a project not restored yet: shown without "Error:".
	notice bool
	vp     viewport.Model
	title  string
	// ecoRender draws the content of the tree (t or T) at the overlay's
	// current width.
	ecoRender func() string
	// target is the project T reads the tree of; command is the tool
	// command running for it, from since, for the loading line.
	target, command string
	since           time.Time
	// action is T's history entry, its commands' steps, while T's work
	// runs; closing the overlay first ends it as stopped.
	action *history.Action
	// gv is T's drawn graph, and project the key of the project it is of,
	// or "" for every project's.
	gv      *graphView
	project string
	// draws is set for T, whose u fixes a package; fixing is the fix being
	// planned, and refresh the package fixed, once written, until the
	// graph is read again.
	draws   bool
	fixing  graphFixing
	refresh graphPackageID
}

type releaseNotesTab int

const (
	tabReleases releaseNotesTab = 0
	tabNuSpec   releaseNotesTab = 1
)

type releaseNotesOverlay struct {
	ctx         context.Context
	cancel      context.CancelFunc
	sectionBase      // basePct=85, minWidth=60, maxMargin=4
	focusRight  bool // false = left list, true = notes viewport
	vp          viewport.Model
	title       string
	activeTab   releaseNotesTab

	// GitHub tab state
	ghLoading  bool
	ghReleases []releasenotes.GitHubRelease
	ghCursor   int
	ghNotes    string // body of selected release
	ghNotesURL string // link to the release on GitHub
	ghErr      error
	ghOwner    string
	ghRepo     string

	// NuSpec tab state
	nsLoading    bool
	nsVersions   []string // version strings, newest first
	nsCursor     int
	nsNotes      string // <releaseNotes> for selected version
	nsErr        error
	nsNotesErr   error             // why the selected version's notes could not be read
	nsPkgID      string            // package name for registry-notes fetches
	nsNotesCache map[string]string // version → cached release notes (avoids re-fetching)
	// notes reads the registry's own release notes (NuGet's .nuspec) for
	// notesProject; nil when the package's registry publishes none, and
	// only the GitHub tab shows.
	notes        ecosystem.NotesSource
	notesProject ecosystem.Project

	// Derived state: which tabs are available (set after fetches complete)
	ghAvailable bool
	nsAvailable bool
}

type sourcesOverlay struct {
	sectionBase // baseWidth=90, minWidth=40, maxMargin=4
	vp          viewport.Model
	// eco are the registries of the workspace's projects, read in an
	// effect when the overlay opens.
	eco []ecoRegistry
	// loading is true while eco is being read.
	loading bool
}

type helpOverlay struct {
	sectionBase // baseWidth=104, minWidth=72, maxMargin=4
	vp          viewport.Model
}

// --- Data display types ---

type projectItem struct {
	name string
	// eco is the project; nil for All Projects.
	eco       *ecoProject
	ecosystem ecosystem.ID // empty for All Projects
}

func (p projectItem) isAll() bool { return p.eco == nil }

func (p projectItem) Title() string {
	if p.isAll() {
		return glyph("◈") + " All Projects"
	}
	return glyph("◦") + " " + p.name
}

// Description is the project's second line, made to fit width where it can.
func (p projectItem) Description(width int) string {
	if p.isAll() {
		return "Combined view"
	}
	return ecoProjectDescription(p.eco, width)
}

// packageRow is one line of the package list: a package (eco), or a rule
// heading an ecosystem's section.
type packageRow struct {
	name    string
	source  string
	err     error
	loading bool
	eco     *ecoRow      // the package, as the model has it
	rule    *packageRule // a section rule, not a package
}

// statusGlyphs are the list's glyph and style for each model.Status, the
// one precedence every ecosystem shares.
var statusGlyphs = map[model.Status]struct {
	icon  string
	style *style.Style
}{
	model.StatusLoading:          {".", &styleAccent},
	model.StatusVulnerable:       {"▲", &styleRed},
	model.StatusFailed:           {"✗", &styleRed},
	model.StatusLatest:           {"⇑", &stylePurple},
	model.StatusUpdate:           {"↑", &styleYellow},
	model.StatusDeprecated:       {"~", &styleYellow},
	model.StatusUnusable:         {"!", &styleYellow},
	model.StatusUnchecked:        {"?", &styleMuted},
	model.StatusNothingToCompare: {"-", &styleMuted},
	model.StatusCurrent:          {"✓", &styleGreen},
}

func (r packageRow) statusIcon() string {
	if r.rule != nil {
		return ""
	}
	return glyph(statusGlyphs[r.model().Status()].icon)
}

func (r packageRow) statusStyle() style.Style {
	if r.rule != nil {
		return styleGreen
	}
	return *statusGlyphs[r.model().Status()].style
}

// --- Component state types ---

type packageSearch struct {
	sectionBase     // baseWidth=90, minWidth=56, maxMargin=4
	input           input.Model
	debounceID      int
	lastQuery       string
	cursor          int
	loading         bool
	err             error
	fetchingVersion bool
	cancel          context.CancelFunc
	// eco is the ecosystem searched. ecoChoices are the ecosystems tab
	// cycles through, and ecoProjects the projects whose registries the
	// search asks. ecoResults hold the results.
	eco         ecosystem.ID
	ecoChoices  []ecosystem.ID
	ecoProjects []*ecoProject
	ecoResults  []ecoSearchResult
	// pending names the sources still searching: their results join
	// ecoResults as they answer.
	pending []string
	notes   []string // searchNotes of the projects searched
	// sources are the sources ctrl+s cycles through when the ecosystem
	// searched lets a manifest name one (ecosystem.SourceChooser) and offers
	// more than one, the default first; source is the one searched. Both
	// are empty otherwise.
	sources []string
	source  string
	// prerelease includes prereleases in the results of a registry that
	// leaves them out unless asked (ctrl+t).
	prerelease bool
}

type confirmRemove struct {
	sectionBase // baseWidth=48, minWidth=36, maxMargin=4
	pkgName     string
	// ecoRefs are the declarations an ecosystem removal deletes; nil for
	// NuGet.
	ecoRefs []ecoRef
	// focus is the focused button: 0 Cancel, 1 Remove. Cancel starts
	// focused, as in the pin and Ctrl+U questions, so enter alone
	// removes nothing.
	focus int
}

// confirmUpdate asks before u, U, or v moves an exact pin, from a
// project or from All Projects; update runs the change once confirmed.
type confirmUpdate struct {
	sectionBase // baseWidth=52, minWidth=40, maxMargin=4
	pkgName     string
	newVersion  string
	// pins are the pins the update moves, with the project of each.
	pins   []pinnedDecl
	update func() ui.Effect
	// queues reports that update only queues the change behind the
	// running work, which it can do while that work runs. Such a question
	// stays open across the reload that work ends with: the queued change
	// plans again against the reloaded workspace when it runs.
	queues bool
	// key is the key that asks the question again (u, U, v). A
	// reload closes a question that does not queue, since its update was
	// planned against the projects the reload replaces, and the status
	// says to press key again.
	key string
	// focus is the focused button: 0 Cancel, 1 Update. Cancel starts
	// focused, so enter alone leaves the pin where it is.
	focus int
	// question, when set, is asked in place of the pin question, under
	// title, and button labels the button that runs update: adopting a
	// library u offers to add to its manifest (tui_ecosystem_adopt.go).
	title, question, button string
	// note is a line under the packages an update moves along.
	note string
	// changes, when set, are listed in place of a question: what a
	// transitive fix writes. exceptions are what it leaves and why.
	// scroll is the first line shown of a list with hidden lines more
	// than fit.
	changes        []fixChange
	exceptions     []string
	scroll, hidden int
}

// pinnedDecl is an exact pin an update would move: its spec as the
// project writes it, such as [2.0.123], ==3.1.2, or =1.2.3, and the
// project's name.
type pinnedDecl struct {
	// to is the pin as the update rewrites it ("[8.0.9]"), or the version
	// it moves to when it has no form to keep; empty where not known.
	project, spec, to string
	// held is a range pinned on purpose (Dependency.Held) that the update
	// goes past, rather than an exact pin.
	held bool
	// needed is set for a declaration of another package that the update
	// moves along, to the package's name; loose is set for one that is no
	// pin, whose spec is then the version it is at. shares is set for one
	// nothing needs moved: it takes its version from what the update writes.
	needed string
	loose  bool
	shares bool
}
