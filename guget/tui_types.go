package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/set"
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

// packageReadyMsg is sent by the background loader for each package as its
// NuGet metadata resolves, enabling progressive UI updates.
type packageReadyMsg struct {
	generation int
	name       string
	result     nugetResult
}

// packageAuditedMsg brings a package's metadata with the vulnerabilities
// its sources' VulnerabilityInfo lists, after packageReadyMsg showed base.
type packageAuditedMsg struct {
	generation int
	name       string
	base       *PackageInfo // the metadata the vulnerabilities were added to
	info       *PackageInfo
}

type packageRowsRefreshMsg struct{}

type reloadRequestedMsg struct {
	reason    string
	paths     []string
	automatic bool
	selection *reloadSelection
	saveError error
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
	// moves are lockfile commands to start once the write succeeds: an
	// update's moves inside the declared spec. movesDone is the status
	// when they all succeed.
	moves     []lockfileRefresh
	movesDone string
}

type restoreResultMsg struct {
	err error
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
}

type resizeDebounceMsg struct {
	id int
}

type searchDebounceMsg struct {
	requestID int
	id        int
	query     string
}

type searchResultsMsg struct {
	requestID  int
	id         int
	results    []SearchResult
	ecoResults []ecoSearchResult
	query      string
	err        error
}

