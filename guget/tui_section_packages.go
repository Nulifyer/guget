package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/set"
	"github.com/nulifyer/guget/internal/ui"
	style "github.com/nulifyer/guget/internal/ui/style"
)

func currentVersionText(row packageRow) string {
	if row.eco != nil {
		text, tag := row.eco.requestedText()
		if tag != "" {
			return text + " " + tag
		}
		return text
	}
	if row.diverged {
		return row.oldest.String() + "–" + row.ref.Version.String()
	}
	if row.ref.Requested != "" {
		if row.ref.Locked {
			return row.ref.Requested + " pin"
		}
		return row.ref.Requested
	}
	if row.ref.Locked {
		return row.ref.Version.String() + " pin"
	}
	return row.ref.Version.String()
}

// availableVersions returns what the Available column shows for row: the
// update-target policy's choice and, when it differs, the stable policy's
// (the a key's). A version older than the one in use is never shown, so
// either can be nil: a reference on a preview is not offered the older stable.
func availableVersions(row packageRow) (target, stable *PackageVersion) {
	if !row.olderThanInUse(row.latestCompatible) {
		target = row.latestCompatible
	}
	if row.latestStable != nil && !row.olderThanInUse(row.latestStable) &&
		(target == nil || row.latestStable.SemVer.String() != target.SemVer.String()) {
		stable = row.latestStable
	}
	return target, stable
}

// availableVersionText returns the plain text for the merged available column.
func availableVersionText(row packageRow) string {
	if row.eco != nil {
		return row.eco.availableText()
	}
	target, stable := availableVersions(row)
	available := "-"
	if target != nil {
		available = target.SemVer.String() + availableDependencyMarker(row)
	}
	if stable != nil {
		available += " (" + stable.SemVer.String() + ")"
	}
	return available
}

func availableDependencyMarker(row packageRow) string {
	if len(row.updateRequirements) > 0 {
		return " [deps]"
	}
	return ""
}

// availableVersionParts returns the styled update target and, when the stable
// policy chooses differently, that choice in parentheses (empty otherwise).
func availableVersionParts(row packageRow) (target, stable string) {
	if row.eco != nil {
		return row.eco.availableParts()
	}
	// Yellow or purple is an update, green is the version in use. Muted is a
	// version between the versions of a row whose projects differ.
	versionStyle := func(v SemVer, update style.Style) style.Style {
		switch {
		case v.IsNewerThan(row.ref.Version):
			return update
		case row.ref.Version.IsNewerThan(v):
			return styleMuted
		default:
			return styleGreen
		}
	}
	targetVersion, stableVersion := availableVersions(row)
	target = styleSubtle.Render("-")
	if targetVersion != nil {
		target = versionStyle(targetVersion.SemVer, styleYellow).Render(targetVersion.SemVer.String()) +
			styleYellow.Render(availableDependencyMarker(row))
	}
	if stableVersion != nil {
		stable = styleMuted.Render("(") + versionStyle(stableVersion.SemVer, stylePurple).Render(stableVersion.SemVer.String()) + styleMuted.Render(")")
	}
	return target, stable
}

// renderAvailableVersion returns the styled string for the merged available column.
func renderAvailableVersion(row packageRow) string {
	target, stable := availableVersionParts(row)
	if stable != "" {
		return target + " " + stable
	}
	return target
}

// renderAvailableCell fits the Available value into a column of width cells,
// keeping the one-cell gutter the Requested column has. When the pair does
// not fit, the stable choice collapses to "(...)" before the update target
// itself is cut, so a narrow column never shows half a version as a whole one.
func renderAvailableCell(row packageRow, width int) string {
	limit := max(1, width-1)
	target, stable := availableVersionParts(row)
	if stable == "" {
		if style.Width(target) <= limit {
			return target
		}
	} else if style.Width(target)+1+style.Width(stable) <= limit {
		return target + " " + stable
	} else if style.Width(target)+len(" (...)") <= limit {
		return target + " " + styleMuted.Render("(...)")
	}
	if limit <= 3 {
		return truncateStyled(target, limit)
	}
	return truncateStyled(target, limit-3) + styleMuted.Render("...")
}

