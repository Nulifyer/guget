package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/model"
	style "github.com/nulifyer/guget/internal/ui/style"
	text "github.com/nulifyer/guget/internal/ui/text"
)

func (m *App) renderEcoDetail(row packageRow) string {
	e := row.eco
	dep := e.Dep
	p := e.project()
	w := max(10, m.detail.vp.Width()-2)
	var s strings.Builder

	s.WriteString(hyperlink(p.adapter.PackageURL(dep), styleAccentBold.Render(dep.Name)) + "\n")
	s.WriteString(styleSubtle.Render(m.ecoDetailWhere(e, w)) + "\n\n")
	s.WriteString(m.renderUpdateNotes(e, w))
	// A merged row whose projects each get their own target lists them
	// first, with each target after →, so they show on a short panel.
	targetsFirst := len(e.refs) > 1 && e.RefUpdates != nil
	if targetsFirst {
		s.WriteString(m.renderEcoDeclarations(e))
	}

	// What the registry says about the package, fetched once in the
	// background, as NuGet's detail shows its description.
	var info *ecosystem.PackageInfo
	if dep.Role != ecosystem.RoleVendored {
		m.ensureEcoPackage(p, dep)
		info = m.ecoPackageInfo(row)
	}
	if info != nil && info.Description != "" {
		s.WriteString(styleSubtle.Render(wordWrap(info.Description, w)) + "\n\n")
	}
	if info != nil {
		s.WriteString(renderEcoPackageInfo(*info, w))
	}
	if info != nil && info.Deprecated != "" && (e.Assessment == nil || e.Assessment.Deprecated == "") {
		s.WriteString(styleYellow.Render("Package deprecated") + "\n")
		s.WriteString(styleSubtle.Render(wordWrap(info.Deprecated, w)) + "\n\n")
	}

	if row.loading {
		s.WriteString(m.ctx.Spinner.View() + " " + styleAccent.Render("Loading package data...") + "\n\n")
	}
	if row.err != nil {
		// The status row's words, not the Go error chain; the log has
		// that.
		problem := sentence(sourceProblem(rowLookupHost(row), logging.RedactCredentials(row.err.Error())))
		s.WriteString(styleRed.Render("Lookup failed") + "\n")
		s.WriteString(styleSubtle.Render(wordWrap(problem+" Ctrl+R retries; l shows the log.", w)) + "\n\n")
	}
	if e.Unchecked != "" {
		s.WriteString(styleMuted.Render("Not checked") + "\n")
		s.WriteString(styleSubtle.Render(wordWrap(e.Unchecked, w)) + "\n\n")
	}
	if e.Unlisted != "" {
		s.WriteString(styleYellow.Render("Not listed") + "\n")
		s.WriteString(styleSubtle.Render(wordWrap(e.Unlisted+" is not listed by any source, and every version listed is older, so Guget cannot say whether it is current. Check the version for a typo, or a source it comes from that is not configured.", w)) + "\n\n")
	}
	if reason := m.queuedReason(row); reason != "" {
		s.WriteString(styleAccent.Render("Queued") + "\n")
		s.WriteString(styleSubtle.Render(wordWrap(reason, w)) + "\n\n")
	}
	if notice := m.pendingMoveNotice(row); notice != "" {
		s.WriteString(styleYellow.Render("Lockfile behind: waits for r") + "\n")
		s.WriteString(styleSubtle.Render(wordWrap(notice, w)) + "\n\n")
	} else if notice := m.lockBehindNotice(e); notice != "" {
		s.WriteString(styleYellow.Render("Lockfile behind") + "\n")
		s.WriteString(styleSubtle.Render(wordWrap(notice, w)) + "\n\n")
	}
	if e.readOnly() {
		s.WriteString(styleYellow.Render("Read-only") + "\n")
		s.WriteString(styleSubtle.Render(wordWrap(sentence(dep.Edit.Reason), w)) + "\n\n")
		if offer := adoptOffer(row); offer != "" {
			s.WriteString(styleMuted.Render("Adding it to the manifest") + "\n")
			s.WriteString(styleSubtle.Render(wordWrap(offer, w)) + "\n\n")
		}
	}
	if a := e.Assessment; a != nil && len(a.Advisories) > 0 {
		in := ""
		if e.LockBehind {
			in = " in " + e.Current // the version the assessment describes
		} else if dep.Resolved != "" {
			in = " in " + dep.Resolved
		}
		// Informational advisories, such as an unmaintained crate, are
		// listed apart as warnings, as cargo audit does, labelled by kind.
		var vulns, warnings []ecosystem.Advisory
		warningCol := 0
		for _, adv := range a.Advisories {
			if adv.Vulnerability() {
				vulns = append(vulns, adv)
			} else {
				warnings = append(warnings, adv)
				warningCol = max(warningCol, len(adv.Informational))
			}
		}
		if len(vulns) > 0 {
			s.WriteString(styleRedBold.Render("Vulnerabilities"+in) + "\n")
			for _, adv := range vulns {
				s.WriteString(renderEcoAdvisory(adv, w, 8))
			}
			s.WriteString("\n")
		}
		if len(warnings) > 0 {
			s.WriteString(styleYellowBold.Render("Warnings"+in) + "\n")
			for _, adv := range warnings {
				s.WriteString(renderEcoAdvisory(adv, w, warningCol))
			}
			s.WriteString("\n")
		}
	}
	if a := e.Assessment; a != nil && a.AdvisoryErr != "" && len(a.Advisories) == 0 {
		heading := styleYellow // a failure: retrying may help
		if ecosystem.Deliberate(a.AdvisoryErr) {
			heading = styleMuted // left out on purpose, such as a private package
		}
		s.WriteString(heading.Render("Vulnerabilities not checked") + "\n")
		s.WriteString(styleSubtle.Render(wordWrap(sentence(logging.RedactCredentials(a.AdvisoryErr)), w)) + "\n\n")
	}
	if a := e.Assessment; a != nil && a.Successor != "" {
		s.WriteString(stylePurple.Render("New major version") + "\n")
		s.WriteString(styleSubtle.Render(wordWrap(a.Successor+" is published under a new module path. Moving to it means changing imports, so Guget leaves it to you.", w)) + "\n\n")
	}
	if a := e.Assessment; a != nil && a.Deprecated != "" {
		s.WriteString(styleYellow.Render("Deprecated") + "\n")
		s.WriteString(styleSubtle.Render(wordWrap(a.Deprecated, w)) + "\n\n")
	}
	if !e.readOnly() {
		s.WriteString(renderDetailNotOffered(e.Row, w))
	}
	vendored := dep.Role == ecosystem.RoleVendored
	// A merged row whose projects are at different versions lists each
	// declaration under Project versions instead of the first one's here.
	describeFirst := !(len(e.refs) > 1 && e.Diverged)
	if describeFirst && dep.Via != "" && dep.VersionOwner != "" && !vendored {
		s.WriteString(styleMuted.Render("Defined in") + "\n")
		owner := m.relativePath(dep.VersionOwner)
		if dep.VersionRef != "" {
			owner += styleSubtle.Render(" · ") + styleCyan.Render(dep.VersionRef)
		}
		s.WriteString(styleCyan.Render(owner) + "\n")
		if shared := m.sharedVersionCount(dep); shared > 1 {
			s.WriteString(styleSubtle.Render(wordWrap(fmt.Sprintf("Shared by %d declarations; an update changes them all.", shared), w)) + "\n")
		}
		s.WriteString("\n")
	}
	if describeFirst {
		s.WriteString(renderDetailNotes(e.Row, w))
	}
	switch {
	case !describeFirst:
	case vendored:
		s.WriteString(styleMuted.Render("Found in") + "\n")
		s.WriteString(styleSubtle.Render(m.relativePath(dep.VersionOwner)) + "\n\n")
	case dep.Spec != "":
		s.WriteString(styleMuted.Render("Requested") + "\n")
		requested := dep.Spec
		if dep.EffectiveSpec != "" && dep.EffectiveSpec != dep.Spec {
			requested += " → " + dep.EffectiveSpec
		}
		s.WriteString(styleText.Render(requested) + "\n\n")
	}
	switch {
	case !describeFirst:
	case dep.Resolved != "" && (p.project.Lockfile != "" || vendored):
		// Without a lockfile nothing is installed at a known version; the
		// Requested block above is the whole story.
		s.WriteString(styleMuted.Render("Installed") + "\n")
		line := styleText.Render(dep.Resolved)
		if p.project.Lockfile != "" && !vendored {
			line += "  " + styleSubtle.Render(filepath.Base(p.project.Lockfile))
		}
		s.WriteString(line + "\n\n")
	case p.project.Lockfile != "":
		s.WriteString(styleMuted.Render("Installed") + "\n")
		s.WriteString(styleSubtle.Render("not in "+filepath.Base(p.project.Lockfile)) + "\n\n")
	}
	if len(e.refs) > 1 && !targetsFirst {
		s.WriteString(m.renderEcoDeclarations(e))
	}
	if dep.Edit.Supported && !e.readOnly() {
		s.WriteString(styleMuted.Render("Updating") + "\n")
		s.WriteString(styleSubtle.Render(wordWrap(m.ecoUpdateExplanation(e, p, dep), w)) + "\n\n")
	}
	s.WriteString(renderDetailAvailable(e.Row))
	s.WriteString(renderDetailPlatforms(e.Row))
	if model.FromRegistry(dep) && dep.Role != ecosystem.RoleVendored {
		source := dep.Source
		if a := e.Assessment; a != nil && a.Source != "" {
			source = a.Source
		}
		if source != "" {
			s.WriteString(styleMuted.Render("Source") + "\n")
			s.WriteString(styleSubtle.Render(logging.RedactURL(source)) + "\n")
		}
	}
	return s.String()
}

