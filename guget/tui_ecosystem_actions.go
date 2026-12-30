package main

import (
	"cmp"
	"fmt"
	"github.com/nulifyer/guget/internal/logging"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/model"
	ui "github.com/nulifyer/guget/internal/ui"
	style "github.com/nulifyer/guget/internal/ui/style"
)

// ecoRefusal explains why a package action does not apply to a row, or ""
// when it does. Only changes are refused for a read-only row; reading
// versions, notes, and dependencies is not.
func (m *App) ecoRefusal(row packageRow, action string) string {
	if row.eco == nil {
		return ""
	}
	e := row.eco
	if !e.readOnly() {
		return ""
	}
	switch action {
	case "Removing":
		// Deleting a line needs no version: a git or path dependency, or a
		// range, can go even though u cannot rewrite it.
		for _, ref := range e.refs {
			if ref.project.project.Dependencies[ref.index].Edit.Removable {
				return ""
			}
		}
		fallthrough
	case "Choosing a version":
		if _, _, _, n := adoptTarget(row); n == 1 {
			return "" // the version picked is the one u adds
		}
		fallthrough
	case "update":
		// The selected row needs no name; a narrow status line keeps the
		// word and the start of the cause, then the way forward.
		return "read-only, " + strings.TrimSuffix(e.Dep.Edit.Reason, ".") + m.readOnlyWayForward(e)
	}
	return ""
}

// readOnlyWayForward is what to do about a read-only row: "; edit
// src/client/package.json to change it", or "" when guget knows no file
// that would.
func (m *App) readOnlyWayForward(e *ecoRow) string {
	dep := e.Dep
	switch {
	case dep.Role == ecosystem.RoleTransitive, dep.Role == ecosystem.RoleVendored, dep.Role == ecosystem.RoleImplicit:
		return "" // no file of the project's declares it
	case strings.Contains(dep.Edit.Reason, " to change it"), strings.Contains(dep.Edit.Reason, " to manage it"):
		return "" // the reason already says what to do
	}
	path := dep.VersionOwner
	if path == "" {
		path = e.project().project.Manifest
	}
	if path == "" {
		return ""
	}
	return "; edit " + m.relativePath(path) + " to change it"
}

// updateEcoPackage writes the row's update target (u) into the declaring
// manifests: the selected project's, or with scopeAll or in All Projects
// every project declaring the package in that ecosystem.
func (m *App) updateEcoPackage(row packageRow, scope actionScope) ui.Effect {
	return m.updateEcoPackageAsked(row, scope, answeredPins{}, nil)
}

