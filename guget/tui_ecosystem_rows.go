package main

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/model"
	style "github.com/nulifyer/guget/internal/ui/style"
)

// ecoRow is a package row of another ecosystem: the model's row for one
// dependency, or in All Projects for every declaration of the package by
// name, and the TUI's projects it stands for.
type ecoRow struct {
	model.Row
	// refs are the TUI's projects of Row.Refs, in the same order.
	refs []ecoRef
	// own is the row with its package's own target, once Row shows that u
	// writes something else (settled), and ownWidth the width it had in the
	// Available column. writes is what it was settled to. built is its place
	// before the list was sorted.
	own      *model.Row
	ownWidth int
	writes   []string
	built    int
}

type ecoRef struct {
	project *ecoProject
	index   int
}

func (r *ecoRow) project() *ecoProject { return r.refs[0].project }

// model is the row as the model has it; a rule has an empty one.
func (r *packageRow) model() *model.Row {
	if r.eco != nil {
		return &r.eco.Row
	}
	return &model.Row{}
}

func (r *ecoRow) readOnly() bool { return r.ReadOnly() }

// packageRule heads a section of the package list.
type packageRule struct {
	ecosystem ecosystem.ID
	count     int
	tallies   string
}

// modelProject is p as the row model reads it. It shares p's slices, so
// build rows from it right away.
func (p *ecoProject) modelProject() *model.Project {
	project := p.project
	if len(project.Platforms) == 0 {
		// What Assess learned, such as a Java release from a parent POM
		// in a repository.
		project.Platforms = ecosystem.AssessedPlatforms(p.assessments)
	}
	return &model.Project{
		Project:             project,
		Adapter:             p.adapter,
		Assessments:         p.assessments,
		Stale:               p.stale,
		InstalledAdvisories: p.installedAdvisories,
		Held:                p.held,
		Policy:              p.updateTarget,
	}
}

// pins reports whether p, a file projects import, sets the version of a
// package its projects only get from others (Dependency.PinsFor).
func (p *ecoProject) pins() bool {
	return slices.ContainsFunc(p.project.Dependencies, func(dep ecosystem.Dependency) bool { return len(dep.PinsFor) > 0 })
}

// packageListRows are the rows the package list shows, by ecosystem: those of
// projects, some of the workspace's all. Merged, as in All Projects, the
// declarations of a package are one row, and filter keeps one ecosystem;
// otherwise they are the rows of a selected project. Update without PACKAGE
// takes what it covers from here too (updatePackages).
func packageListRows(all, projects []*ecoProject, merge bool, filter ecosystem.ID) map[ecosystem.ID][]packageRow {
	rowsBy := make(map[ecosystem.ID][]packageRow)
	for _, id := range ecosystemOrder {
		if merge && filter != "" && filter != id {
			continue
		}
		var of []*ecoProject
		for _, p := range projects {
			if p.project.Ecosystem == id {
				of = append(of, p)
			}
		}
		if len(of) > 0 {
			rowsBy[id] = ecoRowsOf(all, of, merge)
		}
	}
	return rowsBy
}

// updatePackages are the rows of rows a bulk update covers, and the
// declarations of each: what Ctrl+U, and update without PACKAGE, settle. What stays, and why, is for model.Settle to say.
func updatePackages(rows []packageRow) (shown []packageRow, packages [][]ecoRef) {
	for _, row := range rows {
		if row.rule == nil && row.eco != nil {
			shown, packages = append(shown, row), append(packages, row.eco.refs)
		}
	}
	return shown, packages
}

func (m *App) ecoRows(projects []*ecoProject, merge bool) []packageRow {
	return ecoRowsOf(m.eco.projects, projects, merge)
}