// lockBehindNotice says which lockfiles of the row's declarations still
// have an older version than the manifest requests, what is installed until
// they are updated, and how to update them. The row's status is that of
// the requested version. Empty when no lockfile is behind.
func (m *App) lockBehindNotice(e *ecoRow) string {
	if !e.LockBehind {
		return ""
	}
	type behind struct {
		project             *ecoProject
		resolved, requested string
	}
	var all []behind
	for i, ref := range e.refs {
		p := ref.project
		dep := p.project.Dependencies[ref.index]
		if a := e.Refs[i].Assessment(); dep.Resolved == "" && a != nil {
			dep.Resolved = a.Resolved
		}
		if p.project.Lockfile == "" {
			continue
		}
		if _, ok := model.LockBehind(dep, p.adapter.Versioning()); ok {
			all = append(all, behind{p, dep.Resolved, dep.EffectiveSpec})
		}
	}
	if len(all) == 0 {
		return ""
	}
	var notice string
	if len(all) == 1 {
		b := all[0]
		lockfile := filepath.Base(b.project.project.Lockfile)
		if len(e.refs) > 1 {
			lockfile = ecoProjectName(b.project) + "'s " + lockfile // which of the row's projects
		}
		notice = fmt.Sprintf("%s still has %s, older than the requested %s. %s", lockfile, b.resolved, b.requested, lockfileUpdateHint(b.project))
		if n := model.VulnerabilityCount(e.InstalledAdvisories); n > 0 {
			notice += fmt.Sprintf(" Installed %s has %s until the lockfile is updated.", b.resolved, plural(n, "known vulnerability"))
		}
		return notice
	}
	var projects []*ecoProject
	var lockfiles []string
	var lines []string
	for _, b := range all {
		projects = append(projects, b.project)
		if !slices.Contains(lockfiles, b.project.project.Lockfile) {
			lockfiles = append(lockfiles, b.project.project.Lockfile)
		}
		lines = append(lines, fmt.Sprintf("%s's %s still has %s, older than the requested %s.", ecoProjectName(b.project), filepath.Base(b.project.project.Lockfile), b.resolved, b.requested))
	}
	if len(lines) <= 3 {
		notice = strings.Join(lines, " ")
	} else {
		notice = fmt.Sprintf("%s still have older versions than their manifests request.", plural(len(lockfiles), "lockfile"))
	}
	notice += " " + sentence(lockfilesHint(projects, len(lockfiles)))
	if n := model.VulnerabilityCount(e.InstalledAdvisories); n > 0 {
		notice += fmt.Sprintf(" The installed versions have %s until the lockfiles are updated.", plural(n, "known vulnerability"))
	}
	return notice
}