type packageFetchedMsg struct {
	requestID int
	info      *PackageInfo
	source    string
	err       error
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

type depTreeReadyMsg struct {
	requestID int
	content   string
	err       error
}

type releaseListReadyMsg struct {
	requestID   int
	releases    []GitHubRelease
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
}

type detailPanel struct {
	sectionBase // baseWidth=50, minWidth=10
	vp          viewport.Model
}

type logPanel struct {
	sectionBase
	vp viewport.Model
	// heights[i] is the number of panel rows entry i of ctx.LogLines takes at
	// wrapWidth and rows is their sum. They are kept in step with the log
	// lines while the panel is shown, and nil when they must be recounted.
	heights   []int
	rows      int
	wrapWidth int
}

// --- Overlay state types ---

type depTreeOverlay struct {
	ctx            context.Context
	cancel         context.CancelFunc
	sectionBase         // basePct=80, minWidth=40, maxMargin=4
	loading        bool // true while dotnet list is running (T key)
	content        string
	err            error
	vp             viewport.Model
	title          string
	packageVersion *PackageVersion
	dotnetProjects []dotnetListProject
	// ecoRender draws the content of an ecosystem's tree (t or T on a
	// project outside NuGet) at the overlay's current width; nil for NuGet.
	ecoRender func() string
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
	ghReleases []GitHubRelease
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
	// eco are the registries of the workspace's projects outside NuGet,
	// read in an effect when the overlay opens; nil in a NuGet-only
	// workspace.
	eco []ecoRegistry
	// loading is true while eco is being read.
	loading bool
}

type helpOverlay struct {
	sectionBase // basePct=60, minWidth=56, maxMargin=4
	vp          viewport.Model
}

// --- Data display types ---

type projectItem struct {
	name    string
	project *ParsedProject // nil with eco nil = "All Projects"
	// eco is a project of another ecosystem; project is nil then.
	eco       *ecoProject
	ecosystem ecosystem.ID // empty for All Projects
}

func (p projectItem) isAll() bool { return p.project == nil && p.eco == nil }

func (p projectItem) Title() string {
	if p.isAll() {
		return "◈ All Projects"
	}
	return "◦ " + p.name
}

func (p projectItem) Description() string {
	if p.isAll() {
		return "Combined view"
	}
	if p.eco != nil {
		return ecoProjectDescription(p.eco)
	}
	var fws []string
	for fw := range p.project.TargetFrameworks {
		fws = append(fws, fw.String())
	}
	if len(fws) > 0 {
		slices.Sort(fws)
		return strings.Join(fws, ", ")
	}
	return fmt.Sprintf("%d packages", p.project.Packages.Len())
}

type packageRow struct {
	installedVersions  set.Set[string]
	ref                PackageReference
	project            *ParsedProject
	info               *PackageInfo
	source             string
	err                error
	loading            bool
	latestCompatible   *PackageVersion // the update-target policy's choice (PackageAssessment.Candidate), even if not newer
	latestStable       *PackageVersion // the stable policy's choice (the a key): newest listed stable ignoring frameworks, or prerelease for a prerelease request
	updateTarget       *PackageVersion // latestCompatible when it is an update; nil when up to date
	updateRequirements []updateDependencyRequirement
	// latestStableCompat is whether the row's frameworks can use
	// latestStable.
	latestStableCompat ecosystem.Compatibility
	diverged           bool
	oldest             SemVer
	vulnerable         bool                  // an installed version has ≥1 known vulnerability restore reports
	auditProjects      []*ParsedProject      // the projects whose audit settings decide what is reported
	deprecated         bool                  // an installed version is deprecated in the registry
	deprecation        *InstalledDeprecation // the first deprecated installed version
	unusable           []unusableInstall     // installed versions a referencing project's frameworks cannot use
	eco                *ecoRow               // a dependency of another ecosystem
	nuget              *model.Row            // a NuGet row as the model sees it (nugetModelRow), set when the list builds it
	rule               *packageRule          // a section rule, not a package
}

// unusableInstall is an installed version that the feed lists without
// support for a target framework of the project that references it.
type unusableInstall struct {
	version string
	project string // file name
}

// effectiveVersion returns the version used for status comparisons.
// When diverged (All Projects view), use the oldest version so the icon
// reflects the least-up-to-date project.
func (r packageRow) effectiveVersion() SemVer {
	if r.diverged {
		return r.oldest
	}
	return r.ref.Version
}

// olderThanInUse reports whether v is older than the version the row uses
// (the oldest one when its projects differ). Such a version is never offered
// or shown as available.
func (r packageRow) olderThanInUse(v *PackageVersion) bool {
	return v != nil && r.effectiveVersion().IsNewerThan(v.SemVer)
}

// skippedStable returns the stable policy's choice when the update target
// passes it over and no project already uses it: a newer version that some
// target framework cannot use. Both policies share the prerelease rule, so
// framework compatibility is the only reason for the two to differ this way.
// It is nil under the stable policy.
func (r packageRow) skippedStable() *PackageVersion {
	if r.latestStable == nil {
		return nil
	}
	if r.latestCompatible != nil && !r.latestStable.SemVer.IsNewerThan(r.latestCompatible.SemVer) {
		return nil
	}
	if installed := r.effectiveVersion(); installed.IsValid() && !r.latestStable.SemVer.IsNewerThan(installed) {
		return nil
	}
	return r.latestStable
}

// hasUpdate reports whether the row offers a newer version.
func (r packageRow) hasUpdate() bool {
	if r.eco != nil {
		return r.eco.OffersUpdate()
	}
	return r.updateTarget != nil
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
	return statusGlyphs[r.model().Status()].icon
}

func (r packageRow) statusStyle() style.Style {
	if r.rule != nil {
		return styleGreen
	}
	return *statusGlyphs[r.model().Status()].style
}

// --- Component state types ---

type versionPicker struct {
	sectionBase   // baseWidth=50, minWidth=40, maxMargin=4
	pkgName       string
	versions      []PackageVersion
	cursor        int
	targets       set.Set[TargetFramework]
	addMode       bool
	targetProject *ParsedProject
}

func (vp *versionPicker) selectedVersion() *PackageVersion {
	if vp.cursor < len(vp.versions) {
		return &vp.versions[vp.cursor]
	}
	return nil
}

type packageSearch struct {
	sectionBase     // baseWidth=90, minWidth=56, maxMargin=4
	input           input.Model
	debounceID      int
	lastQuery       string
	results         []SearchResult
	cursor          int
	loading         bool
	err             error
	fetchingVersion bool
	fetchedInfo     *PackageInfo
	fetchedSource   string
	cancel          context.CancelFunc
	// eco is the ecosystem searched; empty searches NuGet. ecoChoices are
	// the ecosystems tab cycles through, empty in a NuGet-only workspace,
	// and ecoProjects the projects whose registries an ecosystem search
	// asks. ecoResults hold an ecosystem search's results.
	eco         ecosystem.ID
	ecoChoices  []ecosystem.ID
	ecoProjects []*ecoProject
	ecoResults  []ecoSearchResult
	// sources are the sources ctrl+s cycles through when the ecosystem
	// searched lets a manifest name one (ecosystem.SourceChooser) and offers
	// more than one, the default first; source is the one searched. Both
	// are empty otherwise.
	sources []string
	source  string
	// prerelease includes prereleases in NuGet results (ctrl+t).
	prerelease bool
}

type confirmRemove struct {
	sectionBase // baseWidth=48, minWidth=36, maxMargin=4
	pkgName     string
	// ecoRefs are the declarations an ecosystem removal deletes; nil for
	// NuGet.
	ecoRefs []ecoRef
}

type confirmUpdate struct {
	sectionBase // baseWidth=52, minWidth=40, maxMargin=4
	pkgName     string
	newVersion  string
	project     *ParsedProject
	selection   *reloadSelection
}

type locationPicker struct {
	sectionBase   // baseWidth=80, minWidth=60, maxMargin=4
	pkgName       string
	version       string
	targets       []AddTarget
	cursor        int
	targetProject *ParsedProject
}

type projectPickItem struct {
	project        *ParsedProject
	selected       bool
	installed      bool   // already has this exact version
	currentVersion string // non-empty if package exists at a different version
	downgrade      bool   // true when currentVersion is newer than the target version
	incompatible   bool   // true when the package version doesn't support the project's TFMs
}

type projectPicker struct {
	sectionBase
	pkgName string
	version string
	items   []projectPickItem
	cursor  int
}