// ecoRowsOf builds the rows of projects' dependencies. In All Projects (merge)
// the declarations of a package in several projects are one row; an
// imported file's declarations are its importers' there, so it has rows of
// its own only for its pins. A project's rows see the other projects of its
// ecosystem in all, the workspace's, which can share a version entry with it.
// Dependencies the list does not show (a NuGet PackageDownload) have no row.
func ecoRowsOf(all, projects []*ecoProject, merge bool) []packageRow {
	ws := &model.Workspace{}
	owners := make(map[*model.Project]*ecoProject)
	views := make([]*model.Project, 0, len(projects))
	add := func(p *ecoProject) *model.Project {
		mp := p.modelProject()
		ws.Projects = append(ws.Projects, mp)
		owners[mp] = p
		return mp
	}
	if merge {
		for _, p := range projects {
			// Of a file projects import, All Projects lists what no project
			// does: its pins (model.Build).
			if !p.project.Imported || p.pins() {
				add(p)
			}
		}
	} else {
		ids := make(map[ecosystem.ID]bool)
		for _, p := range projects {
			views = append(views, add(p))
			ids[p.project.Ecosystem] = true
		}
		for _, p := range all {
			if ids[p.project.Ecosystem] && !slices.Contains(projects, p) {
				add(p)
			}
		}
	}
	var built []model.Row
	if merge {
		built = model.Build(ws, model.View{}, "")
	} else {
		for _, mp := range views {
			built = append(built, model.Build(ws, model.View{Project: mp}, "")...)
		}
	}
	rows := make([]packageRow, 0, len(built))
	for _, r := range built {
		if r.Dep.Role == ecosystem.RoleDownload {
			continue
		}
		row := ecoPackageRow(r, owners)
		row.eco.built = len(rows)
		rows = append(rows, row)
	}
	return rows
}

func newEcoPackageRow(p *ecoProject, i int) packageRow {
	mp := p.modelProject()
	return ecoPackageRow(model.NewRow([]model.Ref{{Project: mp, Dep: i}}, ""), map[*model.Project]*ecoProject{mp: p})
}

// ecoPackageRow is the list row of r, whose projects owners maps back to
// the TUI's.
func ecoPackageRow(r model.Row, owners map[*model.Project]*ecoProject) packageRow {
	e := &ecoRow{Row: r}
	for _, ref := range r.Refs {
		e.refs = append(e.refs, ecoRef{owners[ref.Project], ref.Dep})
	}
	row := packageRow{
		name:    r.Dep.Name,
		source:  r.Source,
		eco:     e,
		loading: r.State == model.Loading,
	}
	if r.State == model.Failed {
		row.err = errors.New(r.Problem)
	}
	return row
}

// notOfferedWhy completes "Nothing newer ..." for a row whose only newer
// version is one u does not write: one the project's platforms cannot use or Guget could
// not check, or, for Go, one outside the module's major.
func (r *ecoRow) notOfferedWhy() string {
	if len(r.Limits) > 0 {
		// Another installed package allows nothing newer.
		var names []string
		for _, b := range r.Limits {
			if b.OwnPin() {
				return "within " + b.Requested
			}
			if b.Ceiling != "" {
				return "that fits " + b.Name + " " + b.Ceiling
			}
			if !slices.Contains(names, b.Name) {
				names = append(names, b.Name)
			}
		}
		return "that " + strings.Join(names, " and ") + " allows"
	}
	if r.Offer.LatestCompat == ecosystem.Unchecked && r.frameworkUnknown() {
		// Nothing was judged against the project's platforms.
		return "that Guget could check: " + frameworkUnknownToken
	}
	if r.StableDropped() && r.StableReason != "" {
		return "with a " + strings.TrimPrefix(r.StableReason, "no ")
	}
	if r.Dep.Held && !r.Dep.Pinned && !r.Offer.LatestCompat.NotOffered() {
		return "within " + r.Dep.EffectiveSpec
	}
	if r.Offer.LatestCompat.NotOffered() || r.project().adapter.Info().UpdatePastSpec {
		return "that " + r.usersWord() + " can use"
	}
	return "within " + r.Dep.EffectiveSpec
}