func renderCurrentVersion(row packageRow, width int) string {
	if row.eco != nil {
		text, tag := row.eco.requestedText()
		if tag == "" {
			return padRight(styleSubtle.Render(truncate(text, max(1, width-1))), width)
		}
		tagStyle := styleMuted
		if tag == "cat" {
			tagStyle = styleCyan
		}
		text = truncate(text, max(1, width-2-len(tag)))
		return padRight(styleSubtle.Render(text)+" "+tagStyle.Render(tag), width)
	}
	if row.diverged {
		low := styleSubtle.Render(row.oldest.String())
		sep := styleMuted.Render("–")
		high := styleYellow.Render(row.ref.Version.String())
		return padRight(truncate(low+sep+high, max(1, width-1)), width)
	}
	return padRight(styleSubtle.Render(truncate(currentVersionText(row), max(1, width-1))), width)
}

type packageColumnLayout struct {
	innerW     int
	nameW      int
	currentW   int
	availableW int
	sourceW    int
	showAvail  bool
	showSource bool
}

// packageColumnMemory is the last layout of one view of the list: a
// project, an ecosystem filter, and a panel width. While rows of that view
// load, its version columns only grow and the Source column stays as it
// was, so the columns do not move with every answer from a registry.
type packageColumnMemory struct {
	view       string
	currentW   int
	availableW int
	showSource bool
}

// ecoVersionColumnCap is the widest a version column grows for rows
// outside NuGet.
const ecoVersionColumnCap = 22

func (m *App) packageColumns(w int) packageColumnLayout {
	const (
		colPrefix     = 4
		versionColPad = 3
		sourceColPad  = 2
	)
	header, _ := packageSortHeader(m.packages.sortMode, m.packages.sortDir)
	minNameW := max(20, style.Width(header))
	innerW := w - 4
	currentW := len("Requested")
	availableW := len("Available")
	sourceW := len(sourceHeader)
	loading := false
	for _, row := range m.packages.rows {
		if row.rule != nil {
			continue
		}
		loading = loading || row.loading
		current, available := style.Width(currentVersionText(row)), style.Width(availableVersionText(row))
		if row.eco != nil {
			// One long range or Maven qualifier must not starve every
			// name; the cell shows an ellipsis and the detail the rest.
			current, available = min(current, ecoVersionColumnCap), min(available, ecoVersionColumnCap)
		}
		currentW = max(currentW, current)
		availableW = max(availableW, available)
		if n := style.Width(row.source); n > sourceW {
			sourceW = n
		}
	}
	view := fmt.Sprintf("%s\x00%s\x00%d", m.selectedItemKey(), m.eco.filter, w)
	if len(m.packages.rows) == 0 {
		view += "\x00empty" // nothing to remember before the rows exist
	}
	memory := &m.packages.columns
	remembered := memory.view == view
	if !remembered {
		*memory = packageColumnMemory{}
	}
	if loading && remembered {
		currentW, availableW = max(currentW, memory.currentW), max(availableW, memory.availableW)
	}
	memory.view, memory.currentW, memory.availableW = view, currentW, availableW
	currentW += versionColPad
	availableW += versionColPad
	// A long range or prerelease request must not push the Available column
	// off the panel for every row. When both columns can have at least their
	// header's width, Requested gives way first and its cells show an
	// ellipsis; the detail panel has the request in full.
	requestedFloor := len("Requested") + versionColPad
	if innerW-colPrefix-minNameW-(len("Available")+versionColPad) >= requestedFloor {
		if room := innerW - colPrefix - minNameW - availableW; currentW > room {
			currentW = max(room, min(currentW, requestedFloor))
		}
	}
	// Reserve the package column before expanding requested versions. A long
	// range or preview version must show an ellipsis, never disappear at the
	// right panel edge after the entire row is clipped.
	currentW = min(currentW, max(1, innerW-colPrefix-minNameW))
	sourceW += sourceColPad

	budget := innerW - colPrefix - currentW
	showSource := budget >= minNameW+availableW+sourceW
	if loading {
		// Sources and version widths are still arriving. Keep what the
		// view showed before this load, and nothing on a first load, then
		// decide once when the last row has loaded.
		showSource = showSource && memory.showSource
	} else {
		memory.showSource = showSource
	}
	if showSource {
		budget -= sourceW
	}
	// A long prerelease or a "target (stable)" pair must not hide the column
	// for every row: narrow it to what the package column can spare, down to
	// the header's width, and let the cells show an ellipsis.
	if spare := budget - minNameW; spare < availableW && spare >= len("Available")+versionColPad {
		availableW = spare
	}
	showAvail := budget >= minNameW+availableW
	if showAvail {
		budget -= availableW
	}
	nameW := budget
	if nameW < minNameW {
		nameW = minNameW
	}
	return packageColumnLayout{
		innerW: innerW, nameW: nameW, currentW: currentW,
		availableW: availableW, sourceW: sourceW,
		showAvail: showAvail, showSource: showSource,
	}
}

