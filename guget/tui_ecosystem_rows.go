package main

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	style "github.com/nulifyer/guget/internal/ui/style"
)

// ecoRow is a package row of another ecosystem: one dependency, or in All
// Projects the same declaration in several projects.
type ecoRow struct {
	refs       []ecoRef
	dep        ecosystem.Dependency
	assessment *ecosystem.Assessment // nil while loading
	// ecoVersions are current, update (what u writes), stable (what a
	// writes), target (the Available column's first version), and stale.
	ecoVersions
	// unchecked says why nothing is known about a vendored library: its
	// files name no version, or no npm package has its folder's name.
	unchecked string
	// installedAdvisories are the advisories of the version the lockfile
	// still has when it is behind (stale); the assessment's advisories
	// are then those of the requested version.
	installedAdvisories []ecosystem.Advisory
	// held is one more than the status-sort rank the row keeps while it
	// loads (ecoProject.held); zero when it sorts by its own status.
	held int
}

type ecoRef struct {
	project *ecoProject
	index   int
}

func (r *ecoRow) project() *ecoProject { return r.refs[0].project }

func (r *ecoRow) readOnly() bool { return !r.dep.Edit.Supported }

// packageRule heads a section of the package list.
type packageRule struct {
	ecosystem ecosystem.ID
	count     int
	tallies   string
}

// ecoRows builds the rows of projects' dependencies. In All Projects (merge)
// the same declaration in several projects is one row.
func (m *App) ecoRows(projects []*ecoProject, merge bool) []packageRow {
	var rows []packageRow
	index := make(map[string]int)
	for _, p := range projects {
		for i, dep := range p.project.Dependencies {
			key := ""
			if merge && dep.Role != ecosystem.RoleVendored {
				key = string(p.project.Ecosystem) + "\x00" + dep.Name + "\x00" + dep.EffectiveSpec + "\x00" + dep.Resolved + "\x00" + dep.Source
			}
			if at, ok := index[key]; ok && key != "" {
				rows[at].eco.refs = append(rows[at].eco.refs, ecoRef{p, i})
				continue
			}
			row := newEcoPackageRow(p, i)
			if key != "" {
				index[key] = len(rows)
			}
			rows = append(rows, row)
		}
	}
	for _, row := range rows {
		if len(row.eco.refs) > 1 {
			row.eco.versions() // choose for every project the row stands for
		}
	}
	return rows
}

func newEcoPackageRow(p *ecoProject, i int) packageRow {
	dep := p.project.Dependencies[i]
	e := &ecoRow{refs: []ecoRef{{p, i}}, dep: dep}
	e.assessment = e.refs[0].assessment()
	row := packageRow{
		ref:    PackageReference{Name: dep.Name, Requested: dep.Spec},
		source: ecoSourceLabel(p.adapter, dep),
		eco:    e,
	}
	e.versions()
	if e.stale && i < len(p.installedAdvisories) {
		e.installedAdvisories = p.installedAdvisories[i]
	}
	if dep.Role == ecosystem.RoleVendored && dep.Resolved == "" {
		e.unchecked = "No file names its version, so Guget cannot compare it."
	}
	switch a := e.assessment; {
	case a == nil && dep.Source != "":
		row.loading = true
		if i < len(p.held) {
			e.held = p.held[i]
		}
	case a == nil:
	case a.Err != "" && dep.Role == ecosystem.RoleVendored:
		// A folder name is only a guess at the package; failing to find it
		// is not an error in the workspace.
		e.unchecked = "No npm package is named " + dep.Name + ", so Guget cannot check it."
	case a.Err != "":
		row.err = errors.New(a.Err)
	default:
		row.vulnerable = vulnerabilityCount(a.Advisories) > 0
		row.deprecated = a.Deprecated != ""
		if a.Source != "" {
			row.source = ecoSourceLabel(p.adapter, ecosystem.Dependency{Source: a.Source})
		}
	}
	return row
}

// vulnerabilityCount counts the advisories that are vulnerabilities, leaving
// out informational ones such as an unmaintained crate.
func vulnerabilityCount(advisories []ecosystem.Advisory) int {
	n := 0
	for _, a := range advisories {
		if a.Vulnerability() {
			n++
		}
	}
	return n
}