// frameworkUnknownToken marks a .NET project whose target framework static
// evaluation could not read, so no version was checked against it.
const frameworkUnknownToken = "framework unknown"

// frameworkUnknown reports whether a NuGet project of the row has no target
// framework Guget can use.
func (r *ecoRow) frameworkUnknown() bool {
	for _, ref := range r.refs {
		if ref.project.frameworkUnknown() {
			return true
		}
	}
	return false
}

// frameworkUnknown reports whether p is a NuGet project with no target
// framework Guget can use: none, or only unevaluated values.
func (p *ecoProject) frameworkUnknown() bool {
	if p == nil || p.project.Ecosystem != ecosystem.NuGet {
		return false
	}
	for _, platform := range p.project.Platforms {
		if !framework.ParseTargetFramework(platform).IsUnsupported() {
			return false
		}
	}
	return true
}

// usersWord names the row's projects: "this project", or "these projects"
// for a row that covers several.
func (r *ecoRow) usersWord() string {
	if len(r.refs) > 1 {
		return "these projects"
	}
	return "this project"
}

// versioning is the version rules of the row's ecosystem.
func (r *ecoRow) versioning() ecosystem.Versioning { return r.project().adapter.Versioning() }

// ecosystemName is how people write the ecosystem's name.
func (m *App) ecosystemName(id ecosystem.ID) string {
	for _, a := range m.eco.adapters {
		if a.ID() == id {
			if name := a.Info().DisplayName; name != "" {
				return name
			}
		}
	}
	return string(id)
}

// roleTags are the short tags after a dependency's name, and what each
// means for the help legend. Runtime dependencies have none.
var roleTags = []struct {
	role       ecosystem.Role
	tag, means string
}{
	{ecosystem.RoleDev, "dev", "development and tests only"},
	{ecosystem.RolePeer, "peer", "expected from the consumer"},
	{ecosystem.RoleOptional, "opt", "optional, or an extra"},
	{ecosystem.RoleBuild, "build", "build tooling or a plugin"},
	{ecosystem.RoleCompile, "only", "compile time only (compileOnly, provided)"},
	{ecosystem.RoleIndirect, "ind", "listed for another dependency"},
	{ecosystem.RolePlatform, "bom", "a BOM or platform aligning versions"},
	{ecosystem.RoleManaged, "mgd", "sets the version others use"},
	{ecosystem.RoleParent, "par", "the parent POM"},
}

func roleTag(role ecosystem.Role) string {
	for _, t := range roleTags {
		if t.role == role {
			return t.tag
		}
	}
	return ""
}

// viaTags are the Requested column's tags for a version that comes from a
// shared entry, and what each means for the help legend.
var viaTags = []struct {
	via        ecosystem.Via
	tag, means string
}{
	{ecosystem.ViaCatalog, "cat", "from a version catalog"},
	{ecosystem.ViaProperty, "prop", "from a property or variable"},
	{ecosystem.ViaWorkspace, "ws", "inherited from the workspace"},
	{ecosystem.ViaOverride, "ovr", "set by an override"},
}

// lockBehindTag follows the name of a package whose lockfile has not caught
// up with its request: the row's status describes the requested version,
// and r installs it. It sits in the Package column, which has room to
// spare, so the version columns do not move when it comes and goes.
const lockBehindTag = "lock"

func viaTag(via ecosystem.Via) string {
	for _, t := range viaTags {
		if t.via == via {
			return t.tag
		}
	}
	return ""
}