func (m *App) setPackageSort(mode packageSortMode) {
	if m.packages.sortMode == mode {
		m.packages.sortDir = !m.packages.sortDir
	} else {
		m.packages.sortMode = mode
		m.packages.sortDir = mode.defaultDir()
	}
	m.refreshPackageSort()
}

func (m *App) cyclePackageSort() {
	m.packages.sortMode = m.packages.sortMode.next()
	m.packages.sortDir = m.packages.sortMode.defaultDir()
	m.refreshPackageSort()
}

func (m *App) reversePackageSort() {
	m.packages.sortDir = !m.packages.sortDir
	m.refreshPackageSort()
}

func (m *App) refreshPackageSort() {
	m.packages.cursor = 0 // rebuildPackageRows moves it off a rule
	m.packages.atTop = true
	m.packages.scroll = 0
	m.rebuildPackageRows()
	m.refreshDetail()
}

func packageSortHeader(mode packageSortMode, ascending bool) (text string, directionOffset int) {
	arrow := "▼"
	if ascending {
		arrow = "▲"
	}
	prefix := "Package [" + mode.label() + "] "
	return prefix + arrow, style.Width(prefix)
}

func (p *packagePanel) Draw(r ui.Rect) string {
	m := p.app
	w := r.W
	focused := m.focus == focusPackages

	visibleH := m.packageListHeight()
	var lines []string

	columns := m.packageColumns(w)
	innerW := columns.innerW
	nameW := columns.nameW
	colCurrent := columns.currentW
	colAvail := columns.availableW
	showAvail := columns.showAvail
	showSource := columns.showSource

	// Header
	hStyle := styleSubtleBold
	pkgHeader, _ := packageSortHeader(m.packages.sortMode, m.packages.sortDir)
	header := "  " + padRight(hStyle.Render(pkgHeader), nameW) +
		padRight(hStyle.Render("Requested"), colCurrent)
	if showAvail {
		header += padRight(hStyle.Render("Available"), colAvail)
	}
	if showSource {
		header += hStyle.Render(sourceHeader)
	}
	lines = append(lines, header)
	lines = append(lines,
		styleBorder.Render(strings.Repeat("─", innerW)),
	)

	// rows
	if len(m.packages.rows) == 0 && !m.awaitingWorkspace() {
		lines = append(lines, "")
		lines = append(lines, styleSubtle.Render("  No packages found"))
		if eco := m.selectedEco(); eco != nil {
			lines = append(lines, styleSubtle.Render("  Press / to search "+m.ecosystemName(eco.project.Ecosystem)))
		} else if m.nugetProjectRefusal("Search") == "" {
			lines = append(lines, styleSubtle.Render("  Press / to search NuGet"))
		}
	}

	end := m.packages.scroll + visibleH
	if end > len(m.packages.rows) {
		end = len(m.packages.rows)
	}

	for i := m.packages.scroll; i < end; i++ {
		row := m.packages.rows[i]
		selected := i == m.packages.cursor
		if row.rule != nil {
			lines = append(lines, renderRule(m.ecosystemName(row.rule.ecosystem), innerW, styleSubtle.Render(fmt.Sprint(row.rule.count))+tallySeparator(row.rule.tallies)))
			continue
		}

		// icon
		icon := row.statusStyle().Render(row.statusIcon())

		// name
		name := renderPackageName(row, nameW, selected)

		current := renderCurrentVersion(row, colCurrent)

		line := ""
		prefix := "  "
		if selected && focused {
			prefix = styleAccent.Render("▶ ")
		}
		line += prefix + icon + " " + name + current

		// available version (merged compatible + latest)
		if showAvail {
			line += padRight(renderAvailableCell(row, colAvail), colAvail)
		}

		if showSource {
			line += styleSubtle.Render(row.source)
		}

		lines = append(lines, line)
	}

	for i, line := range lines {
		if style.Width(line) > innerW {
			lines[i] = truncateStyled(line, innerW)
		}
	}
	content := strings.Join(lines, "\n")

	s := stylePanel
	if focused {
		s = s.BorderForeground(colorAccent)
	}
	return renderToPanel(s, w, r.H, content)
}

