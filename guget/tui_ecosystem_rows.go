package main

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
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
}

type ecoRef struct {
	project *ecoProject
	index   int
}

func (r *ecoRow) project() *ecoProject { return r.refs[0].project }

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
	return &model.Project{
		Project:             p.project,
		Adapter:             p.adapter,
		Assessments:         p.assessments,
		Stale:               p.stale,
		InstalledAdvisories: p.installedAdvisories,
		Held:                p.held,
		Policy:              p.updateTarget,
	}
}

// ecoRows builds the rows of projects' dependencies. In All Projects (merge)
// the declarations of a package in several projects are one row.
func (m *App) ecoRows(projects []*ecoProject, merge bool) []packageRow {
	ws := &model.Workspace{}
	owners := make(map[*model.Project]*ecoProject, len(projects))
	for _, p := range projects {
		mp := p.modelProject()
		ws.Projects = append(ws.Projects, mp)
		owners[mp] = p
	}
	var built []model.Row
	if merge {
		built = model.Build(ws, model.View{}, "")
	} else {
		for _, mp := range ws.Projects {
			built = append(built, model.Build(ws, model.View{Project: mp}, "")...)
		}
	}
	rows := make([]packageRow, 0, len(built))
	for _, r := range built {
		rows = append(rows, ecoPackageRow(r, owners))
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
		ref:     PackageReference{Name: r.Dep.Name, Requested: r.Dep.Spec},
		source:  r.Source,
		eco:     e,
		loading: r.State == model.Loading,
	}
	switch r.State {
	case model.Loading:
	case model.Failed:
		row.err = errors.New(r.Problem)
	default:
		row.vulnerable = r.Vulnerable()
		row.deprecated = r.Deprecated != ""
	}
	return row
}

// notOfferedWhy completes "Nothing newer ..." for a row whose only newer
// version is a's: outside the spec, or one the project's platforms cannot
// use.
func (r *ecoRow) notOfferedWhy() string {
	if r.Offer.LatestCompat == ecosystem.Incompatible {
		return "that this project can use"
	}
	return "within " + r.Dep.EffectiveSpec
}

// versioning is the version rules of the row's ecosystem.
func (r *ecoRow) versioning() ecosystem.Versioning { return r.project().adapter.Versioning() }

// ecosystemName is how people write the ecosystem's name.
func (m *App) ecosystemName(id ecosystem.ID) string {
	if id == ecosystem.NuGet {
		return "NuGet"
	}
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
// Vendored files show their version. A NuGet exact pin is followed by "pin".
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
	if r.Ecosystem == ecosystem.NuGet && r.Dep.Pinned && !r.Diverged {
		// Only NuGet's list has marked exact pins; the other ecosystems'
		// pins show in their spec ("=1.2.3", "==1.2.3").
		text += " pin"
	}
	switch {
	case r.ReadOnly():
		tag = "ro"
	default:
		tag = viaTag(r.Dep.Via)
	}
	return text, tag
}

// status is the row's glyph by this list's own precedence, which the TUI's
// status sort shares. model.Row.Status has the single precedence for every
// ecosystem (update before deprecated); the list moves to it together with
// NuGet's rows.
func (r *ecoRow) status(row packageRow) (string, style.Style) {
	switch {
	case row.loading:
		return ".", styleAccent
	// The same precedence as the status sort: error, vulnerable,
	// deprecated, then updates.
	case row.err != nil:
		return "✗", styleRed
	case row.vulnerable:
		return "▲", styleRed
	case r.Unchecked != "":
		return "?", styleMuted
	case row.deprecated:
		return "~", styleYellow
	case r.Update != "" && r.Stable != "":
		return "⇑", stylePurple
	case r.Update != "":
		return "↑", styleYellow
	case r.OffersUpdate():
		// Only a has a version: outside the spec. A latest version the
		// project's platforms cannot use is not offered, as NuGet's
		// incompatible versions are not.
		return "⇑", stylePurple
	case r.Target == "" && (r.Dep.Source == "" || r.Current == ""):
		// Nothing to compare: a workspace link, or a declaration with no
		// version of its own (BOM-managed). ✓ would claim it was checked.
		return "-", styleMuted
	case r.Assessment != nil && r.Target == "" && r.Offer.Latest == "":
		// No registry was asked (a build with no repositories), or the
		// projects of a merged row share no version: nothing says the
		// row is current.
		return "?", styleMuted
	}
	return "✓", styleGreen
}

// blockersTag follows the Available column's target when the update waits
// for other packages' updates first.
const blockersTag = " [deps]"

// availableParts styles the Available column: the version the update target
// chooses, and the latest in parentheses when it is newer. Yellow or purple
// is an update and green the version in use; in a row whose projects are at
// different versions, muted is a version older than the newest of them.
func availableParts(r *model.Row) (target, stable string) {
	target = styleSubtle.Render("-")
	if r.Target != "" {
		s := styleGreen
		if r.Update != "" {
			s = styleYellow
		}
		if r.Diverged {
			s = availableStyle(r, r.Target, styleYellow)
		}
		target = s.Render(shortVersion(r.Target))
		if len(r.Blockers) > 0 {
			target += styleYellow.Render(blockersTag)
		} else if r.Ecosystem == ecosystem.NuGet {
			// NuGet's rows have always drawn the tag's empty span; the
			// golden frames hold those bytes.
			target += styleYellow.Render("")
		}
	}
	if r.Stable != "" {
		stable = styleMuted.Render("(") + availableStyle(r, r.Stable, stylePurple).Render(shortVersion(r.Stable)) + styleMuted.Render(")")
	}
	return target, stable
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

func availableText(r *model.Row) string {
	text := "-"
	if r.Target != "" {
		text = shortVersion(r.Target)
		if len(r.Blockers) > 0 {
			text += blockersTag
		}
	}
	if r.Stable != "" {
		text += " (" + shortVersion(r.Stable) + ")"
	}
	return text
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

// sectionTallies counts the rows that need attention, by status glyph.
func sectionTallies(rows []packageRow) string {
	order := []string{"▲", "✗", "~", "⇑", "↑"}
	counts := make(map[string]int)
	styles := make(map[string]style.Style)
	for _, row := range rows {
		icon := row.statusIcon()
		counts[icon]++
		styles[icon] = row.statusStyle()
	}
	var parts []string
	for _, icon := range order {
		if counts[icon] > 0 {
			parts = append(parts, styles[icon].Render(fmt.Sprintf("%s%d", icon, counts[icon])))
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
			rows = append(rows, packageRow{ref: PackageReference{Name: ""}, rule: rule})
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