// requestedText is the Requested column: the spec in effect, which for a
// version from a catalog, property, or the workspace is the shared entry's.
// Vendored files show their version.
func requestedText(r *model.Row) (text, tag string) {
	text = r.Dep.Spec
	switch {
	case r.Dep.Role == ecosystem.RoleVendored:
		text = r.Dep.Resolved
		if text == "" {
			text = "?"
		}
	case r.Diverged && r.Current != "" && r.Newest != "":
		// An All Projects row whose projects are at different versions:
		// the oldest and the newest.
		text = shortVersion(r.Current) + "–" + shortVersion(r.Newest)
	case r.Dep.Via != "" && r.Dep.EffectiveSpec != "":
		text = r.Dep.EffectiveSpec
	}
	text = shortVersion(text)
	if installedDiffers(r, text) {
		// A bare requirement such as Cargo's 1.5.4 reads as the version
		// in use, and a range such as ^5.3.3 as its base; when the
		// lockfile has moved past it, say so: "1.5.4 → 1.13.2",
		// "^5.3.3 → 5.9.3".
		text += " → " + shortVersion(r.Dep.Resolved)
	}
	switch {
	case r.ReadOnly():
		tag = "ro"
	case pinnedPast(r):
		tag = "pin"
	default:
		tag = viaTag(r.Dep.Via)
	}
	return text, tag
}

// pinnedPast reports whether a newer version is past r's hold
// (Dependency.Held), which u stays inside: the "pin" tag, so the question
// that going past it asks is no surprise.
func pinnedPast(r *model.Row) bool {
	if r.PastHold != "" {
		return true
	}
	if len(r.Refs) == 0 || r.Stable == "" {
		return false
	}
	for _, ref := range r.Refs {
		if crosses, _ := model.HoldCrossing(ref.Dependency(), r.Versioning(), r.Stable); crosses {
			return true
		}
	}
	return false
}

// installedDiffers reports whether r's lockfile installs a newer version
// than its Requested text seems to say: a bare version, or the base of a
// range, its first version.
func installedDiffers(r *model.Row, text string) bool {
	if r.Dep.Role == ecosystem.RoleVendored || r.Diverged || r.LockBehind || r.Dep.Resolved == "" || r.Dep.Resolved != r.Current {
		return false
	}
	if text == r.Dep.Resolved || text == "" {
		return false
	}
	if text[0] >= '0' && text[0] <= '9' && !strings.ContainsAny(text, " ,<>=^~*|[]()") {
		return true // a bare version other than the installed one
	}
	base := rangeBase.FindString(text)
	if base == "" || len(r.Refs) == 0 {
		return false // no version to compare, such as a dist-tag or a git URL
	}
	v := r.Versioning()
	for _, candidate := range []string{base, base + ".0", base + ".0.0"} {
		if c, ok := v.Compare(candidate, r.Dep.Resolved); ok {
			return c < 0
		}
	}
	return false
}

// rangeBase finds the first version in a range: 5.3.3 in ^5.3.3, 1.0 in
// ">=1.0, <2", 1.0 in [1.0,2.0).
var rangeBase = regexp.MustCompile(`\d+(?:\.\d+)*(?:-[0-9A-Za-z.-]+)?`)

// blockersTag follows the Available column's target when the update waits
// for other packages' updates first.
const blockersTag = " [deps]"

// availableParts styles the Available column: the version the update target
// chooses, and the latest in parentheses when it is newer. Yellow or purple
// is an update and green the version in use; in a row whose projects are at
// different versions, muted is a version older than the newest of them.
func availableParts(r *model.Row) (target, stable string) {
	target = styleSubtle.Render("-")
	if version := onlyNotWritten(r); version != "" {
		return styleMuted.Render("(") + availableStyle(r, version, stylePurple).Render(shortVersion(version)) + styleMuted.Render(")"), ""
	}
	if r.Target != "" {
		s := styleGreen
		if r.Update != "" {
			s = styleYellow
		}
		if r.Diverged {
			s = availableStyle(r, r.Target, styleYellow)
		}
		target = s.Render(shortVersion(r.Target))
		if lowest := lowestRefUpdate(r); lowest != "" && !sameShownVersion(r, lowest, r.Target) {
			target = s.Render(shortVersion(lowest)) + styleMuted.Render("–") + target
		}
		if len(r.Blockers) > 0 {
			target += styleYellow.Render(blockersTag)
		}
	}
	if r.Stable != "" && !sameShownVersion(r, r.Stable, r.Target) {
		stable = styleMuted.Render("(") + availableStyle(r, r.Stable, stylePurple).Render(shortVersion(r.Stable)) + styleMuted.Render(")")
	}
	return target, stable
}