// versionCompatible returns true when v is usable by all of the project's
// target frameworks, directly or through AssetTargetFallback. It uses the same
// decision as assessPackage, so the picker, its default cursor and the
// Available column agree.
func versionCompatible(v PackageVersion, targets set.Set[TargetFramework]) bool {
	return v.CompatibilityFor(targets) != FrameworkIncompatible
}

// defaultVersionCursor returns the index, in a newest-first sorted slice, of
// the version the update-target policy chooses for refs (nil when adding) and
// targets — the natural default selection. Falls back to 0 if nothing
// qualifies.
func defaultVersionCursor(versions []PackageVersion, targets set.Set[TargetFramework], refs []PackageReference, policy UpdateTarget) int {
	candidate := assessPackage(&PackageInfo{Versions: versions}, refs, targets, policy).Candidate
	if candidate == nil {
		return 0
	}
	for i := range versions {
		if &versions[i] == candidate {
			return i
		}
	}
	return 0
}

// assessRow fills a row's version, vulnerability, and deprecation fields from
// the assessment of refs under the app's policy. latestStable is what the
// stable policy (and the a key) would choose. A vulnerability counts when
// restore reports it for one of projects, under its NuGetAudit settings.
func (m *App) assessRow(row *packageRow, refs []PackageReference, targets set.Set[TargetFramework], projects []*ParsedProject) {
	row.auditProjects = projects
	if row.info == nil {
		return
	}
	floors := floorsOf(row.info, refs) // shared by both policies
	assessment := assessFloors(row.info, floors, targets, m.updateTarget)
	stable := assessment
	if m.updateTarget != UpdateTargetStable {
		stable = assessFloors(row.info, floors, targets, UpdateTargetStable)
	}
	row.latestCompatible = assessment.Candidate
	row.latestStable = stable.Candidate
	row.updateTarget = assessment.Target
	row.vulnerable = len(reportedAdvisories(assessment.Advisories, projects)) > 0
	row.deprecated = assessment.Deprecated()
	row.deprecation = nil
	if row.deprecated {
		row.deprecation = &assessment.Deprecations[0]
	}
}

// installedUnusable reports whether the feed lists version without support
// for one of targets. A version the feed does not list, or lists without
// frameworks, is never reported: nothing is known against it.
func installedUnusable(info *PackageInfo, version SemVer, targets set.Set[TargetFramework]) bool {
	if info == nil || !version.IsValid() || targets.Len() == 0 {
		return false
	}
	for i := range info.Versions {
		if info.Versions[i].SemVer.Equal(version) {
			return !versionCompatible(info.Versions[i], targets)
		}
	}
	return false
}

// rowVersion is the version a row treats as current: the reference's known
// version or, for floating and open-ended requests such as "1.*" or
// "(1.0,)", the version restore selects from the package's versions. It stays
// unknown (invalid) when nothing on the feed satisfies the request.
func rowVersion(ref PackageReference, pkg *PackageInfo) SemVer {
	if ref.Version.IsValid() || pkg == nil {
		return ref.Version
	}
	expression := ref.Requested
	if expression == "" {
		expression = ref.Version.Raw
	}
	if resolved, ok := resolveRequestedVersion(expression, pkg.Versions); ok {
		return resolved
	}
	return ref.Version
}

// sameCurrentVersion compares row versions: NuGet equality for known
// versions, identical expressions for unknown ones.
func sameCurrentVersion(a, b SemVer) bool {
	return a.Equal(b) || (!a.IsValid() && !b.IsValid() && a.Raw == b.Raw)
}

// sourceHeader names the last column in every ecosystem: a NuGet source, a
// registry, or the CDN a LibMan library comes from.
const sourceHeader = "Source"

func tallySeparator(tallies string) string {
	if tallies == "" {
		return ""
	}
	return " " + tallies
}