// updateEcoPackageAsked is updateEcoPackage for an update whose pin
// question was asked when the key was pressed (queueUpdate): it asks again
// only when it would move a pin that question did not name, or write another
// version. one is what it writes, or nil, which settles that first.
func (m *App) updateEcoPackageAsked(row packageRow, scope actionScope, asked answeredPins, one *singleUpdate) ui.Effect {
	e := m.updateStart(row.eco, scope)
	refs := m.ecoScopeRefs(e, scope)
	if allReadOnly(refs) {
		if scope != scopeAll {
			// A copy or a versionless entry: u offers to bring it under
			// the manifest, one row at a time.
			if effect, ok := m.adoptEco(row, ""); ok {
				return effect
			}
		}
		return m.refusalStatus("Not updated", m.ecoRefusal(row, "update"))
	}
	switch {
	case row.loading && scope != scopeAll:
		return m.noticeStatus(row.name + " is still loading")
	case e.State == model.Unchecked && e.Update == "" && e.Stable == "" && scope != scopeAll:
		// A setting keeps guget from it: say which, not "up to date".
		if note, skipped := deliberateSkip(e.Unchecked); skipped {
			return m.noticeStatus(row.name + " not checked: " + note)
		}
		return m.noticeStatus(cmp.Or(e.Unchecked, row.name+" not checked"))
	case row.err != nil && scope != scopeAll:
		// Lead with what failed and how to retry; the log keeps the error.
		logging.Warn("Cannot update %s: %v", row.name, row.err)
		return m.setStatus("✗ Cannot update "+row.name+": "+sourceProblem(rowLookupHost(row), logging.RedactCredentials(row.err.Error()))+"; ctrl+r retries · l for logs", true)
	}
	key := updateKey(scope)
	again, answered := m.updateAction(row, key, scope)
	*answered = asked
	settleFirst := func() ui.Effect {
		return m.settleFirst(again, m.settleOne(m.keyRequest(e, refs, scope)), func(m *App, a keyAnswer) ui.Effect {
			return m.updateEcoPackageAsked(row, scope, asked, a.one)
		})
	}
	version := e.Update
	// u past a hold: nothing newer is inside it, and u offers what it would
	// take without the hold, after the pin question.
	pastHold := goesPastHold(e.Row)
	if pastHold {
		version = e.PastHold
	}
	if version == "" {
		version = e.Stable
	}
	if e.HeldBack {
		version = "" // the settlement says what keeps it
	}
	if why := unsureText(row.name, &e.Row); version == "" && scope != scopeAll && why != "" {
		// Not up to date: guget cannot tell. The detail says the same.
		more := m.moreUpdatesNote(row.name)
		return m.noticeStatus(unsureText(m.statusName(row.name, unsureText("", &e.Row)+more), &e.Row) + more)
	}
	if version == "" && scope != scopeAll && len(e.Unanswered) > 0 {
		return m.errorStatus(unansweredNote(row.name, e.Unanswered))
	}
	if why := withheldWhy(e.Row); version == "" && scope != scopeAll && why != "" {
		return m.nothingNewer(row.name, why)
	}
	if version == "" && scope != scopeAll {
		// The sources of another declaration can keep a shared version.
		if one == nil {
			return settleFirst()
		}
		if len(one.edited) == 0 && len(one.stays) > 0 {
			return m.errorStatus(row.name + " " + strings.Join(one.stays, "; "))
		}
		rest := " is up to date" + m.moreUpdatesNote(row.name)
		return m.noticeStatus(m.statusName(row.name, rest) + rest)
	}
	if e.Update == "" && !pastHold && scope != scopeAll && e.StableUnusable() {
		// The latest stable version would not work here: point to the
		// versions that do.
		head := "Nothing newer for "
		if e.StableDropped() && e.StableReason != "" && len(e.Limits) == 0 {
			rest := "; " + e.Stable + " has " + e.StableReason + m.moreUpdatesNote(row.name)
			return m.noticeStatus(head + m.statusName(row.name, head+rest) + rest)
		}
		rest := "; v shows the versions " + e.usersWord() + " can use" + m.moreUpdatesNote(row.name)
		return m.noticeStatus(head + m.statusName(row.name, head+rest) + rest)
	}
	if e.Update == "" && !pastHold && scope != scopeAll {
		if e.Apart != 0 {
			// The version is for one project's sources alone.
			if own := notWritten(refs); own != nil {
				return m.noticeStatus(fmt.Sprintf("%s: nothing newer %s; v there can update %s to %s", ecoProjectName(own.project()), own.notOfferedWhy(), row.name, own.Stable) + m.moreUpdatesNote(row.name))
			}
		}
		// The reason comes first and the name gives way, so a narrow row
		// still says why.
		rest := " to " + version + m.moreUpdatesNote(row.name)
		head := fmt.Sprintf("Nothing newer %s; v can update ", e.notOfferedWhy())
		return m.noticeStatus(head + m.statusName(row.name, head+rest) + rest)
	}
	// What the version needs and what shares it go along, named in the one
	// question; u stops when that cannot be. v goes ahead.
	if one == nil {
		return settleFirst()
	}
	up := one.ecoUpdate
	switch {
	case up.waiting != "":
		return m.noticeStatus(row.name + " needs " + up.waiting + ", which is still loading")
	case up.stop != nil:
		return m.errorStatus(stopConflict(m.eco.projects, row.name, *up.stop))
	}
	if reason := m.manifestConflict(refManifests(slices.Concat(refs, up.with, up.along))); reason != "" {
		// A restore, or a command that may rewrite the manifests, works
		// on the projects guget would write.
		return m.errorStatus("Not updated: " + reason + "; press u again when it ends")
	}
	if !m.canMutate() {
		return nil
	}
	if up.unanswered != "" {
		return m.errorStatus("Not updated: " + row.name + ": " + logging.RedactCredentials(up.unanswered))
	}
	if len(up.edited) == 0 {
		if len(up.stays) > 0 {
			return m.errorStatus(row.name + " " + strings.Join(up.stays, "; "))
		}
		all := rowOf(refs)
		if why := unsureText(row.name, &all); why != "" && up.pinned+up.loading == 0 {
			return m.noticeStatus(why)
		}
		if sources := unansweredOf(refs); len(sources) > 0 && up.pinned == 0 {
			return m.errorStatus(unansweredNote(row.name, sources))
		}
		if why := withheldWhy(all); why != "" && up.pinned+up.loading == 0 {
			return m.nothingNewer(row.name, why)
		}
		return m.noticeStatus(up.nothingWritten(row.name, ""))
	}
	if one.refusal != "" {
		return m.refusalStatus("Not updated", one.refusal)
	}
	written := up.written(version)
	if asked.version != "" && asked.version != written {
		// The workspace changed under the question: it named another version,
		// so the update asks again.
		asked.pins = nil
	}
	*answered = answeredPins{asked.pins, written}
	if effect, ok := m.readForUpdate(up.toRead(), again); ok {
		return effect
	}
	up.unread = m.takeUnreadNote()
	if sources := sharersUnanswered(m.eco.projects, refs, one.failed); len(sources) > 0 {
		// The question names one.failed.
		up.unread = strings.TrimPrefix(up.unread+"; "+missingVersionsNote(sources), "; ")
	}
	for _, note := range limitStops(m.eco.projects, row.name, up) {
		logging.Info("%s", note)
	}
	for _, note := range up.stops {
		logging.Info("%s %s", row.name, note)
	}
	if scope != scopeAll {
		up.behind = behindNote(m.eco.projects, row.name, "U updates", m.ecoScopeRefs(e, scopeAll), refs, up.edited, up.versions, false)
	}
	update := func() ui.Effect {
		return m.confirmPinsAsked(row.name, written, key, up, asked.pins, func() ui.Effect {
			return m.applyEcoUpdate(up, row.name, written, false)
		})
	}
	if len(one.failed) > 0 && !up.asksOthers() {
		// The target was chosen without these sources' versions.
		m.confirmUpdate = newConfirmUpdate(m, row.name, written, nil, update)
		m.confirmUpdate.key = key
		m.confirmUpdate.title = unansweredHead(one.failed)
		m.confirmUpdate.question = missingVersions(row.name)
		m.confirmUpdate.button = "Update"
		m.ctx.StatusLine = ""
		return nil
	}
	return update()
}