// sameShownVersion reports whether a and b are one version: in a merged
// row whose newest project is at the latest, the target and the latest a
// writes into the others are, and the column says it once.
func sameShownVersion(r *model.Row, a, b string) bool {
	c, ok := r.Versioning().Compare(a, b)
	return ok && c == 0
}

// availableStyle is update for a version newer than the row's (the newest
// of a diverged row's), green for the same version, and muted for an older
// one.
func availableStyle(r *model.Row, version string, update style.Style) style.Style {
	in := r.Current
	if r.Diverged {
		in = r.Newest
	}
	if in == "" {
		return update
	}
	c, ok := r.Versioning().Compare(version, in)
	switch {
	case !ok || c > 0:
		return update
	case c < 0:
		return styleMuted
	}
	return styleGreen
}

// onlyNotWritten is the newer version of a row that u updates to nothing: the
// column then shows only it, in parentheses.
func onlyNotWritten(r *model.Row) string {
	switch {
	case r.Update != "" && r.ReadOnly():
		return cmp.Or(r.Stable, r.Update)
	case installedTarget(r):
		return r.Stable
	}
	return ""
}

// installedTarget reports whether r's Available target is the version
// already in use while a newer version is offered in parentheses: the
// column then shows only "(7.0.2)", not the target u has already reached.
func installedTarget(r *model.Row) bool {
	if r.Target == "" || r.Update != "" || r.Stable == "" || r.Diverged || r.Current == "" || len(r.Blockers) > 0 {
		return false
	}
	c, ok := r.Versioning().Compare(r.Target, r.Current)
	return ok && c == 0
}

func availableText(r *model.Row) string {
	if version := onlyNotWritten(r); version != "" {
		return "(" + shortVersion(version) + ")"
	}
	text := "-"
	if r.Target != "" {
		text = shortVersion(r.Target)
		if lowest := lowestRefUpdate(r); lowest != "" && !sameShownVersion(r, lowest, r.Target) {
			// The projects each get their own: the spread, as Requested
			// shows the versions they are at.
			text = shortVersion(lowest) + "–" + text
		}
		if len(r.Blockers) > 0 {
			text += blockersTag
		}
	}
	if r.Stable != "" && !sameShownVersion(r, r.Stable, r.Target) {
		text += " (" + shortVersion(r.Stable) + ")"
	}
	return text
}

// lowestRefUpdate is the oldest of the targets u gives the projects of a
// row whose projects each get their own (RefUpdates), or "".
func lowestRefUpdate(r *model.Row) string {
	lowest := ""
	for _, target := range r.RefUpdates {
		if target != "" && (lowest == "" || ecosystem.Newer(r.Versioning(), lowest, target)) {
			lowest = target
		}
	}
	return lowest
}

// pseudoVersion matches a Go pseudo-version's timestamp and commit:
// v0.0.0-20240102150405-abcdef123456, or with a prerelease or patch base.
var pseudoVersion = regexp.MustCompile(`^(.*?)([-.])(?:0\.)?(\d{8})\d{6}-[0-9a-f]{12}(\+incompatible)?$`)

// shortVersion shortens a Go pseudo-version to its base and commit date
// for the list ("v0.0.0-20240102…"); the detail shows it in full.
func shortVersion(v string) string {
	if m := pseudoVersion.FindStringSubmatch(v); m != nil {
		return m[1] + "-" + m[3] + "…"
	}
	return v
}