// renderPackageName draws the Package column: the name, dim for a row guget
// cannot edit, a dim tag for a dependency that is not a regular one, and the
// lock tag while the lockfile is behind the request.
func renderPackageName(row packageRow, width int, selected bool) string {
	nameStyle := styleText
	var tags []string // styled
	tagsW := 0
	if row.eco != nil {
		if tag := roleTag(row.eco.dep.Role); tag != "" {
			tags = append(tags, styleMuted.Render(tag))
			tagsW += 1 + len(tag)
		}
		if row.eco.stale {
			tags = append(tags, styleYellow.Render(lockBehindTag))
			tagsW += 1 + len(lockBehindTag)
		}
		if row.eco.readOnly() {
			nameStyle = styleSubtle
		}
	}
	if selected {
		nameStyle = styleAccentBold
	}
	fit := truncate
	if row.eco != nil {
		fit = truncateName
	}
	room := width - 1 - tagsW
	if len(tags) == 0 || room < 4 {
		return padRight(nameStyle.Render(fit(row.ref.Name, width-1)), width)
	}
	return padRight(nameStyle.Render(fit(row.ref.Name, room))+" "+strings.Join(tags, " "), width)
}

// rebuildPackageRows builds the rows of the selected project, or in All
// Projects every project's rows in one section per ecosystem.
func (m *App) rebuildPackageRows() {
	if m.ctx.Results == nil {
		return
	}
	var rows []packageRow
	item := m.selectedItem()
	switch {
	case item.eco != nil:
		rows = m.sortedPackageRows(m.ecoRows([]*ecoProject{item.eco}, false))
	case item.project != nil || len(m.eco.projects) == 0:
		rows = m.nugetPackageRows()
	default:
		rowsBy := make(map[ecosystem.ID][]packageRow)
		if m.eco.filter == "" || m.eco.filter == ecosystem.NuGet {
			rowsBy[ecosystem.NuGet] = m.nugetPackageRows()
		}
		for _, id := range ecosystemOrder[1:] {
			if m.eco.filter != "" && m.eco.filter != id {
				continue
			}
			var projects []*ecoProject
			for _, p := range m.eco.projects {
				if p.project.Ecosystem == id {
					projects = append(projects, p)
				}
			}
			rowsBy[id] = m.sortedPackageRows(m.ecoRows(projects, true))
		}
		rows = sectionRows(ecosystemOrder, rowsBy)
	}

	m.packages.rows = rows
	if m.packages.cursor >= len(rows) {
		m.packages.cursor = imax(0, len(rows)-1)
	}
	m.packages.cursor = m.selectableRow(m.packages.cursor, 1)
	m.clampOffset()
}