// nothingNewer says why u has nothing newer to write for name.
func (m *App) nothingNewer(name, why string) ui.Effect {
	const head = "Nothing newer for "
	rest := "; " + why + m.moreUpdatesNote(name)
	return m.noticeStatus(head + m.statusName(name, head+rest) + rest)
}

// updateStart is the row an update in scope starts from: e with its own
// target, or, when it has none, the project's sections as one row, one of
// which may have one.
func (m *App) updateStart(e *ecoRow, scope actionScope) *ecoRow {
	e = e.judged()
	if e.Update != "" || e.PastHold != "" || scope == scopeAll {
		return e
	}
	refs := m.ecoScopeRefs(e, scope)
	if all := rowOf(refs); len(refs) > len(e.refs) && (all.Update != "" || all.PastHold != "") {
		return &ecoRow{Row: all, refs: refs}
	}
	return e
}

// updateKey is the key that updates in scope.
func updateKey(scope actionScope) string {
	if scope == scopeAll {
		return "U"
	}
	return "u"
}

// linkedShare starts what an update wrote when linked projects share a
// version: "Updated Npgsql: linked projects share 8.0.9".
const linkedShare = "linked projects share "

// toWritten is written after a package name: " to 8.0.9", or
// ": linked projects share 8.0.9".
func toWritten(written string) string {
	if strings.HasPrefix(written, linkedShare) {
		return ": " + written
	}
	return " to " + written
}

// keyRequest asks what u or U, by scope, does to refs from the row e. U starts
// from all of refs, as update --all does, so the row it is pressed on decides
// nothing.
func (m *App) keyRequest(e *ecoRow, refs []ecoRef, scope actionScope) singleRequest {
	row := e.Row
	if scope == scopeAll {
		row = rowOf(refs)
	}
	return singleRequest{refs: refs, row: row, everyProject: m.updatesEveryProject(scope)}
}

// pickRequest asks what v does to refs from the row e: version, whatever it
// needs.
func (m *App) pickRequest(e *ecoRow, refs []ecoRef, scope actionScope, version string) singleRequest {
	return singleRequest{refs: refs, row: e.Row, version: version, everyProject: m.updatesEveryProject(scope)}
}

// written names what an update writes: its one target, or for
// declarations that each got their own, what they have in common. When
// projects linked by project references share a version their own targets
// would not give them, it says so: "linked projects share 8.0.9".
func (up *ecoUpdate) written(version string) string {
	if len(up.linked) > 0 {
		text := linkedShare + strings.Join(up.linked, " and ")
		if len(up.targets) > len(up.linked) {
			text += "; the others get their own newest usable version"
		}
		return text
	}
	switch {
	case len(up.targets) == 1:
		return up.targets[0]
	case len(up.targets) == 0:
		return version
	}
	return "each project's newest usable version"
}

