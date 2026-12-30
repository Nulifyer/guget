package main

import (
	"cmp"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/remediation"
	style "github.com/nulifyer/guget/internal/ui/style"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// The detail panel shows values in columns rather than sentences: what
// each key moves the package to, what is wrong with it, which files
// change, and what the package is. What is as it should be has no row.

// renderEcoDetail is the panel's scrolling content; detailHead is the
// rows above it.
func (m *App) renderEcoDetail(row packageRow) string {
	e := row.eco
	w := max(10, m.detail.vp.Width())
	var info *ecosystem.PackageInfo
	if e.Dep.Role != ecosystem.RoleVendored {
		// Fetched once in the background.
		m.ensureEcoPackage(e.project(), e.Dep)
		info = m.ecoPackageInfo(row)
	}
	// The files come before the vulnerabilities, which can be many.
	return strings.Join(joinBlocks(m.detailWhere(e, w), m.detailKeys(row, w), m.detailIssues(row, info, w),
		m.detailFiles(row, w), detailAdvisories(e, w), detailAbout(e.Row, info, w)), "\n")
}

// detailHead is the rows above the scrolling content: the package's name,
// linked to its page, and its source when it fits beside it.
func detailHead(e *ecoRow, w int) []string {
	name := styleAccentBold.Render(e.Name)
	link := e.project().adapter.PackageURL(e.Dep)
	if lines := breakName(e.Name, w); len(lines) > 1 {
		for i, line := range lines {
			lines[i] = hyperlinkBare(link, styleAccentBold.Render(line))
		}
		return lines
	}
	if linked := hyperlink(link, name); style.Width(linked) <= w {
		name = linked
	}
	if source := detailSource(e); source != "" && style.Width(name)+1+style.Width(source) <= w {
		return detailSides(name, styleMuted.Render(source), w)
	}
	return []string{name}
}

// detailSource is the row's source by the name the list shows, or "" for
// a package without one.
func detailSource(e *ecoRow) string {
	if e.Source == "-" {
		return ""
	}
	return logging.RedactURL(e.Source)
}

// detailWhere is the projects that declare the package, with a tag for a
// pin or a read-only declaration, and the source when the head has no room
// for it.
func (m *App) detailWhere(e *ecoRow, w int) []string {
	tag := ""
	switch {
	case e.readOnly():
		tag = styleYellow.Render("read-only")
	case allRefs(e, func(d ecosystem.Dependency) bool { return d.Pinned || d.Held }):
		tag = styleTextBold.Render("pinned")
	}
	room := w
	if tag != "" {
		room = w - style.Width(tag) - 1
	}
	lines := detailSides(styleSubtle.Render(ecoDetailWhere(e, room)), tag, w)
	if source := detailSource(e); source != "" {
		head := detailHead(e, w)
		if !strings.Contains(text.Strip(strings.Join(head, "\n")), " "+source) {
			lines = append(lines, text.Wrap(styleMuted.Render(source), w)...)
		}
	}
	return lines
}

func allRefs(e *ecoRow, is func(ecosystem.Dependency) bool) bool {
	return !slices.ContainsFunc(e.Refs, func(r model.Ref) bool { return !is(r.Dependency()) })
}

// ecoDetailWhere names the projects that declare the package, or counts
// them when the names do not fit in w, and adds what the package is for
// when that is the same in each: "web · dev".
func ecoDetailWhere(e *ecoRow, w int) string {
	var projects []string
	for _, ref := range e.refs {
		if name := ecoProjectName(ref.project); !slices.Contains(projects, name) {
			projects = append(projects, name)
		}
	}
	where := strings.Join(projects, ", ")
	if len(projects) > 1 && style.Width(where) > w {
		where = plural(len(projects), "project")
	}
	role := e.Dep.Role
	if tag := roleTag(role); tag != "" && allRefs(e, func(d ecosystem.Dependency) bool { return d.Role == role }) &&
		style.Width(where+" · "+tag) <= w {
		where += " · " + tag
	}
	return where
}

// detailKeys is a row for each version a key moves the package to: the
// key, the version, how far it moves, how many of the known
// vulnerabilities it fixes, and what is special about it: u's version, the
// latest stable one when it is newer, and the lowest that fixes them all,
// which v picks.
func (m *App) detailKeys(row packageRow, w int) []string {
	e := row.eco
	if row.loading {
		return []string{m.ctx.Spinner.View() + " " + styleAccent.Render("loading")}
	}
	var rows []detailRow
	seen := map[string]bool{}
	vulnerable := model.VulnerabilityCount(e.Advisories) > 0
	add := func(keys, version, shown string, st style.Style, change ecosystem.Change, one bool, notes ...string) {
		seen[version] = true
		cells := []string{styleAccentBold.Render(keys), st.Render(shown)}
		size := ""
		if change != ecosystem.ChangeUnknown {
			size = change.String()
		}
		cells = append(cells, styleSubtle.Render(size))
		if vulnerable {
			cells = append(cells, fixesCell(e, version, one))
		}
		for _, note := range notes {
			if note != "" {
				cells = append(cells, note)
			}
		}
		rows = append(rows, detailRow{cells: trimCells(cells)})
	}

	u, change := e.Update, e.UpdateChange
	if u == "" {
		u, change = e.PastHold, e.PastHoldChange
	}
	stable := e.Stable
	keyU, keyV := "u", "v"
	if e.readOnly() {
		keyU, keyV = "–", "–" // newer, but no key writes it
	}
	if u != "" {
		shown := shortVersion(u)
		if e.RefUpdates != nil {
			shown = "per project"
			change = ecosystem.ChangeUnknown
		}
		add(keyU, u, shown, styleYellow, change, false, m.pinNote(e, ""))
	}
	if stable != "" && stable != u {
		note := m.pinNote(e, stable)
		if e.StableUnusable() && !e.StableDropped() {
			note = styleYellow.Render("! not " + unusableFor(e, stable))
		}
		add(keyV, stable, shortVersion(stable), styleYellow, e.Offer.LatestChange, true, note)
	}
	if !e.readOnly() && !e.Diverged && e.Current != "" && e.Assessment != nil && vulnerable {
		v := e.Versioning()
		if lowest := remediation.LowestFixing(v, e.Current, e.Advisories, e.Assessment.Versions); lowest != "" && !seen[lowest] {
			add("v", lowest, shortVersion(lowest), styleText, ecosystem.UpdateType(v, e.Current, lowest), true, styleSubtle.Render("lowest"))
		}
	}
	if len(rows) == 0 && row.statusIcon() == "✓" && len(m.detailStops(e)) == 0 {
		return []string{styleGreen.Render("✓") + " " + styleSubtle.Render("up to date")}
	}
	// The key, the version, its size, and the fixes stay; notes give way.
	keep := 3
	if vulnerable {
		keep = 4
	}
	return detailTable(rows, w, keep)
}

// trimCells drops the empty cells at the end of a row.
func trimCells(cells []string) []string {
	for len(cells) > 0 && style.Width(cells[len(cells)-1]) == 0 {
		cells = cells[:len(cells)-1]
	}
	return cells
}

// fixesCell says how many of the row's vulnerabilities version fixes:
// "fixes 2/5", green when it is all of them. In a row whose projects each
// get their own version, u's counts those that no project keeps; one is set
// for a version that every project gets, as v writes it.
func fixesCell(e *ecoRow, version string, one bool) string {
	total, fixed := 0, 0
	for _, adv := range e.Advisories {
		if !adv.Vulnerability() {
			continue
		}
		total++
		stays := slices.ContainsFunc(e.Refs, func(ref model.Ref) bool {
			a := ref.Assessment()
			if a == nil || !slices.ContainsFunc(a.Advisories, adv.Same) {
				return false
			}
			target := version
			if i := slices.Index(e.Refs, ref); !one && e.RefUpdates != nil {
				target = e.RefUpdates[i]
			}
			return !remediation.Fixes(e.Versioning(), model.CurrentVersion(ref), target, adv, a.Versions)
		})
		if !stays {
			fixed++
		}
	}
	if total == 0 {
		return ""
	}
	st := styleYellow
	if fixed == total {
		st = styleGreen
	}
	return st.Render(fmt.Sprintf("fixes %d/%d", fixed, total))
}

// pinNote is what u, or v with the version picked, does to a pin: it asks
// before it moves one. A range with no form to keep is left to an edit by
// hand.
func (m *App) pinNote(e *ecoRow, picked string) string {
	if e.readOnly() {
		return ""
	}
	pins := m.ecoKeyPins(e, picked)
	switch {
	case len(pins) > 1:
		return styleSubtle.Render("moves " + plural(len(pins), "pin"))
	case len(pins) == 0:
		return ""
	case !pins[0].held:
		return styleSubtle.Render("moves pin")
	}
	target := cmp.Or(picked, e.PastHold)
	for _, ref := range e.Refs {
		if crosses, spec := model.HoldCrossing(ref.Dependency(), e.Versioning(), target); crosses && spec == "" {
			return styleYellow.Render("edit by hand")
		}
	}
	return styleSubtle.Render("past pin")
}

// unusableFor names what cannot use version: the platforms of the row's
// projects ("net8.0"), or the projects when only some of them cannot.
func unusableFor(e *ecoRow, version string) string {
	var projects, platforms []string
	for i, ref := range e.Refs {
		a := ref.Assessment()
		if a == nil || !slices.ContainsFunc(a.Versions, func(pv ecosystem.PublishedVersion) bool {
			return pv.Version == version && pv.Compat.NotOffered()
		}) {
			continue
		}
		projects = append(projects, ecoProjectName(e.refs[i].project))
		project := ref.Project.Project
		if len(a.Platforms) > 0 {
			project.Platforms = a.Platforms
		}
		if label := model.PlatformLabel(project); label != "" && !slices.Contains(platforms, label) {
			platforms = append(platforms, label)
		}
	}
	switch {
	case len(projects) > 0 && len(projects) < len(e.Refs):
		return strings.Join(projects, ", ")
	case len(platforms) == 1:
		return platforms[0]
	}
	return "usable"
}

// detailIssues is what is wrong with the row or in the way of its update,
// each under its marker.
func (m *App) detailIssues(row packageRow, info *ecosystem.PackageInfo, w int) []string {
	e := row.eco
	var blocks [][]string
	issue := func(marker string, st style.Style, head string, under ...string) {
		lines := detailMarked(st.Render(glyph(marker)), st.Render(head), w)
		for _, u := range under {
			if u != "" {
				lines = append(lines, detailIndent(u, 2, w)...)
			}
		}
		blocks = append(blocks, lines)
	}
	subtle := func(s string) string { return styleSubtle.Render(s) }

	if row.err != nil {
		raw := logging.RedactCredentials(row.err.Error())
		if note, skipped := deliberateSkip(raw); skipped {
			// Left out on purpose: retrying changes nothing.
			issue("?", styleMuted, "not checked", subtle(note))
		} else {
			// The status row's words, not the Go error chain; the log has that.
			issue("✗", styleRed, "lookup failed", subtle(shortProblem(describeProblem(rowLookupHost(row), row.name, raw))),
				styleAccentBold.Render("^r")+subtle(" retry  ")+styleAccentBold.Render("l")+subtle(" log"))
		}
	}
	if e.Unchecked != "" {
		why, _, _ := strings.Cut(e.Unchecked, ", so Guget")
		if note, skipped := deliberateSkip(e.Unchecked); skipped {
			why = note // the setting, and how to lift it
		}
		issue("?", styleMuted, "not checked", subtle(why))
	}
	if e.Offer.LatestCompat == ecosystem.Unchecked && e.frameworkUnknown() {
		issue("?", styleMuted, frameworkUnknownToken, subtle("versions not checked against it"))
	}
	for _, note := range unsureNotes(&e.Row) {
		if note.unlisted != "" {
			issue("?", styleYellow, note.where()+note.unlisted+" not listed", subtle("no source has it; every listed version is older"))
		} else if note.onlyUnlisted {
			issue("?", styleMuted, note.where()+"only unlisted versions")
		} else {
			issue("?", styleMuted, note.where()+"no source lists a version")
		}
	}
	if len(e.Unanswered) > 0 {
		under := []string{subtle("newer versions may be missing")}
		for _, u := range e.Unanswered {
			if !isUnreachable(u.Err) {
				under = append(under, subtle(describeProblem(u.Source, row.name, logging.RedactCredentials(u.Err))))
			}
		}
		under = append(under, styleAccentBold.Render("^r")+subtle(" retry  ")+styleAccentBold.Render("l")+subtle(" log"))
		issue("?", styleYellow, unansweredHead(e.Unanswered), under...)
	}
	if key, why := m.queuedReason(row); key != "" {
		issue("…", styleAccent, key+" queued", subtle(why), styleAccentBold.Render("esc")+subtle(" drop"))
	}
	if e.readOnly() {
		// What u would add sends the package's name to public registries, so
		// the adapter's whole explanation stays.
		issue("-", styleYellow, e.Dep.Edit.Reason, subtle(adoptOffer(row)))
	}
	for _, installed := range e.Unusable {
		head, why := installed.Version+" not usable", installedProblem(e, installed)
		if strings.HasPrefix(why, "by ") {
			head, why = head+" "+why, ""
		}
		issue("!", styleYellow, head, subtle(why))
	}
	for _, installed := range e.InstalledWarnings {
		issue("!", styleYellow, installed.Version+" installs with a warning", subtle(installedProblem(e, installed)))
	}
	for i, installed := range e.InstalledDropped {
		if i == 0 || installed.Version != e.InstalledDropped[i-1].Version || installed.Reason != e.InstalledDropped[i-1].Reason {
			issue("!", styleYellow, installed.Version+" has "+installed.Reason)
		}
	}
	blocks = append(blocks, m.detailBlockers(e, w))
	for _, why := range m.detailStops(e) {
		issue("!", styleYellow, why)
	}
	if note := m.packages.needs.notes[settledKey{e.refs[0], m.selectedEco() == nil}]; note != "" {
		issue("?", styleYellow, note)
	}
	blocks = append(blocks, m.detailLimits(e, w))
	if e.StableDropped() && e.StableReason != "" {
		issue("!", styleYellow, e.Stable+" has "+e.StableReason)
	} else if e.StableUnusable() && e.StableReason != "" {
		issue("!", styleYellow, strings.TrimSuffix(e.StableReason, "."))
	}
	if e.Withheld != "" {
		issue("⇑", stylePurple, strings.TrimSuffix(e.WithheldReason, "."))
	}
	if u := e.Unserved; u.Version != "" {
		why := "not on " + detailSource(e) + " yet"
		if ago := timeAgo(u.Published); ago != "" {
			why += " · published " + ago
		}
		issue("⇑", stylePurple, u.Version+" on "+u.Registry, subtle(why))
	}
	if n := model.VulnerabilityCount(e.InstalledAdvisories); n > 0 {
		issue("▲", styleRed, plural(n, "vulnerability")+" in the lockfile's version")
	}
	if a := e.Assessment; a != nil {
		if a.AdvisoryErr != "" && len(a.Advisories) == 0 {
			st, why := uncheckedAdvisories(row.name, a.AdvisoryErr)
			issue("?", st, "vulnerabilities not checked", subtle(why))
		}
		if a.Successor != "" {
			issue("⇑", stylePurple, a.Successor, subtle("new module path"))
		}
	}
	deprecated, head := e.Deprecated, "deprecated"
	if deprecated == "" && info != nil {
		// The installed version is not; the package's newest one is.
		deprecated, head = info.Deprecated, "package deprecated"
	}
	if deprecated != "" {
		issue("~", styleYellow, head)
		last := len(blocks) - 1
		blocks[last] = append(blocks[last], detailDeprecation(deprecated, w)...)
	}
	return joinBlocks(blocks...)
}

// maxDeprecationLines is how much of a publisher's message the panel
// shows; guget show has the rest.
const maxDeprecationLines = 3

// detailDeprecation is a deprecation message, cut when it is long but with
// the package to use instead.
func detailDeprecation(message string, w int) []string {
	message = strings.Join(strings.Fields(message), " ")
	lines := detailIndent(styleSubtle.Render(message), 2, w)
	if len(lines) <= maxDeprecationLines+1 {
		return lines
	}
	lines = cutLines(lines, maxDeprecationLines, w)
	if i := strings.LastIndex(message, "; use "); i >= 0 {
		lines = append(lines, detailIndent(styleText.Render(message[i+2:]), 2, w)...)
	}
	return lines
}

// installedProblem is why a project cannot use the version it has, and
// which project when the row covers several.
func installedProblem(e *ecoRow, installed model.Unusable) string {
	why := strings.TrimSuffix(installed.Reason, ".")
	for i, ref := range e.Refs {
		if ref.Project.Manifest != installed.Project {
			continue
		}
		if why == "" {
			if label := model.PlatformLabel(ref.Project.Project); label != "" {
				why = "by " + label
			}
		}
		if len(e.Refs) > 1 {
			why = strings.TrimSpace(ecoProjectName(e.refs[i].project) + "  " + why)
		}
		break
	}
	return why
}

// problemURL finds the URLs in an error, which the panel shortens to
// their hosts; the log has them whole.
var problemURL = regexp.MustCompile(`https?://([^/\s"]+)[^\s":;,]*`)

// uncheckedAdvisories is why the advisories of a package were not looked up,
// and its colour: yellow for a failure, which retrying may help, and muted
// for one left out on purpose, such as a private package.
func uncheckedAdvisories(name, problem string) (style.Style, string) {
	if ecosystem.Deliberate(problem) {
		return styleMuted, shortProblem(problem)
	}
	// A failure, in the status row's words.
	return styleYellow, shortProblem(describeProblem("", name, logging.RedactCredentials(problem)))
}

// shortProblem is an advisory error without what its heading says already
// and with hosts for URLs.
func shortProblem(problem string) string {
	problem = strings.TrimPrefix(problem, ecosystem.NotChecked)
	problem = strings.TrimPrefix(problem, "vulnerabilities not checked: ")
	return problemURL.ReplaceAllString(logging.RedactCredentials(problem), "$1")
}

// settleDetail is what u writes for the row the detail shows, or v with the
// version picked. It is settled once for the row: every change of what the
// workspace holds or of what is known of it makes new rows
// (rebuildPackageRows).
func (m *App) settleDetail(e *ecoRow, picked string) *ecoUpdate {
	if m.detailRow != e {
		m.detailRow, m.detailUpdates = e, map[string]*ecoUpdate{}
	}
	if up := m.detailUpdates[picked]; up != nil {
		return up
	}
	refs := m.ecoScopeRefs(e, scopeSelected)
	if s := m.packages.settled.known[settledKey{e.refs[0], m.selectedEco() == nil}]; s.up != nil && len(refs) == len(e.refs) && (picked == "" || picked == s.kept) {
		// The row was settled off the event loop already.
		settled := s.up
		if picked != "" {
			settled = s.picked
		}
		up := singleUpdate{ecoUpdate: *settled}.withoutFollowers(refs).ecoUpdate
		m.detailUpdates[picked] = &up
		return &up
	}
	req := m.keyRequest(e.judged(), refs, scopeSelected)
	if picked != "" {
		req = m.pickRequest(e.judged(), refs, scopeSelected, picked)
	}
	up := updateOne(m.eco.projects, req, m.relativePath).withoutFollowers(refs).ecoUpdate
	m.detailUpdates[picked] = &up
	return &up
}

// keptByOthers reports whether other projects can be what keeps the row from a
// newer version, which only the settlement says: it is held back, or it has
// nothing newer and takes its version from another file.
func (r *ecoRow) keptByOthers() bool {
	return r.HeldBack && r.Update == "" || r.Status() == model.StatusCurrent && r.Update == "" && r.PastHold == "" && r.Stable == "" && r.Withheld == "" && !allReadOnly(r.refs) &&
		slices.ContainsFunc(r.Refs, func(ref model.Ref) bool {
			d := ref.Dependency()
			return d.VersionOwner != "" && d.VersionOwner != ref.Project.Manifest
		})
}

// detailStops says why u writes less than the package's own target, or
// nothing, as its status line does; nil when it writes that, or when the row
// has a problem of its own that the panel names.
func (m *App) detailStops(e *ecoRow) []string {
	own := e.judged()
	if own.keptByOthers() {
		// Settled off the event loop with the list's rows; the panel is drawn
		// again once it is.
		if s := m.packages.settled.known[settledKey{e.refs[0], m.selectedEco() == nil}]; s.up != nil {
			return s.up.stays
		}
		return nil
	}
	if !own.updates() || own.State == model.Failed {
		return nil
	}
	up := m.settleDetail(e, "")
	switch {
	case up.stop != nil:
		return []string{conflictIn(m.eco.projects, *up.stop)}
	case up.unanswered != "":
		return []string{"not updated: " + logging.RedactCredentials(up.unanswered)}
	}
	return slices.Concat(up.stays, up.stops)
}

// detailNeeded lists what u updates along with the row's package, as its
// question does, under their project when the row covers several; nil when
// u cannot update them all.
func (m *App) detailNeeded(e *ecoRow, w int) []string {
	if e.Update == "" {
		return nil
	}
	up := m.settleDetail(e, "")
	var lines []string
	last := ""
	var rows []detailRow
	flush := func() {
		for _, line := range detailStack(rows, max(1, w-2)) {
			lines = append(lines, "  "+line)
		}
		rows = nil
	}
	versions := slices.Concat(up.versions, up.alongVersions)
	for i, ref := range slices.Concat(up.edited, up.along) {
		if i < len(up.edited) && !slices.Contains(up.with, ref) {
			continue
		}
		if samePackage(ref.project.project.Ecosystem, ref.project.project.Dependencies[ref.index].Name, e.Name) {
			continue // the row's own files say who uses its entry
		}
		manifest := ref.project.project.Manifest
		head := m.relativePath(manifest)
		if e.RefUpdates != nil {
			head += "  " + blockerTarget(e, manifest) // each project has its own
		}
		if (len(e.Refs) > 1 || manifest != e.Refs[0].Project.Manifest) && head != last {
			flush()
			lines = append(lines, detailIndent(styleSubtle.Render(head), 2, w)...)
			last = head
		}
		dep := ref.project.project.Dependencies[ref.index]
		cells := []string{styleText.Render(dep.Name), styleSubtle.Render(newEcoPackageRow(ref.project, ref.index).eco.At()+" → ") + styleYellow.Render(versions[i])}
		if dep.Pinned || dep.Held {
			cells = append(cells, styleTextBold.Render("pinned"))
		}
		rows = append(rows, detailRow{cells: cells})
	}
	flush()
	if len(lines) == 0 {
		return nil
	}
	return append(detailMarked(styleYellow.Render("!"), styleYellow.Render("also updates"), w), lines...)
}

// detailBlockers lists the other packages the row's update needs changed
// (the [deps] tag): what u updates along (detailNeeded), or when it cannot,
// what is requested and what the update needs, under their project when the
// row covers several.
func (m *App) detailBlockers(e *ecoRow, w int) []string {
	if lines := m.detailNeeded(e, w); lines != nil {
		return lines
	}
	if len(e.Blockers) == 0 || len(m.detailStops(e)) > 0 {
		return nil
	}
	lines := detailMarked(styleYellow.Render("!"), styleYellow.Render("update first"), w)
	several := len(e.Refs) > 1
	last := ""
	var rows []detailRow
	flush := func() {
		for _, line := range detailStack(rows, max(1, w-2)) {
			lines = append(lines, "  "+line)
		}
		rows = nil
	}
	for _, b := range e.Blockers {
		head := m.relativePath(b.Project)
		if e.RefUpdates != nil {
			head += "  " + blockerTarget(e, b.Project) // each project has its own
		}
		if (several || b.Project != e.Refs[0].Project.Manifest) && head != last {
			flush()
			lines = append(lines, detailIndent(styleSubtle.Render(head), 2, w)...)
			last = head
		}
		if b.Minimum == "" && b.Limit != "" {
			rows = append(rows, detailRow{cells: []string{styleText.Render(b.Name), styleSubtle.Render(b.Requested + " allows " + b.Limit)}})
			continue
		}
		if b.Lack != "" {
			rows = append(rows, detailRow{cells: []string{styleText.Render(b.Name), styleYellow.Render(b.Minimum) + styleSubtle.Render(", "+b.Lack)}})
			continue
		}
		rows = append(rows, detailRow{cells: []string{styleText.Render(b.Name), styleSubtle.Render(b.Requested+" → ") + styleYellow.Render(b.Minimum)}})
	}
	flush()
	return lines
}

// detailLimits lists the installed packages that keep u below a newer
// version because they allow only older ones, or because u keeps them below
// what it needs.
func (m *App) detailLimits(e *ecoRow, w int) []string {
	var lines []string
	last := ""
	for _, b := range e.Limits {
		// A limit can come from a linked project the row does not list.
		if (len(e.Refs) > 1 || b.Project != e.Refs[0].Project.Manifest) && b.Project != last {
			lines = append(lines, text.Wrap(styleSubtle.Render(m.relativePath(b.Project)), w)...)
			last = b.Project
		}
		limit := b.Name + " " + b.Requested + " allows " + b.Limit
		if b.OwnPin() {
			limit = "pinned to " + b.Requested
		}
		if b.Ceiling != "" {
			limit = e.Offer.Capped + " needs " + b.Name + " " + b.Minimum + ", kept at " + b.Ceiling
		}
		lines = append(lines, detailMarked(styleYellow.Render("!"), styleYellow.Render(limit), w)...)
	}
	return lines
}

// detailAdvisories lists the known vulnerabilities, highest severity
// first, with the version that fixes each, and then the informational
// advisories, such as an unmaintained crate, by kind.
func detailAdvisories(e *ecoRow, w int) []string {
	var vulns, warnings []ecosystem.Advisory
	for _, adv := range e.Advisories {
		if adv.Vulnerability() {
			vulns = append(vulns, adv)
		} else {
			warnings = append(warnings, adv)
		}
	}
	slices.SortStableFunc(vulns, func(a, b ecosystem.Advisory) int { return severityRank(b.Severity) - severityRank(a.Severity) })
	in := ""
	if e.LockBehind && !e.Diverged {
		in = " in " + e.Current // not the version the lockfile has
	} else if a := e.Assessment; a != nil && a.AdvisoryVersion != "" {
		in = " in " + a.AdvisoryVersion // no lockfile has the package
	}
	var severities []string
	counts := map[string]int{}
	for _, adv := range vulns {
		name := severityName(adv.Severity)
		if counts[name] == 0 {
			severities = append(severities, name)
		}
		counts[name]++
	}
	var block, warned []string
	if len(vulns) > 0 {
		var parts []string
		for _, name := range severities {
			if name == "" {
				name = "unrated"
			}
			parts = append(parts, fmt.Sprintf("%d %s", counts[strings.TrimSuffix(name, "unrated")], name))
		}
		head := strings.Join(parts, " ")
		if len(severities) == 1 && severities[0] == "" || style.Width(head+in)+2 > w {
			head = plural(len(vulns), "vulnerability")
		}
		rows := advisoryRows(e, vulns, len(severities) > 1, w)
		block = append(advisoryHead("▲", styleRedBold, head+in, vulns, e, w), rows...)
	}
	if len(warnings) > 0 {
		rows := advisoryRows(e, warnings, true, w)
		warned = append(advisoryHead("!", styleYellowBold, plural(len(warnings), "warning")+in, warnings, e, w), rows...)
	}
	return joinBlocks(block, warned)
}

func advisoryHead(marker string, st style.Style, head string, advisories []ecosystem.Advisory, e *ecoRow, w int) []string {
	head = st.Render(marker + " " + head)
	right := ""
	if slices.ContainsFunc(advisories, func(a ecosystem.Advisory) bool { return advisoryFix(e, a) != "" }) {
		right = styleMuted.Render("fixed in")
	}
	return detailSides(head, right, w)
}

// advisoryTitleWidth is the width from which an advisory's row has room
// for its title.
const advisoryTitleWidth = 52

// advisoryRows is a row per advisory: its ID, linked, and the version that
// fixes it; a wider panel adds what kind it is and its title.
func advisoryRows(e *ecoRow, advisories []ecosystem.Advisory, kinds bool, w int) []string {
	indent := "  "
	if w < 32 {
		indent = ""
	}
	label := func(adv ecosystem.Advisory) string {
		for _, s := range []string{adv.ID, advisoryLabel(adv.URL), adv.Title} {
			if s != "" {
				return s
			}
		}
		return "–"
	}
	kind := func(adv ecosystem.Advisory) (string, style.Style) {
		if !adv.Vulnerability() {
			return adv.Informational, styleYellow
		}
		if name := severityName(adv.Severity); name != "" {
			return name, severityStyle(adv.Severity)
		}
		return "–", styleSubtle
	}
	kindW, idW := 0, 0
	for _, adv := range advisories {
		name, _ := kind(adv)
		kindW = max(kindW, style.Width(name))
		idW = max(idW, style.Width(label(adv)))
	}
	// Vulnerabilities are in the order of their severities, which the
	// heading counts, so a narrow panel can leave the words out. A
	// warning's kind says more than its ID and always stays.
	if !kinds || w < 40 && advisories[0].Vulnerability() {
		kindW = 0
	}
	var out []string
	for _, adv := range advisories {
		fix := ""
		if at := advisoryFix(e, adv); at != "" {
			fix = styleGreen.Render(at)
		} else if adv.Vulnerability() {
			fix = styleMuted.Render("–")
		}
		left := indent
		if kindW > 0 {
			name, st := kind(adv)
			left += st.Render(padRight(name, kindW)) + " "
		}
		room := w - style.Width(left) - style.Width(fix) - 1
		id := styleText.Render(clipStyled(label(adv), max(4, room)))
		linked := hyperlink(adv.URL, id)
		if w < 32 || style.Width(linked) > room {
			linked = hyperlinkBare(adv.URL, id)
		}
		left += linked
		if title := adv.Title; w >= advisoryTitleWidth && title != "" && title != label(adv) {
			left += strings.Repeat(" ", max(0, idW-style.Width(id))+2)
			if room := w - style.Width(left) - style.Width(fix) - 2; room >= 10 {
				left += styleSubtle.Render(clipStyled(text.Strip(title), room))
			}
		}
		out = append(out, detailSides(left, fix, w)...)
	}
	return out
}

// advisoryFix is the lowest version that fixes adv for the row's current
// one: the advisory's own, or for a registry that lists advisories per
// version (NuGet) the lowest version without it.
func advisoryFix(e *ecoRow, adv ecosystem.Advisory) string {
	if adv.Fixed != "" {
		return shortVersion(adv.Fixed)
	}
	for _, ref := range e.Refs {
		if a := ref.Assessment(); a != nil && adv.Vulnerability() && slices.ContainsFunc(a.Advisories, adv.Same) {
			return remediation.FixedInVersions(e.Versioning(), model.CurrentVersion(ref), []ecosystem.Advisory{adv}, a.Versions)
		}
	}
	return ""
}

// severityName is severity as the panel writes it, or "" when the source
// gives none.
func severityName(severity string) string {
	severity = strings.ToLower(severity)
	if severity == "unknown" {
		return ""
	}
	return severity
}

// detailFiles is a row for each file that declares or locks the package:
// its version, what u writes there, and what the lockfile waits for. On All Projects the declarations go by project,
// and projects that share one entry are listed under its file.
func (m *App) detailFiles(row packageRow, w int) []string {
	e := row.eco
	if e.Dep.Role == ecosystem.RoleVendored {
		cells := []string{styleCyan.Render(m.relativePath(e.Dep.VersionOwner)), styleText.Render(e.Dep.Resolved)}
		return detailStack([]detailRow{{cells: trimCells(cells)}}, w)
	}
	targets, lockOnly := m.detailTargets(e)
	moves := m.rowMoves(row)
	waits := func(ref ecoRef) string {
		for _, move := range moves {
			if slices.Contains(move.manifests, ref.project.project.Manifest) {
				return move.version
			}
		}
		return ""
	}
	several := len(e.refs) > 1

	// Declarations of one shared entry are one group: projects that take
	// the version from one file, and the project whose own file that is.
	type group struct {
		refs   []int
		owner  string
		shared bool
	}
	var groups []*group
	index := map[string]*group{}
	var owners []string
	for i, ref := range e.refs {
		dep := ref.project.project.Dependencies[ref.index]
		owner := dep.VersionOwner
		if owner == "" {
			owner = ref.project.project.Manifest
		}
		key := owner + "\x00" + dep.VersionRef + "\x00" + dep.Spec
		g := index[key]
		if g != nil && targets[i] != "" && targets[g.refs[0]] != "" && targets[i] != targets[g.refs[0]] {
			g = nil // two declarations in one file that move apart
		}
		if g == nil {
			g = &group{owner: owner}
			index[key] = g
			groups = append(groups, g)
		} else if targets[g.refs[0]] == "" {
			targets[g.refs[0]], lockOnly[g.refs[0]] = targets[i], lockOnly[i]
		}
		g.refs = append(g.refs, i)
		if owner != ref.project.project.Manifest {
			g.shared = true
			if !slices.Contains(owners, owner) {
				owners = append(owners, owner)
			}
		}
	}
	ownerNames := m.shortPaths(owners)
	// One lockfile with one version has its own row, which says it.
	sameLock := !slices.ContainsFunc(e.refs, func(r ecoRef) bool { return r.project.project.Lockfile != e.refs[0].project.project.Lockfile }) &&
		allRefs(e, func(d ecosystem.Dependency) bool { return d.Resolved == e.Dep.Resolved })
	names := m.detailProjectNames(e)

	var rows []detailRow
	for _, g := range groups {
		i := g.refs[0]
		ref := e.refs[i]
		dep := e.Refs[i].Dependency()
		label := names[i]
		if g.shared {
			label = ownerNames[slices.Index(owners, g.owner)]
		} else if !several {
			label = filepath.Base(ref.project.project.Manifest)
		}
		versions := declaredVersion(dep, e.Versioning(), targets[i], lockOnly[i])
		cells := []string{styleCyan.Render(label), versions}
		if targets[i] != "" && e.RefUpdates != nil {
			if change := ecosystem.UpdateType(e.Versioning(), model.CurrentVersion(e.Refs[i]), targets[i]); change != ecosystem.ChangeUnknown {
				cells = append(cells, styleSubtle.Render(change.String()))
			}
		}
		if several && dep.Kind == "GlobalPackageReference" {
			cells = append(cells, styleMuted.Render("global"))
		}
		if several && (dep.Pinned || dep.Held) && !allRefs(e, func(d ecosystem.Dependency) bool { return d.Pinned || d.Held }) {
			cells = append(cells, styleTextBold.Render("pinned"))
		}
		if several && slices.ContainsFunc(e.Blockers, func(b model.Blocker) bool { return b.Project == ref.project.project.Manifest }) {
			cells = append(cells, styleYellow.Render(strings.TrimSpace(blockersTag)))
		}
		if several {
			if cell := installedCell(e.Refs[i], waits(ref)); cell != "" && !sameLock {
				cells = append(cells, cell)
			}
		}
		if dep.Via != "" && dep.VersionRef != "" && dep.VersionRef != dep.Name {
			cells = append(cells, styleMuted.Render(dep.VersionRef))
		}
		// On All Projects the project names say who shares it.
		if uses := m.sharedUses(dep); uses != "" && (!several || strings.HasSuffix(uses, "uses")) {
			cells = append(cells, styleSubtle.Render(uses))
		}
		r := detailRow{cells: cells}
		if several && g.shared && (len(groups) > 1 || style.Width(strings.Join(names, ", ")) > w) {
			var members []string
			for _, j := range g.refs {
				if !slices.Contains(members, names[j]) {
					members = append(members, names[j])
				}
			}
			r.under = []string{styleSubtle.Render(strings.Join(members, ", "))}
		}
		rows = append(rows, r)
	}
	rows = append(rows, m.detailLockfiles(row, targets, lockOnly, waits)...)
	return detailStack(rows, w)
}

// detailTargets is the version u writes for each of the row's
// declarations, and whether only its lockfile moves.
func (m *App) detailTargets(e *ecoRow) (targets []string, lockOnly []bool) {
	targets, lockOnly = make([]string, len(e.refs)), make([]bool, len(e.refs))
	if e.readOnly() || e.Update == "" && e.PastHold == "" {
		return targets, lockOnly
	}
	up := m.settleDetail(e, "")
	for n, ref := range up.edited {
		i := slices.Index(e.refs, ref)
		if i < 0 {
			continue
		}
		targets[i] = up.versions[n]
		if mover, ok := ref.project.adapter.(ecosystem.LockfileMover); ok {
			lockOnly[i] = mover.MovesLockfileOnly(ref.project.project, ref.index, targets[i])
		}
	}
	return targets, lockOnly
}

// declaredVersion is a declaration's request and what target makes of it:
// "^1.2.0 → ^1.4.0". The request stays when only the lockfile moves.
func declaredVersion(dep ecosystem.Dependency, v ecosystem.Versioning, target string, lockOnly bool) string {
	spec := dep.Spec
	if dep.EffectiveSpec != "" && dep.EffectiveSpec != spec {
		spec = strings.TrimSpace(spec + " " + dep.EffectiveSpec)
	}
	if target == "" || lockOnly {
		return styleText.Render(spec)
	}
	to, ok := v.Rewrite(dep.EffectiveSpec, target)
	if crosses, held := model.HoldCrossing(dep, v, target); crosses {
		to, ok = held, held != ""
	}
	if !ok || to == "" {
		to = target
	}
	return styleSubtle.Render(spec+" → ") + styleText.Render(to)
}

// installedCell is the version a project's lockfile has when it is not
// the one requested: "at 4.0.5", "lock 4.0.5" when the lockfile is behind,
// or the move that waits for r.
func installedCell(ref model.Ref, waits string) string {
	dep := ref.Dependency()
	if ref.Project.Lockfile == "" {
		return ""
	}
	if a := ref.Assessment(); dep.Resolved == "" && a != nil {
		dep.Resolved = a.Resolved
	}
	_, behind := model.LockBehind(dep, ref.Project.Adapter.Versioning())
	switch {
	case waits != "":
		return styleSubtle.Render(dep.Resolved+" → ") + styleYellow.Render(waits+" on r")
	case behind:
		return styleYellow.Render(lockBehindTag + " " + dep.Resolved)
	case dep.Resolved != "" && dep.Resolved != dep.Spec:
		return styleSubtle.Render("at " + dep.Resolved)
	}
	return ""
}

// detailLockfiles is a row for the lockfile of the row's projects, with
// the version in it and the key that updates it, or one row that counts
// several.
func (m *App) detailLockfiles(row packageRow, targets []string, lockOnly []bool, waits func(ecoRef) string) []detailRow {
	e := row.eco
	var locked []*ecoProject
	var lockfiles []string
	stale := false // something for r to do once the manifests are written
	for i, ref := range e.refs {
		p := ref.project
		if p.project.Lockfile == "" {
			continue
		}
		dep := e.Refs[i].Dependency()
		_, behind := model.LockBehind(dep, e.Versioning())
		stale = stale || behind || targets[i] != "" || waits(ref) != ""
		if !slices.Contains(locked, p) {
			locked = append(locked, p)
		}
		if !slices.Contains(lockfiles, p.project.Lockfile) {
			lockfiles = append(lockfiles, p.project.Lockfile)
		}
	}
	if len(lockfiles) == 0 {
		return nil
	}
	then := ""
	if stale {
		then = restoreKey(locked, len(lockfiles))
	}
	if len(lockfiles) > 1 {
		if then == "" {
			return nil
		}
		return []detailRow{{cells: []string{styleCyan.Render(plural(len(lockfiles), "lockfile")), then}}}
	}

	name := styleCyan.Render(filepath.Base(lockfiles[0]))
	if len(e.refs) > 1 && !allRefs(e, func(d ecosystem.Dependency) bool { return d.Resolved == e.Dep.Resolved }) {
		if then == "" {
			return nil // each project's row says what it has
		}
		return []detailRow{{cells: []string{name, then}}}
	}
	ref, dep := e.refs[0], e.Dep
	if a := e.Assessment; dep.Resolved == "" && a != nil {
		dep.Resolved = a.Resolved
	}
	_, behind := model.LockBehind(dep, e.Versioning())
	cells := []string{name}
	switch to := waits(ref); {
	case to != "":
		cells = append(cells, styleSubtle.Render(dep.Resolved+" → ")+styleYellow.Render(to+" on r"))
	case lockOnly[0] && targets[0] != "":
		cells = append(cells, styleSubtle.Render(dep.Resolved+" → ")+styleText.Render(targets[0]), then)
	case dep.Resolved == "":
		cells = append(cells, styleYellow.Render("not installed"), then)
	case behind:
		cells = append(cells, styleYellow.Render(dep.Resolved+" behind"), then)
	default:
		cells = append(cells, styleSubtle.Render(dep.Resolved), then)
	}
	r := detailRow{cells: trimCells(cells)}
	if code := projectCode(e); code != "" && then != "" {
		// The package manager runs the project's own code to resolve.
		r.under = []string{styleYellow.Render("! ") + styleSubtle.Render("runs "+m.relativePath(code))}
	}
	return []detailRow{r}
}

// restoreKey says what updates the lockfiles of projects, n of them, after
// an edit: "then r", "then R" for several, or the tool's own install when
// guget runs none for them.
func restoreKey(projects []*ecoProject, n int) string {
	dotnet := len(projects) > 0 && projects[0].project.Ecosystem == ecosystem.NuGet
	if steps := restoreRefreshes(projects, nil, nil); dotnet || len(steps) > 0 && len(steps) >= n {
		key := "r"
		if n > 1 {
			key = "R"
		}
		return styleSubtle.Render("then ") + styleAccentBold.Render(key)
	}
	var tools []string
	for _, p := range projects {
		if !slices.Contains(tools, p.project.Tool) {
			tools = append(tools, p.project.Tool)
		}
	}
	return styleSubtle.Render("then " + joinAnd(tools) + " install")
}

// projectCode is the first file of the row's projects that their package
// manager loads and runs to update a lockfile, such as .pnpmfile.cjs.
func projectCode(e *ecoRow) string {
	for _, ref := range e.refs {
		if loads := ref.project.project.Loads; len(loads) > 0 {
			return loads[0]
		}
	}
	return ""
}

// detailProjectNames names each declaration's project. Two builds of one
// project (pom.xml and build.gradle), or two folders with the same name,
// are told apart by their manifests.
func (m *App) detailProjectNames(e *ecoRow) []string {
	manifests := make(map[string][]string)
	names := make([]string, len(e.refs))
	for i, ref := range e.refs {
		names[i] = ecoProjectName(ref.project)
		if manifest := ref.project.project.Manifest; !slices.Contains(manifests[names[i]], manifest) {
			manifests[names[i]] = append(manifests[names[i]], manifest)
		}
	}
	for i, ref := range e.refs {
		if len(manifests[names[i]]) > 1 {
			names[i] = m.relativePath(ref.project.project.Manifest)
		}
	}
	return names
}

// sharedUses counts the projects whose version of dep is the same shared
// entry, or the declarations when one project has several: "2 projects".
// Empty when nothing shares it. An imported file's own rows are no use.
func (m *App) sharedUses(dep ecosystem.Dependency) string {
	if dep.VersionOwner == "" {
		return ""
	}
	var projects, uses []string
	for _, p := range m.eco.projects {
		for _, other := range p.project.Dependencies {
			if p.project.Imported || other.VersionOwner != dep.VersionOwner || other.VersionRef != dep.VersionRef || other.Via != dep.Via ||
				dep.VersionRef == "" && !model.SamePackage(p.project.Ecosystem, other.Name, dep.Name) {
				continue
			}
			if !slices.Contains(projects, p.project.Manifest) {
				projects = append(projects, p.project.Manifest)
			}
			// A workspace member and its root may list the same project.
			if use := p.project.Manifest + "\x00" + other.Name + "\x00" + other.Kind; !slices.Contains(uses, use) {
				uses = append(uses, use)
			}
		}
	}
	switch {
	case len(uses) < 2:
		return ""
	case len(uses) > len(projects):
		return plural(len(uses), "use")
	}
	return plural(len(projects), "project")
}

// detailAbout is what the package is: its license and authors, links,
// description, the adapter's notes on the declaration, and the platforms
// of the version u offers.
func detailAbout(mr model.Row, info *ecosystem.PackageInfo, w int) []string {
	var lines []string
	// A merged row of several declarations shows no notes: they would
	// describe only the first.
	if len(mr.Refs) == 1 {
		for _, note := range mr.Dep.Notes {
			lines = append(lines, detailHanging(styleMuted.Render(note.Label)+"  "+styleSubtle.Render(note.Text), w)...)
		}
	}
	if platforms := offeredPlatforms(mr); len(platforms) > 0 {
		lines = append(lines, detailHanging(styleMuted.Render("frameworks")+"  "+styleSubtle.Render(strings.Join(platforms, " ")), w)...)
	}
	if info == nil {
		return lines
	}
	var about []string
	var who []string
	if info.License != "" {
		who = append(who, info.License)
	}
	if len(info.Authors) > 0 {
		who = append(who, strings.Join(info.Authors, ", "))
	}
	if len(who) > 0 {
		about = append(about, text.Wrap(styleSubtle.Render(strings.Join(who, " · ")), w)...)
	}
	about = append(about, detailLinks(*info, w)...)
	if info.Description != "" {
		about = append(about, detailDescription(info.Description, w)...)
	}
	return joinBlocks(lines, about)
}

// maxDescriptionLines is how much of a package's description the panel
// shows: what it is, not its manual.
const maxDescriptionLines = 3

// detailDescription is the first paragraph of a description, cut when it
// is long.
func detailDescription(description string, w int) []string {
	description = strings.TrimSpace(strings.ReplaceAll(description, "\r\n", "\n"))
	description, _, _ = strings.Cut(description, "\n\n")
	lines := text.Wrap(styleSubtle.Render(strings.Join(strings.Fields(description), " ")), w)
	if len(lines) <= maxDescriptionLines {
		return lines
	}
	return cutLines(lines, maxDescriptionLines, w)
}

// cutLines is the first n of lines, the last ending in an ellipsis.
func cutLines(lines []string, n, w int) []string {
	lines = lines[:n]
	last := &lines[n-1]
	*last = truncateStyled(*last, max(1, w-1)) + styleSubtle.Render("…")
	return lines
}

// detailHanging wraps s to w with the lines after the first indented.
func detailHanging(s string, w int) []string {
	lines := text.Wrap(s, max(1, w))
	if len(lines) == 1 || w <= 4 {
		return lines
	}
	rest := detailIndent(strings.Join(lines[1:], " "), 2, w)
	return append(lines[:1], rest...)
}

// linkNames are the hosts people know by a shorter name.
var linkNames = map[string]string{"github.com": "github", "gitlab.com": "gitlab", "bitbucket.org": "bitbucket"}

// detailLinks is the package's repository and homepage by their hosts, on
// one row, or their URLs where the terminal shows no links.
func detailLinks(info ecosystem.PackageInfo, w int) []string {
	urls := []string{info.Repository}
	if info.Homepage != info.Repository {
		urls = append(urls, info.Homepage)
	}
	var links, lines []string
	for i, link := range urls {
		if link == "" {
			continue
		}
		link = logging.RedactURL(link)
		name := ""
		if u, err := url.Parse(strings.TrimPrefix(link, "git+")); err == nil && u.Host != "" {
			name = strings.TrimPrefix(u.Hostname(), "www.")
			if short, ok := linkNames[name]; ok {
				name = short
			}
		}
		if !hyperlinkEnabled || name == "" {
			lines = append(lines, styleSubtle.Render(clipStyled(link, w)))
			continue
		}
		if i == 1 && len(links) == 1 && strings.Contains(text.Strip(links[0]), name) {
			name = "homepage" // on the repository's host
		}
		links = append(links, hyperlink(link, styleSubtle.Render(name)))
	}
	if row := strings.Join(links, "  "); len(links) > 0 && style.Width(row) <= w {
		return append([]string{row}, lines...)
	}
	for _, link := range links {
		lines = append(lines, truncateStyled(link, w))
	}
	return lines
}

// offeredPlatforms are the platforms the offered version supports, when
// the registry says (NuGet's target frameworks).
func offeredPlatforms(mr model.Row) []string {
	if mr.Assessment == nil || mr.Offer.Candidate == "" {
		return nil
	}
	v := mr.Versioning()
	for _, pv := range mr.Assessment.Versions {
		if c, ok := v.Compare(pv.Version, mr.Offer.Candidate); ok && c == 0 && len(pv.Platforms) > 0 {
			return pv.Platforms
		}
	}
	return nil
}

// blockerTarget is the version u writes into the project whose manifest is
// project: its own target in a row whose projects each have one, else the
// row's.
func blockerTarget(e *ecoRow, project string) string {
	for i, ref := range e.Refs {
		if ref.Project.Manifest == project {
			if target := e.RefUpdate(i); target != "" {
				return target
			}
		}
	}
	return e.Update
}

// ecoKeyPins are the pins u, or v with the version picked, moves on e,
// which it asks about first. It reads no file and asks no registry.
func (m *App) ecoKeyPins(e *ecoRow, picked string) []pinnedDecl {
	up := m.settleDetail(e, picked)
	var pins []pinnedDecl
	for _, ref := range up.asks {
		if slices.Contains(up.with, ref) || slices.Contains(up.along, ref) {
			continue
		}
		dep := ref.project.project.Dependencies[ref.index]
		pins = append(pins, pinnedDecl{project: ecoProjectName(ref.project), spec: dep.EffectiveSpec, held: !dep.Pinned})
	}
	return pins
}

// shortPaths names each path by its base name or, when two share one, by
// its path relative to the workspace.
func (m *App) shortPaths(paths []string) []string {
	bases := map[string]int{}
	for _, path := range paths {
		bases[filepath.Base(path)]++
	}
	names := make([]string, len(paths))
	for i, path := range paths {
		names[i] = filepath.Base(path)
		if bases[names[i]] > 1 {
			names[i] = m.relativePath(path)
		}
	}
	return names
}

func severityStyle(severity string) style.Style {
	switch strings.ToLower(severity) {
	case "critical", "high":
		return styleRed
	case "moderate", "medium":
		return styleYellow
	}
	return styleSubtle
}

// refreshHint tells how to bring p's lockfile up to date: r when guget can
// run the package manager's restore, or the tool's own install.
func refreshHint(p *ecoProject) string {
	if steps := restoreRefreshes([]*ecoProject{p}, nil, nil); len(steps) == 1 {
		return "r runs " + steps[0].String()
	}
	return "run " + p.project.Tool + " install"
}

func (m *App) relativePath(path string) string {
	if rel, err := filepath.Rel(m.projectDir, path); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	return path
}