// nugetPackageRows builds the NuGet rows of the selected project, or of
// every NuGet project in All Projects, sorted.
func (m *App) nugetPackageRows() []packageRow {
	var rows []packageRow
	sel := m.selectedProject()
	frameworks := packageFrameworksForView(m.ctx.ParsedProjects, sel)

	if sel == nil {
		// All Projects — merge by package name
		type group struct {
			refs     []PackageReference
			projects []*ParsedProject // the project of each ref
			project  *ParsedProject
		}
		grouped := make(map[string]*group)

		for _, p := range m.ctx.ParsedProjects {
			for ref := range p.Packages {
				g, ok := grouped[ref.Name]
				if !ok {
					g = &group{project: p}
					grouped[ref.Name] = g
				}
				g.refs = append(g.refs, ref)
				g.projects = append(g.projects, p)
			}
		}

		for name, g := range grouped {
			res := m.ctx.Results[name]

			versions := make([]SemVer, len(g.refs))
			for i, ref := range g.refs {
				versions[i] = rowVersion(ref, res.pkg)
			}
			newest, oldest := versions[0], versions[0]
			diverged := false
			for _, version := range versions[1:] {
				if version.IsNewerThan(newest) || (!newest.IsValid() && version.IsValid()) {
					newest = version
				}
				if oldest.IsNewerThan(version) || (!oldest.IsValid() && version.IsValid()) {
					oldest = version
				}
				diverged = diverged || !sameCurrentVersion(version, versions[0])
			}

			installed := set.New[string]()
			for _, version := range versions {
				installed.Add(version.VersionKey())
			}
			row := packageRow{
				installedVersions: installed,
				ref:               PackageReference{Name: name, Version: newest},
				project:           g.project,
				info:              res.pkg,
				source:            res.source,
				err:               res.err,
				loading:           m.ctx.PendingPackages.Contains(name),
				diverged:          diverged,
				oldest:            oldest,
			}
			m.assessRow(&row, g.refs, frameworks[strings.ToLower(name)], g.projects)
			for i, version := range versions {
				if installedUnusable(res.pkg, version, g.projects[i].TargetFrameworks) {
					row.unusable = append(row.unusable, unusableInstall{version: version.String(), project: g.projects[i].FileName})
				}
			}
			slices.SortFunc(row.unusable, func(a, b unusableInstall) int { return strings.Compare(a.project, b.project) })
			rows = append(rows, row)
		}
	} else {
		for ref := range sel.Packages {
			res := m.ctx.Results[ref.Name]
			row := packageRow{
				ref:     ref,
				project: sel,
				info:    res.pkg,
				source:  res.source,
				err:     res.err,
				loading: m.ctx.PendingPackages.Contains(ref.Name),
			}
			row.ref.Version = rowVersion(ref, res.pkg)
			m.assessRow(&row, []PackageReference{ref}, frameworks[strings.ToLower(ref.Name)], []*ParsedProject{sel})
			// The same frameworks as the Available column: the selected
			// project's and those of projects sharing the version's owner.
			if installedUnusable(res.pkg, row.ref.Version, frameworks[strings.ToLower(ref.Name)]) {
				row.unusable = []unusableInstall{{version: row.ref.Version.String()}}
			}
			rows = append(rows, row)
		}
	}

	var dependencyReferences updateDependencyReferences
	for i := range rows {
		row := &rows[i]
		if !row.loading && row.err == nil && row.latestCompatible != nil && len(row.latestCompatible.DependencyGroups) > 0 && !row.olderThanInUse(row.latestCompatible) {
			if dependencyReferences == nil {
				dependencyReferences = indexUpdateDependencyReferences(m.ctx.ParsedProjects)
			}
			row.updateRequirements = m.indexedUpdateDependencyRequirements(row.ref.Name, row.latestCompatible, scopeSelected, dependencyReferences)
		}
	}

	return m.sortedPackageRows(rows)
}

// sortedPackageRows sorts rows by the list's sort mode and direction.
func (m *App) sortedPackageRows(rows []packageRow) []packageRow {
	switch m.packages.sortMode {
	case sortByName:
		sortPackageRowsByName(rows)
	case sortBySource:
		sortPackageRowsByName(rows)
		sortPackageRowsBySource(rows)
	case sortByCurrent:
		sortPackageRowsByName(rows)
		sortPackageRowsByCurrent(rows)
	case sortByAvailable:
		sortPackageRowsByName(rows)
		sortPackageRowsByAvailable(rows)
	default: // sortByStatus
		sortPackageRowsByName(rows)
		sortPackageRowsByStatus(rows)
	}

	if !m.packages.sortDir {
		slices.Reverse(rows)
	}
	if m.packages.sortMode == sortByStatus {
		// After the direction, so a dependency precedes its dependents in
		// both: the list is updated from the top either way.
		hoistUpdateDependencies(rows)
	}
	return rows
}

func sortPackageRowsByName(rows []packageRow) {
	slices.SortStableFunc(rows, func(a, b packageRow) int {
		return strings.Compare(a.ref.Name, b.ref.Name)
	})
}

func sortPackageRowsByStatus(rows []packageRow) {
	slices.SortStableFunc(rows, func(a, b packageRow) int {
		return cmp.Compare(statusSortRank(a), statusSortRank(b))
	})
}

// statusSortRank orders rows worst first: error, vulnerable, deprecated,
// update available, then the rest. A row of another ecosystem that is
// loading again after an edit keeps the rank it had (ecoRow.held).
func statusSortRank(r packageRow) int {
	if r.eco != nil && r.loading && r.eco.held > 0 {
		return r.eco.held - 1
	}
	if r.err != nil {
		return 0
	}
	if r.vulnerable {
		return 1
	}
	if r.deprecated {
		return 2
	}
	if r.hasUpdate() {
		return 3
	}
	return 4
}