// updatePinsRequest asks what an update of row would ask before it moves exact
// pins or other packages it needs (updatePinsQuestion), and the version it
// goes to by the row alone. It reports false when the update writes nothing or
// its data is not there yet.
func (m *App) updatePinsRequest(row packageRow, scope actionScope) (req singleRequest, version string, ok bool) {
	e := row.eco
	if e != nil {
		e = m.updateStart(e, scope)
	}
	if e == nil || row.loading || row.err != nil {
		return req, "", false
	}
	version = e.Update
	if version == "" {
		version = e.Stable
	}
	pastHold := goesPastHold(e.Row)
	if pastHold {
		version = e.PastHold
	}
	if version == "" || (e.Update == "" && !pastHold && scope != scopeAll) {
		return req, "", false
	}
	return m.keyRequest(e, m.ecoScopeRefs(e, scope), scope), version, true
}

// updatePinsQuestion is the version one, of an update to version, writes and
// what its question lists, or nothing when it moves none.
func updatePinsQuestion(one *singleUpdate, version string) answeredPins {
	if one.refusal != "" {
		return answeredPins{}
	}
	return answeredPins{one.movedPins(), one.written(version)}
}

// answeredPins are the pins a question covered when the key was pressed, and
// the version it named.
type answeredPins struct {
	pins    []pinnedDecl
	version string
}

// statusName is name as a status message ending in rest shows it: whole
// when the message fits beside the short ecosystem filter, or with its
// middle or path cut, so a held key's count is never the part cut off.
func (m *App) statusName(name, rest string) string {
	const stripRoom = 20 // "e/E ‹npm› 2/4" and its gap, with the row's margins
	room := m.layoutWidth() - stripRoom - style.Width(rest)
	if style.Width(name) <= room || room < 12 {
		return name
	}
	return truncateName(name, room)
}

// moreUpdatesNote is what a held u, stopped on name's row, leaves:
// " · 20 more updates below", or above when none are below, or "" when
// the key has nothing left in the list. A section's end does not hide the
// sections after it.
func (m *App) moreUpdatesNote(name string) string {
	below, above := 0, 0
	for i, row := range m.packages.rows {
		if row.rule != nil || row.eco == nil || row.name == name || row.eco.readOnly() || row.eco.UpdateTo() == "" {
			continue
		}
		if i > m.packages.cursor {
			below++
		} else {
			above++
		}
	}
	switch {
	case below > 0:
		return fmt.Sprintf(" · %s below", plural(below, "more update"))
	case above > 0:
		return fmt.Sprintf(" · %s above", plural(above, "more update"))
	}
	return ""
}

// confirmPins runs update, or first asks when it moves an exact pin: the
// one rule for u, U, and v, from a project or from All Projects, in
// every ecosystem. The question names every project whose pin moves.
// Ctrl+U leaves pins alone and never asks.
// key is the key that asks again, should a reload close the question.
func (m *App) confirmPins(name, version, key string, up ecoUpdate, update func() ui.Effect) ui.Effect {
	return m.confirmPinsAsked(name, version, key, up, nil, update)
}

// confirmPinsAsked is confirmPins for an update whose question was already
// answered for the pins in asked: it runs update without asking when it
// moves no other pin.
func (m *App) confirmPinsAsked(name, version, key string, up ecoUpdate, asked []pinnedDecl, update func() ui.Effect) ui.Effect {
	pins := up.movedPins()
	if len(pins) == 0 || pinsCovered(pins, asked) {
		return update()
	}
	m.confirmUpdate = newConfirmUpdate(m, name, version, m.askedPins(pins), update)
	if sources := unansweredOf(up.edited); len(sources) > 0 && up.asksOthers() {
		m.confirmUpdate.note = missingVersionsNote(sources)
	}
	m.confirmUpdate.key = key
	m.ctx.StatusLine = ""
	return nil
}

// askedPins are pins as the question shows them: a project the user has
// selected needs no name.
func (m *App) askedPins(pins []pinnedDecl) []pinnedDecl {
	pins = slices.Clone(pins)
	selected := m.selectedEco()
	if selected == nil {
		return pins
	}
	for i := range pins {
		if len(pins) == 1 && pins[i].needed == "" || pins[i].project == ecoProjectName(selected) && slices.ContainsFunc(pins, func(p pinnedDecl) bool { return p.needed != "" }) {
			pins[i].project = ""
		}
	}
	return pins
}