// versions fills current, update, stable, and target from the declaration
// and the assessments of every project the row stands for.
func (r *ecoRow) versions() {
	assessments := []*ecosystem.Assessment{r.assessment}
	for _, ref := range r.refs[1:] {
		assessments = append(assessments, ref.assessment())
	}
	r.ecoVersions = computeEcoVersions(r.dep, assessments, r.versioning(), r.project().adapter.Info(), r.project().updateTarget)
}

// assessment is the reference's current assessment, or nil while it loads
// or after its manifest changed.
func (ref ecoRef) assessment() *ecosystem.Assessment {
	p := ref.project
	if ref.index < len(p.assessments) && (ref.index >= len(p.stale) || !p.stale[ref.index]) {
		return &p.assessments[ref.index]
	}
	return nil
}

// notOfferedWhy completes "Nothing newer ..." for a row whose only newer
// version is a's: outside the spec, or one the project's platforms cannot
// use.
func (r *ecoRow) notOfferedWhy() string {
	if r.offer.LatestCompat == ecosystem.Incompatible {
		return "that this project can use"
	}
	return "within " + r.dep.EffectiveSpec
}

// offersUpdate reports whether u or a has a version to write that the row
// counts as an update: a latest version that only passes the spec does,
// one the project's platforms cannot use does not unless u also has one.
func (r *ecoRow) offersUpdate() bool {
	return r.update != "" || (r.stable != "" && r.offer.LatestCompat != ecosystem.Incompatible)
}

// versioning is the version rules of the row's ecosystem.
func (r *ecoRow) versioning() ecosystem.Versioning { return r.project().adapter.Versioning() }

// ecoSourceLabel is the Source column: the adapter's short name for a public
// registry, or the host.
func ecoSourceLabel(adapter ecosystem.Adapter, dep ecosystem.Dependency) string {
	switch {
	case dep.Role == ecosystem.RoleVendored:
		return "vendored"
	case dep.Source == "":
		// No registry: a workspace member, a path, or a git repository.
		return "-"
	}
	if u, err := url.Parse(dep.Source); err == nil && u.Host != "" {
		if adapter != nil {
			if label, ok := adapter.Info().Registries[u.Host]; ok {
				return label
			}
		}
		return u.Host
	}
	return dep.Source
}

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
// Vendored files show their version.
func (r *ecoRow) requestedText() (text, tag string) {
	text = r.dep.Spec
	switch {
	case r.dep.Role == ecosystem.RoleVendored:
		text = r.dep.Resolved
		if text == "" {
			text = "?"
		}
	case r.dep.Via != "" && r.dep.EffectiveSpec != "":
		text = r.dep.EffectiveSpec
	}
	text = shortVersion(text)
	switch {
	case r.readOnly():
		tag = "ro"
	default:
		tag = viaTag(r.dep.Via)
	}
	return text, tag
}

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
	case r.unchecked != "":
		return "?", styleMuted
	case row.deprecated:
		return "~", styleYellow
	case r.update != "" && r.stable != "":
		return "⇑", stylePurple
	case r.update != "":
		return "↑", styleYellow
	case r.offersUpdate():
		// Only a has a version: outside the spec. A latest version the
		// project's platforms cannot use is not offered, as NuGet's
		// incompatible versions are not.
		return "⇑", stylePurple
	case r.target == "" && (r.dep.Source == "" || r.current == ""):
		// Nothing to compare: a workspace link, or a declaration with no
		// version of its own (BOM-managed). ✓ would claim it was checked.
		return "-", styleMuted
	case r.assessment != nil && r.target == "" && r.offer.Latest == "":
		// No registry was asked (a build with no repositories), or the
		// projects of a merged row share no version: nothing says the
		// row is current.
		return "?", styleMuted
	}
	return "✓", styleGreen
}

// availableParts styles the Available column: the version the spec allows,
// and the latest in parentheses when it is newer.
func (r *ecoRow) availableParts() (target, stable string) {
	target = styleSubtle.Render("-")
	if r.target != "" {
		s := styleGreen
		if r.update != "" {
			s = styleYellow
		}
		target = s.Render(shortVersion(r.target))
	}
	if r.stable != "" {
		stable = styleMuted.Render("(") + stylePurple.Render(shortVersion(r.stable)) + styleMuted.Render(")")
	}
	return target, stable
}

func (r *ecoRow) availableText() string {
	text := "-"
	if r.target != "" {
		text = shortVersion(r.target)
	}
	if r.stable != "" {
		text += " (" + shortVersion(r.stable) + ")"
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