// hoistUpdateDependencies moves each row that another row's update waits for
// (packageRow.updateRequirements) to just before the first row that needs
// it, so updating the list from the top reaches a dependency before its
// dependents. A dependency brings its own dependencies along. Every other
// row keeps its place, and rows that require each other keep their order.
func hoistUpdateDependencies(rows []packageRow) {
	index := make(map[string]int, len(rows))
	blocked := false
	for i, row := range rows {
		id := strings.ToLower(row.ref.Name)
		if _, seen := index[id]; !seen {
			index[id] = i
		}
		blocked = blocked || len(row.updateRequirements) > 0
	}
	if !blocked {
		return
	}
	// A requirement counts only when its package has a row here that an
	// update can change; one without a row, or already at its target,
	// would not help by moving.
	needs := make([][]int, len(rows))
	for i, row := range rows {
		for _, requirement := range row.updateRequirements {
			j, found := index[strings.ToLower(requirement.packageID)]
			if found && j != i && rows[j].updateTarget != nil && !slices.Contains(needs[i], j) {
				needs[i] = append(needs[i], j)
			}
		}
	}
	// A requirement inside a cycle orders nothing: drop i -> j when j leads
	// back to i. What remains has no cycle, so the placement below ends.
	reaches := func(from, to int) bool {
		seen := make([]bool, len(rows))
		stack := []int{from}
		for len(stack) > 0 {
			at := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if at == to {
				return true
			}
			if seen[at] {
				continue
			}
			seen[at] = true
			stack = append(stack, needs[at]...)
		}
		return false
	}
	before := make([][]int, len(rows))
	moved := false
	for i := range rows {
		for _, j := range needs[i] {
			if !reaches(j, i) {
				before[i] = append(before[i], j)
				moved = moved || j > i
			}
		}
	}
	if !moved {
		return
	}
	ordered := make([]packageRow, 0, len(rows))
	placed := make([]bool, len(rows))
	var place func(i int)
	place = func(i int) {
		if placed[i] {
			return
		}
		placed[i] = true
		for _, j := range before[i] {
			place(j)
		}
		ordered = append(ordered, rows[i])
	}
	for i := range rows {
		place(i)
	}
	copy(rows, ordered)
}

func sortPackageRowsBySource(rows []packageRow) {
	slices.SortStableFunc(rows, func(a, b packageRow) int {
		return strings.Compare(a.source, b.source)
	})
}

// sortPackageRowsByCurrent sorts by the published date of the currently
// installed version (newest first).
func sortPackageRowsByCurrent(rows []packageRow) {
	type versionKey struct {
		info    *PackageInfo
		version string
	}
	dates := make(map[versionKey]time.Time, len(rows))
	for _, r := range rows {
		key := versionKey{r.info, r.effectiveVersion().VersionKey()}
		if _, ok := dates[key]; ok {
			continue
		}
		dates[key] = time.Time{}
		if r.info != nil {
			for _, v := range r.info.Versions {
				if v.SemVer.VersionKey() == key.version {
					dates[key] = v.Published
					break
				}
			}
		}
	}
	published := func(r packageRow) time.Time {
		return dates[versionKey{r.info, r.effectiveVersion().VersionKey()}]
	}
	slices.SortStableFunc(rows, func(a, b packageRow) int {
		return published(a).Compare(published(b))
	})
}

// sortPackageRowsByAvailable sorts by the published date of the best available
// upgrade version: latestCompatible → latestStable → latest overall (newest first).
func sortPackageRowsByAvailable(rows []packageRow) {
	published := func(r packageRow) time.Time {
		if v := r.latestCompatible; v != nil {
			return v.Published
		}
		if v := r.latestStable; v != nil {
			return v.Published
		}
		if r.info != nil && len(r.info.Versions) > 0 {
			return r.info.Versions[0].Published
		}
		return time.Time{}
	}
	slices.SortStableFunc(rows, func(a, b packageRow) int {
		return published(a).Compare(published(b))
	})
}

func (m *App) refreshDetail() {
	if m.packages.cursor >= len(m.packages.rows) || m.packages.rows[m.packages.cursor].rule != nil {
		m.detail.vp.SetContent("")
		return
	}
	m.detail.vp.SetContent(m.renderDetail(m.packages.rows[m.packages.cursor]))
	m.detail.vp.GotoTop()
}

func (m *App) clampOffset() {
	clampListScroll(m.packages.cursor, &m.packages.scroll, m.packageListHeight(), len(m.packages.rows), 1)
}