// movedPins are what the update asks about (asks): the exact pins it moves,
// the holds it carries past, each as its project writes it, and every
// declaration of another package that moves too.
func (up *ecoUpdate) movedPins() []pinnedDecl {
	var pins []pinnedDecl
	versions := slices.Concat(up.versions, up.alongVersions)
	for i, ref := range slices.Concat(up.edited, up.along) {
		if !slices.Contains(up.asks, ref) {
			continue
		}
		dep, v, to := ref.project.project.Dependencies[ref.index], ref.project.adapter.Versioning(), versions[i]
		pin := pinnedDecl{project: ecoProjectName(ref.project), to: to}
		if i >= len(up.edited) || slices.Contains(up.with, ref) {
			pin.needed = dep.Name
			pin.shares = !slices.ContainsFunc(up.with, func(w ecoRef) bool {
				return samePackage(ref.project.project.Ecosystem, w.project.project.Dependencies[w.index].Name, dep.Name)
			})
		}
		crosses, held := model.HoldCrossing(dep, v, to)
		if !dep.Pinned && !crosses {
			pin.spec, pin.loose = newEcoPackageRow(ref.project, ref.index).eco.At(), true
			pins = append(pins, pin)
			continue
		}
		if pin.spec = dep.EffectiveSpec; pin.spec == "" {
			pin.spec = newEcoPackageRow(ref.project, ref.index).eco.Current
		}
		if rewritten, ok := v.Rewrite(pin.spec, to); ok && dep.Pinned {
			pin.to = rewritten // "[6.0.0]" to "[8.0.9]"
		} else if held != "" {
			pin.to = held // "~5.4.2" to "~7.0.2"
		}
		pin.held = !dep.Pinned
		pins = append(pins, pin)
	}
	return pins
}

// asksOthers reports whether the question lists other packages.
func (up *ecoUpdate) asksOthers() bool {
	return slices.ContainsFunc(up.asks, func(ref ecoRef) bool { return slices.Contains(up.with, ref) || slices.Contains(up.along, ref) })
}

// pinsCovered reports whether every pin in pins is one asked names.
func pinsCovered(pins, asked []pinnedDecl) bool {
	if len(asked) == 0 {
		return false
	}
	for _, pin := range pins {
		if !slices.Contains(asked, pin) {
			return false
		}
	}
	return true
}

// allReadOnly reports whether guget can edit none of refs. An All Projects
// row is refused only then; its editable declarations move and the plan
// counts the others.
func allReadOnly(refs []ecoRef) bool {
	for _, ref := range refs {
		if ref.project.project.Dependencies[ref.index].Edit.Supported {
			return false
		}
	}
	return true
}

// updatesEveryProject reports whether an update in scope is of every project
// rather than the selected one, which leaves the others to the user.
func (m *App) updatesEveryProject(scope actionScope) bool {
	return scope == scopeAll || m.actingEco() == nil
}

// actingEco is the project the running action was pressed in, or nil for All
// Projects.
func (m *App) actingEco() *ecoProject {
	if m.acting == nil {
		return m.selectedEco()
	}
	at := slices.IndexFunc(m.eco.projects, func(p *ecoProject) bool { return ecoProjectKey(p) == *m.acting })
	if at < 0 {
		return nil
	}
	return m.eco.projects[at]
}

// actingItem is the Projects panel item the running action was pressed in.
func (m *App) actingItem() string {
	if m.acting == nil {
		return m.selectedItemKey()
	}
	return *m.acting
}

// pinsSkippedNote says how many exact pins a bulk update left behind its
// target, and what moves them. NuGet's and the other ecosystems' updates
// share it.
func pinsSkippedNote(n int) string {
	return fmt.Sprintf("%d pinned skipped; select a project to update a pin", n)
}

// nothingWritten is the status of an update that chose no declaration to
// move: still loading, held by pins, or already at the target. at names
// the target when it was one version, as v chooses.
func (up *ecoUpdate) nothingWritten(name, at string) string {
	switch {
	case len(up.capped) > 0 && up.pinned == 0:
		return name + " unchanged: " + strings.Join(up.capped, "; ")
	case up.loading > 0 && up.skipped == 0 && up.pinned == 0:
		return name + " is still loading"
	case up.pinned > 0:
		return name + ": " + pinsSkippedNote(up.pinned)
	case up.skipped > 0 && at != "":
		return fmt.Sprintf("%s is already at %s", name, at)
	case up.skipped > 0:
		return fmt.Sprintf("%s unchanged: every declaration is already at or past its target", name)
	}
	return name + " unchanged"
}

// versionUnlessAt is version, or empty for a row already at it: what v
// and update --version write into one declaration.
func versionUnlessAt(r model.Row, version string) string {
	if r.Current != "" {
		if c, ok := r.Versioning().Compare(r.Current, version); ok && c == 0 {
			return ""
		}
	}
	return version
}