// truncateName fits a package name into width, keeping its distinguishing
// tail: the end of a module path or a Maven artifact ID, after an ellipsis
// at a / or : boundary. Other names lose their middle.
func truncateName(name string, width int) string {
	if style.Width(name) <= width {
		return name
	}
	if width < 4 {
		return truncate(name, width)
	}
	// Module paths break at slashes; Maven coordinates and plugin IDs at
	// the colon or a dot.
	separators := ":."
	if strings.Contains(name, "/") {
		separators = "/"
	}
	for i := 0; i < len(name); i++ {
		if !strings.ContainsRune(separators, rune(name[i])) {
			continue
		}
		if tail := name[i:]; style.Width(tail)+1 <= width && style.Width(tail) > 1 {
			return "…" + tail
		}
	}
	// Even the last segment is too wide: drop the rest and keep the
	// segment's start and end, which tell rows apart (spring-boot-maven-
	// plugin, native-maven-plugin; spring-boot-starter-actuator).
	last := name
	if i := strings.LastIndexAny(name, separators); i >= 0 && i < len(name)-1 {
		last = name[i+1:]
	}
	if strings.HasSuffix(last, "-plugin") {
		// maven-checkstyle-plugin, maven-enforcer-plugin: the end is
		// shared, and the row's build tag already says it is a plugin.
		runes := []rune(last)
		return string(runes[:max(1, width-1)]) + "…"
	}
	return truncateMiddle(last, width)
}

// sectionTallies counts the rows that need attention: vulnerable, failed,
// deprecated, and with an update (⇑ and ↑). A deprecated row counts as
// deprecated whatever its status glyph shows. Rows still loading count
// nowhere.
func sectionTallies(rows []packageRow) string {
	deprecated := model.Filter{Deprecated: true}
	counts := make(map[model.Status]int)
	for i := range rows {
		r := rows[i].model()
		status := r.Status()
		if status == model.StatusLoading {
			continue
		}
		if status != model.StatusDeprecated {
			counts[status]++
		}
		if deprecated.Match(*r) {
			counts[model.StatusDeprecated]++
		}
	}
	var parts []string
	for _, status := range []model.Status{model.StatusVulnerable, model.StatusFailed, model.StatusDeprecated, model.StatusLatest, model.StatusUpdate} {
		if counts[status] > 0 {
			mark := statusGlyphs[status]
			parts = append(parts, mark.style.Render(fmt.Sprintf("%s%d", glyph(mark.icon), counts[status])))
		}
	}
	return strings.Join(parts, " ")
}

// sectionRows puts a rule before each ecosystem's rows when more than one
// ecosystem has rows.
func sectionRows(sections []ecosystem.ID, rowsBy map[ecosystem.ID][]packageRow) []packageRow {
	shown := 0
	for _, id := range sections {
		if len(rowsBy[id]) > 0 {
			shown++
		}
	}
	var rows []packageRow
	for _, id := range sections {
		section := rowsBy[id]
		if len(section) == 0 {
			continue
		}
		if shown > 1 {
			rule := &packageRule{ecosystem: id, count: len(section), tallies: sectionTallies(section)}
			rows = append(rows, packageRow{rule: rule})
		}
		rows = append(rows, section...)
	}
	return rows
}

func (m *App) firstSelectableRow() int {
	for i, row := range m.packages.rows {
		if row.rule == nil {
			return i
		}
	}
	return 0
}

// selectableRow moves index off a rule, in direction delta, or back the
// other way at an end.
func (m *App) selectableRow(index, delta int) int {
	rows := m.packages.rows
	if len(rows) == 0 {
		return 0
	}
	index = min(max(0, index), len(rows)-1)
	if delta == 0 {
		delta = 1
	}
	for i := index; i >= 0 && i < len(rows); i += delta {
		if rows[i].rule == nil {
			return i
		}
	}
	for i := index; i >= 0 && i < len(rows); i -= delta {
		if rows[i].rule == nil {
			return i
		}
	}
	return index
}