// ecoDetailWhere is the line under the package name: the ecosystem, the
// projects that declare the package, their tool, and the kind of
// declaration. A merged row names every project when the names fit on one
// line of width w, and counts them otherwise; tools and kinds that differ
// between its declarations are all listed.
func (m *App) ecoDetailWhere(e *ecoRow, w int) string {
	p := e.project()
	ecosystemName := m.ecosystemName(p.project.Ecosystem)
	var projects, tools, kinds []string
	add := func(list *[]string, value string) {
		if value != "" && !slices.Contains(*list, value) {
			*list = append(*list, value)
		}
	}
	for i, ref := range e.refs {
		add(&projects, ecoProjectName(ref.project))
		if tool := ref.project.project.Tool; tool != "none" && !strings.EqualFold(tool, string(ref.project.project.Ecosystem)) && !strings.EqualFold(tool, ecosystemName) {
			add(&tools, tool)
		}
		add(&kinds, e.Refs[i].Dependency().Kind)
	}
	where := []string{ecosystemName}
	if named := strings.Join(projects, ", "); len(projects) == 1 || text.StringWidth(named) <= w {
		where = append(where, named)
	} else {
		where = append(where, fmt.Sprintf("%d projects", len(projects)))
	}
	if len(tools) > 0 {
		where = append(where, strings.Join(tools, ", "))
	}
	if len(kinds) > 0 {
		where = append(where, strings.Join(kinds, ", "))
	}
	return strings.Join(where, " · ")
}

// renderUpdateNotes says what an update of the row meets first: a pin u
// asks before moving, an installed version the projects cannot use, and
// the packages the update waits for (the [deps] tag).
func (m *App) renderUpdateNotes(e *ecoRow, w int) string {
	var s strings.Builder
	if len(e.Unusable) > 0 {
		// The row can still read as up to date; say what restore will meet.
		var installs []string
		for _, u := range e.Unusable {
			reason := notUsableReason(e.Row, u.Version)
			if u.Reason != "" {
				reason = u.Reason
			}
			if len(e.refs) > 1 && u.Project != "" {
				reason = strings.TrimSuffix(reason, ".") + " (" + filepath.Base(u.Project) + ")."
			}
			installs = append(installs, reason)
		}
		s.WriteString(styleYellow.Render("Installed version not usable") + "\n")
		s.WriteString(detailText(strings.Join(installs, " ")+" v marks the versions that do.", w) + "\n\n")
	}
	if len(e.InstalledWarnings) > 0 {
		// The package manager installs it with a warning; the row keeps
		// its status, and u passes such versions over.
		var warnings []string
		for _, u := range e.InstalledWarnings {
			reason := u.Reason
			if reason == "" {
				reason = notUsableReason(e.Row, u.Version)
			}
			if len(e.refs) > 1 && u.Project != "" {
				reason = strings.TrimSuffix(reason, ".") + " (" + filepath.Base(u.Project) + ")."
			}
			warnings = append(warnings, reason)
		}
		installs := "The package manager installs it anyway, with a warning."
		if tool := e.project().project.Tool; tool != "" {
			installs = tool + " installs it anyway, with a warning."
		}
		s.WriteString(styleYellow.Render("Installed with a warning") + "\n")
		s.WriteString(detailText(strings.Join(warnings, " ")+" "+installs, w) + "\n\n")
	}
	if len(e.Blockers) > 0 {
		s.WriteString(styleYellowBold.Render("Update requirements") + "\n")
		// Each project's requirements are those of its own target.
		last, lastTarget := "", ""
		fixable, capped := false, false
		for _, b := range e.Blockers {
			if b.Project != last {
				if target := blockerTarget(e, b.Project); target != lastTarget {
					s.WriteString(styleText.Render("For "+target+":") + "\n")
					lastTarget = target
				}
				s.WriteString(styleSubtle.Render(m.relativePath(b.Project)) + "\n")
				last = b.Project
			}
			if b.Minimum == "" && b.Limit != "" {
				s.WriteString(styleYellow.Render("  "+b.Name+" "+b.Requested+" allows "+b.Limit+" only") + "\n")
				capped = true
				continue
			}
			s.WriteString(styleYellow.Render("  "+b.Name+" "+b.Minimum) + "\n")
			s.WriteString(styleMuted.Render("  requested "+b.Requested) + "\n")
			fixable = true
		}
		if fixable {
			s.WriteString(detailText("Update these dependencies first, then press u again.", w) + "\n")
		}
		if capped {
			s.WriteString(detailText("No newer version of that package allows more yet.", w) + "\n")
		}
		s.WriteString(styleMuted.Render("v/a can override this check; restore and test afterward.") + "\n\n")
	}
	if len(e.Limits) > 0 {
		s.WriteString(styleYellowBold.Render("Update limit") + "\n")
		last := ""
		for _, b := range e.Limits {
			if b.Project != last {
				s.WriteString(styleSubtle.Render(m.relativePath(b.Project)) + "\n")
				last = b.Project
			}
			s.WriteString(styleYellow.Render("  "+b.Name+" "+b.Requested+" allows "+b.Limit+" only") + "\n")
		}
		stops := "No newer version of that package allows more yet, so u stays where it is."
		if e.Update != "" {
			stops = "No newer version of that package allows more yet, so u stops at " + e.Update + "."
		}
		s.WriteString(detailText(stops, w) + "\n")
		s.WriteString(styleMuted.Render("v/a can go past it; restore and test afterward.") + "\n\n")
	}
	return s.String()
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

// renderDetailPlatforms lists the platforms the offered version supports,
// when the registry says (NuGet's target frameworks).
func renderDetailPlatforms(mr model.Row) string {
	if mr.Assessment == nil || mr.Offer.Candidate == "" {
		return ""
	}
	v := mr.Versioning()
	for _, pv := range mr.Assessment.Versions {
		if c, ok := v.Compare(pv.Version, mr.Offer.Candidate); !ok || c != 0 || len(pv.Platforms) == 0 {
			continue
		}
		var s strings.Builder
		s.WriteString(styleMuted.Render("Frameworks") + "\n")
		for _, platform := range pv.Platforms {
			s.WriteString(styleSubtle.Render("  "+platform) + "\n")
		}
		return s.String() + "\n"
	}
	return ""
}

// renderEcoDeclarations lists the declarations of a row merged from several
// projects. Two builds of one project (pom.xml and build.gradle), or two
// folders with the same name, are told apart by their manifests.
func (m *App) renderEcoDeclarations(e *ecoRow) string {
	counts := make(map[string]int)
	for _, ref := range e.refs {
		counts[ecoProjectName(ref.project)]++
	}
	names := make([]string, len(e.refs))
	for i, ref := range e.refs {
		names[i] = ecoProjectName(ref.project)
		if counts[names[i]] > 1 {
			names[i] = m.relativePath(ref.project.project.Manifest)
		}
	}
	return m.renderDeclarations(e.Row, names, func(ref model.Ref) string {
		for _, b := range e.Blockers {
			if b.Project == ref.Project.Manifest {
				return styleYellow.Render(blockersTag)
			}
		}
		return ""
	})
}

// renderEcoAdvisory is one advisory in the detail: severity and ID, then
// the title and the fixing version on lines of their own, indented under
// the ID. An informational advisory shows its kind, such as unmaintained, in
// place of the severity; col is the width of that first column. A narrow
// panel puts the severity on its own line too, so nothing wraps back to the
// left edge.
func renderEcoAdvisory(adv ecosystem.Advisory, width, col int) string {
	severity := strings.ToLower(adv.Severity)
	if severity == "" || severity == "unknown" {
		severity = "–"
	}
	sevStyle := severityStyle(adv.Severity)
	if !adv.Vulnerability() {
		severity, sevStyle = adv.Informational, styleYellow
	}
	id := adv.ID
	if id == "" {
		id = advisoryLabel(adv.URL)
	}
	if id == "" {
		id = adv.Title
	}
	indent := strings.Repeat(" ", 2+col+1) // under the ID
	var out strings.Builder
	if width < 32 {
		indent = "    "
		out.WriteString("  " + sevStyle.Render(severity) + "\n")
		out.WriteString(indent + hyperlink(adv.URL, styleText.Render(truncate(id, max(4, width-len(indent))))) + "\n")
	} else {
		out.WriteString("  " + sevStyle.Render(padRight(severity, col)) + " " + hyperlink(adv.URL, styleText.Render(truncate(id, max(4, width-len(indent))))) + "\n")
	}
	room := max(10, width-len(indent))
	if adv.Title != "" && adv.Title != id {
		for _, l := range strings.Split(wordWrap(adv.Title, room), "\n") {
			out.WriteString(indent + styleSubtle.Render(l) + "\n")
		}
	}
	if adv.Fixed != "" {
		fixed := wordWrap("fixed in "+shortVersion(adv.Fixed), room)
		for i, l := range strings.Split(fixed, "\n") {
			if i == 0 && strings.HasPrefix(l, "fixed in ") {
				out.WriteString(indent + styleSubtle.Render("fixed in ") + styleGreen.Render(strings.TrimPrefix(l, "fixed in ")) + "\n")
				continue
			}
			out.WriteString(indent + styleGreen.Render(l) + "\n")
		}
	}
	return out.String()
}

// sharedVersionCount counts the declarations whose version is the same
// shared entry as dep's.
func (m *App) sharedVersionCount(dep ecosystem.Dependency) int {
	if dep.VersionRef == "" {
		return 0
	}
	count := 0
	seen := make(map[string]bool)
	for _, p := range m.eco.projects {
		for _, other := range p.project.Dependencies {
			if other.VersionOwner != dep.VersionOwner || other.VersionRef != dep.VersionRef || other.Via != dep.Via {
				continue
			}
			// A workspace member and its root may list the same project.
			key := p.project.Manifest + "\x00" + other.Name + "\x00" + other.Kind
			if !seen[key] {
				seen[key] = true
				count++
			}
		}
	}
	return count
}

// ecoUpdateExplanation says what u and a write, into which file, and what
// r then runs to update the lockfile. An update the package manager makes in the
// lockfile alone (npm update or cargo update inside the declared range)
// names the lockfile and says the manifest keeps its range.
func (m *App) ecoUpdateExplanation(e *ecoRow, p *ecoProject, dep ecosystem.Dependency) string {
	owner := filepath.Base(dep.VersionOwner)
	if owner == "." || owner == "" {
		owner = filepath.Base(p.project.Manifest)
	}
	type keyWrite struct {
		keys, version string
		stable        bool
	}
	var keyWrites []keyWrite
	// u past a hold, when nothing newer is inside it, asks first.
	uTarget := e.Update
	if uTarget == "" {
		uTarget = e.PastHold
	}
	if uTarget != "" {
		keys := "u"
		if p.updateTarget == UpdateTargetStable || uTarget == e.Stable {
			keys = "u or a" // both go to the same version
		}
		keyWrites = append(keyWrites, keyWrite{keys, uTarget, false})
	}
	// a's version is not offered when the projects' platforms cannot use
	// it: v shows the versions they can.
	unusable := e.StableUnusable() && e.Stable != uTarget
	if e.Stable != "" && e.Stable != uTarget && !unusable {
		keyWrites = append(keyWrites, keyWrite{"a", e.Stable, true})
	}
	var moves, writes []string
	var moved []string              // the lockfiles the first lockfile-only key moves
	rewriteStable := e.Update == "" // the key whose files the rewrite names
	rewriting := false
	for _, k := range keyWrites {
		plan := m.ecoUpdateFiles(e, k.stable)
		if plan.lockfileOnly {
			if moved == nil {
				moved = plan.lockfiles
			}
			moves = append(moves, k.keys+" to move "+lockfileNames(moved)+" to "+k.version+" with the next r")
			continue
		}
		// Each declaration the key moves, at its own version: the
		// projects of a merged row can ask for different versions.
		if len(plan.rewrites) > 0 {
			writes = append(writes, k.keys+" to rewrite "+rewriteWords(plan.rewrites))
			if !rewriting {
				rewriting, rewriteStable = true, k.stable
			}
		}
	}
	var text string
	if len(moves) > 0 {
		stays := owner + " stays " + dep.EffectiveSpec
		if len(e.refs) > 1 {
			stays = "the manifests stay as they are"
		}
		text = "Press " + strings.Join(moves, ", or ") + "; " + stays + "." + m.projectCodeNote(e)
		if len(writes) == 0 {
			return text
		}
		text += " "
	}
	// The files the first key that rewrites would edit: every project's on
	// All Projects, so the text never says one file when two change.
	plan := m.ecoUpdateFiles(e, rewriteStable)
	files, pins := plan.files, plan.pins
	if len(files) == 0 {
		files = []string{owner}
	}
	// The edit changes manifests only; the lockfile follows when r
	// restores (lockfileFollowUp).
	// "Press" before a key, so a lone letter does not read as a word.
	switch {
	case len(writes) > 0 && len(files) == 1:
		text += "Press " + strings.Join(writes, ", or ") + ". Only " + files[0] + " changes."
	case len(writes) > 0:
		text += "Press " + strings.Join(writes, ", or ") + " in " + plural(len(files), "file") + ": " + strings.Join(files, ", ") + "."
	case unusable && len(files) == 1:
		text += "v shows the versions " + e.usersWord() + " can use. Only " + files[0] + " changes."
	case unusable:
		text += "v shows the versions " + e.usersWord() + " can use, and edits " + plural(len(files), "file") + ": " + strings.Join(files, ", ") + "."
	case len(files) > 1:
		text += "The u and a keys edit " + plural(len(files), "file") + ": " + strings.Join(files, ", ") + "."
	default:
		text += "The u and a keys edit " + owner + " only."
	}
	if len(pins) > 0 {
		what := "it moves the exact pin " + pins[0].spec
		switch {
		case len(pins) > 1 && pins[0].held:
			what = "it moves " + plural(len(pins), "pin")
		case len(pins) > 1:
			what = "it moves " + plural(len(pins), "exact pin")
		case pins[0].held:
			what = e.Name + " is pinned at " + pins[0].spec
		}
		if pins[0].project != "" && len(pins) == 1 {
			what += " in " + pins[0].project
		}
		text += " The key asks first, with Cancel focused, because " + what + "."
	}
	if follow := lockfileFollowUp(e); follow != "" {
		text += follow + m.projectCodeNote(e)
	}
	return text
}

// projectCodeNote says which files of the row's projects their package
// manager loads and runs to update a lockfile: " pnpm runs the project's
// .pnpmfile.cjs to do it.", or "" when there are none. The tool needs them
// to resolve, so guget cannot leave them out.
func (m *App) projectCodeNote(e *ecoRow) string {
	var files []string
	tool := ""
	for _, ref := range e.refs {
		for _, path := range ref.project.project.Loads {
			if name := m.relativePath(path); !slices.Contains(files, name) {
				files = append(files, name)
			}
		}
		if len(ref.project.project.Loads) > 0 && tool == "" {
			tool = ref.project.project.Tool
		}
	}
	if len(files) == 0 {
		return ""
	}
	return " " + tool + " runs the project's " + joinAnd(files) + " to do it."
}

// lockfileFollowUp says how the lockfiles of a row's projects come along
// after u or a rewrites their manifests: " Then r runs npm install to
// update package-lock.json." for one, how the lockfiles are updated for
// several, and nothing when no project has one.
func lockfileFollowUp(e *ecoRow) string {
	var locked []*ecoProject
	var lockfiles []string
	for _, ref := range e.refs {
		p := ref.project
		if p.project.Lockfile == "" || slices.Contains(locked, p) {
			continue
		}
		locked = append(locked, p)
		if !slices.Contains(lockfiles, p.project.Lockfile) {
			lockfiles = append(lockfiles, p.project.Lockfile)
		}
	}
	switch {
	case len(lockfiles) == 0:
		return ""
	case len(lockfiles) == 1:
		return " Then " + refreshHint(locked[0]) + " to update " + filepath.Base(lockfiles[0]) + "."
	}
	return " Then " + lockfilesHint(locked, len(lockfiles)) + "."
}

// lockfilesHint says how the lockfiles of projects (n of them) are brought
// up to date: R when guget runs a command for each, the tools' own install
// otherwise.
func lockfilesHint(projects []*ecoProject, n int) string {
	if steps := restoreRefreshes(projects, nil, nil); len(steps) > 0 && len(steps) >= n {
		return "R updates the " + plural(n, "lockfile")
	}
	var tools []string
	for _, p := range projects {
		if !slices.Contains(tools, p.project.Tool) {
			tools = append(tools, p.project.Tool)
		}
	}
	return "run " + joinAnd(tools) + " install to update the " + plural(n, "lockfile")
}

// lockfileNames is one lockfile's name, or how many there are.
func lockfileNames(lockfiles []string) string {
	if len(lockfiles) == 1 {
		return lockfiles[0]
	}
	return plural(len(lockfiles), "lockfile")
}

// ecoKeyPlan is what u or a on a row would change.
type ecoKeyPlan struct {
	// files are the manifests the key edits, each once, by base name or,
	// when two share one, by path.
	files []string
	// pins are the exact pins the key asks before moving.
	pins []pinnedDecl
	// lockfileOnly is true when every declaration the key moves moves in
	// its lockfile alone; lockfiles name those lockfiles.
	lockfileOnly bool
	lockfiles    []string
	// rewrites are the requests the key rewrites, each distinct one once.
	rewrites []specRewrite
}

// specRewrite is one request a key rewrites: from, the spec as written,
// to the spec it becomes.
type specRewrite struct{ from, to string }

// rewriteWords says which requests a key rewrites: "^4.0.0 to ^4.13.23"
// for one, the requests and their common new spec for a few, and how many
// when there are more.
func rewriteWords(rewrites []specRewrite) string {
	if len(rewrites) == 1 {
		return rewrites[0].from + " to " + rewrites[0].to
	}
	sameTo := true
	froms := make([]string, len(rewrites))
	for i, r := range rewrites {
		froms[i] = r.from
		sameTo = sameTo && r.to == rewrites[0].to
	}
	switch {
	case sameTo && len(rewrites) <= 3:
		return joinAnd(froms) + " to " + rewrites[0].to
	case sameTo:
		return fmt.Sprintf("%d requests to %s", len(rewrites), rewrites[0].to)
	case len(rewrites) == 2:
		return rewrites[0].from + " to " + rewrites[0].to + " and " + rewrites[1].from + " to " + rewrites[1].to
	}
	return fmt.Sprintf("%d requests", len(rewrites))
}

// ecoUpdateFiles is what u (useStable false) or a on e would change. It
// reads no file and asks no registry: the adapters answer whether a move
// is lockfile-only from what they loaded and assessed.
func (m *App) ecoUpdateFiles(e *ecoRow, useStable bool) ecoKeyPlan {
	up := chooseEcoUpdate(e.refs, model.UpdateOptions{}, ecoKeyPick(useStable, !useStable && e.Update == "" && e.PastHold != ""))
	var plan ecoKeyPlan
	var paths, locks []string
	seen := map[string]bool{}
	plan.lockfileOnly = len(up.edited) > 0
	for i, ref := range up.edited {
		dep := ref.project.project.Dependencies[ref.index]
		path := dep.VersionOwner
		if path == "" {
			path = ref.project.project.Manifest
		}
		if !seen[path] {
			seen[path] = true
			paths = append(paths, path)
		}
		if crosses, _ := model.HoldCrossing(dep, ref.project.adapter.Versioning(), up.versions[i]); dep.Pinned || crosses {
			plan.pins = append(plan.pins, pinnedDecl{project: ecoProjectName(ref.project), spec: dep.EffectiveSpec, held: !dep.Pinned})
		}
		if spec, ok := ref.project.adapter.Versioning().Rewrite(dep.EffectiveSpec, up.versions[i]); ok && spec != dep.EffectiveSpec {
			if r := (specRewrite{dep.EffectiveSpec, spec}); !slices.Contains(plan.rewrites, r) {
				plan.rewrites = append(plan.rewrites, r)
			}
		}
		mover, ok := ref.project.adapter.(ecosystem.LockfileMover)
		if ok && mover.MovesLockfileOnly(ref.project.project, ref.index, up.versions[i]) {
			if lock := ref.project.project.Lockfile; !slices.Contains(locks, lock) {
				locks = append(locks, lock)
			}
		} else {
			plan.lockfileOnly = false
		}
	}
	if len(plan.pins) == 1 && m.selectedEco() != nil {
		plan.pins[0].project = ""
	}
	plan.files = m.shortPaths(paths)
	if plan.lockfileOnly {
		plan.lockfiles = m.shortPaths(locks)
	}
	return plan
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

// sentence capitalizes reason and ends it with a period.
func sentence(reason string) string {
	if reason == "" {
		return ""
	}
	reason = strings.ToUpper(reason[:1]) + reason[1:]
	if !strings.HasSuffix(reason, ".") {
		reason += "."
	}
	return reason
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

// lockfileUpdateHint is a sentence saying how to bring p's lockfile up to
// date.
func lockfileUpdateHint(p *ecoProject) string {
	if steps := restoreRefreshes([]*ecoProject{p}, nil, nil); len(steps) == 1 {
		return "Press r to run " + steps[0].String() + "."
	}
	return "Run " + p.project.Tool + " install to update it."
}

func (m *App) relativePath(path string) string {
	if rel, err := filepath.Rel(m.projectDir, path); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	return path
}

// renderEcoPackageInfo is the authors, license, and links a registry gives
// for a package.
func renderEcoPackageInfo(info ecosystem.PackageInfo, w int) string {
	var s strings.Builder
	if len(info.Authors) > 0 {
		s.WriteString(styleMuted.Render("Authors") + "\n")
		s.WriteString(styleText.Render(wordWrap(strings.Join(info.Authors, ", "), w)) + "\n\n")
	}
	if info.License != "" {
		s.WriteString(styleMuted.Render("License") + "\n")
		s.WriteString(styleText.Render(truncate(info.License, w)) + "\n\n")
	}
	for _, link := range []struct{ label, url string }{{"Repository", info.Repository}, {"Homepage", info.Homepage}} {
		if link.url == "" || (link.label == "Homepage" && link.url == info.Repository) {
			continue
		}
		display := logging.RedactURL(link.url)
		s.WriteString(styleMuted.Render(link.label) + "\n")
		s.WriteString(hyperlink(display, styleSubtle.Render(truncate(display, w))) + "\n\n")
	}
	return s.String()
}
