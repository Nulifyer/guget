package main

import (
	"fmt"
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/model"
	ui "github.com/nulifyer/guget/internal/ui"
)

// One package change is saved at a time: guget writes it and reloads the
// workspace, which takes milliseconds; the lockfile commands it needs run
// after it in the background (tui_lockfile_lane.go). A package action
// pressed during a save or reload (u, U, d, or an add) is queued
// instead of dropped, shown on the running line as "queued: vite,
// react-dom", and run in order once it ends. An action on a project that a
// restore, or a lockfile command that may rewrite its manifest, is
// working on waits for that command alone: actions on other projects run
// meanwhile. Esc clears the queue.

// maxQueuedActions bounds the queue; a press past it is refused.
const maxQueuedActions = 20

// queuedAction is a package action waiting for the running work.
type queuedAction struct {
	// key is what was pressed ("u", "a", "U", "A", "d", "remove", "add");
	// name the package; item the Projects panel item it was pressed in.
	key, name, item string
	ecosystem       ecosystem.ID
	// version is the version v picked.
	version string
	// kind is the section of the row it was pressed on. The rows of one
	// project have one for each section.
	kind string
	// manifests are the projects the action changes: it waits while a
	// command works on one of them (manifestConflict).
	manifests []string
	// label is the queue's text for it on the running line.
	label string
	// asked is what the question about its pins covered, for u and U.
	asked *answeredPins
	// run starts the action once nothing else runs.
	run func(m *App) ui.Effect
	// waits, when set, holds the action and every one after it at the head
	// of the queue while it returns true: an update waits for its package's
	// data to load again after the reload before it.
	waits func(m *App) bool
}

// updatingPackage names the package an update is changing, and the
// projects whose declarations of it it changes.
type updatingPackage struct {
	name      string
	ecosystem ecosystem.ID
	manifests []string
	// with are the packages it moves along.
	with []string
}

// isUpdating reports whether row's package is the one an update is
// changing, in one of the row's projects: the same package in another
// project is free to update.
func (m *App) isUpdating(row packageRow) bool {
	u := m.updating
	if u == nil || row.eco == nil || row.eco.project().project.Ecosystem != u.ecosystem ||
		!slices.ContainsFunc(append([]string{u.name}, u.with...), func(name string) bool { return model.SamePackage(u.ecosystem, row.name, name) }) {
		return false
	}
	if len(u.manifests) == 0 {
		return true
	}
	return slices.ContainsFunc(refManifests(row.eco.refs), func(p string) bool { return slices.Contains(u.manifests, p) })
}

// settleUpdating forgets the package being updated once nothing runs and
// its row has loaded again; until then a press of an update key on it
// would only update it again or say it is still loading.
func (m *App) settleUpdating() {
	if m.updating == nil || m.actionBusy() {
		return
	}
	for _, row := range m.packages.rows {
		if row.loading && m.isUpdating(row) {
			return
		}
	}
	m.updating = nil
}

// actionBusy reports whether every package action must wait, briefly: a
// save, a reload, the projects' load, or the settle and the read before an
// update runs. A lockfile command or a
// restore holds only the actions on its projects (manifestConflict).
func (m *App) actionBusy() bool {
	return m.ctx.Saving || m.ctx.Reloading || m.eco.loading || m.readingUpdate || m.settles.waiting
}

// rowManifests are the projects an action on row in scope changes.
func (m *App) rowManifests(row packageRow, scope actionScope) []string {
	if row.eco == nil {
		return nil
	}
	var out []string
	for _, ref := range m.ecoScopeRefs(row.eco, scope) {
		if !slices.Contains(out, ref.project.project.Manifest) {
			out = append(out, ref.project.project.Manifest)
		}
	}
	return out
}

// refManifests are the projects of refs.
func refManifests(refs []ecoRef) []string {
	var out []string
	for _, ref := range refs {
		if !slices.Contains(out, ref.project.project.Manifest) {
			out = append(out, ref.project.project.Manifest)
		}
	}
	return out
}

// queuedAt is where the queue has a, or -1.
func (m *App) queuedAt(a queuedAction) int {
	return slices.IndexFunc(m.actionQueue, func(queued queuedAction) bool {
		return queued.key == a.key && queued.name == a.name && queued.version == a.version && queued.item == a.item && (queued.kind == a.kind || a.key != "d" && a.key != "remove")
	})
}

// queueAction adds a to the queue, once: a second press of the same key
// on the same package waits only once.
func (m *App) queueAction(a queuedAction) ui.Effect {
	if m.queuedAt(a) >= 0 {
		return nil
	}
	if len(m.actionQueue) >= maxQueuedActions {
		return m.errorStatus(fmt.Sprintf("Not queued: %d actions already wait; esc clears them", maxQueuedActions))
	}
	if a.label == "" {
		a.label = a.name
	}
	m.actionQueue = append(m.actionQueue, a)
	if reason := m.manifestConflict(a.manifests); reason != "" && !m.actionBusy() {
		logging.Info("Queued %s %s: %s", a.key, a.name, reason)
	} else {
		logging.Info("Queued %s %s until %s finishes", a.key, a.name, m.busyWhat())
	}
	if m.busyLine() {
		// The queue is the answer to this press: it takes the answer's
		// place on the running line, ahead of an older one.
		m.flash, m.flashIsErr, m.flashUntil, m.flashQueued = "queued", false, m.timeNow().Add(flashFor), true
	}
	return nil
}

// busyWhat names the work queued actions wait for, for the log.
func (m *App) busyWhat() string {
	switch {
	case m.ctx.Saving:
		return "the save"
	case m.ctx.Reloading || m.eco.loading:
		return "the workspace reload"
	case m.settles.waiting:
		return "the version check"
	case m.readingUpdate:
		return "the dependency check"
	case m.eco.refreshing > 0:
		return m.refreshWait()
	}
	return "the running change"
}

// hasQueued reports whether an action is queued on row.
func (m *App) hasQueued(row packageRow) bool {
	key, _ := m.queuedReason(row)
	return key != ""
}

// queuedReason is the key of the action queued on row and why it waits,
// for the detail panel, or "" when none is queued for it.
func (m *App) queuedReason(row packageRow) (key, why string) {
	if row.eco == nil {
		return "", ""
	}
	id := row.eco.project().project.Ecosystem
	for _, a := range m.actionQueue {
		if a.ecosystem != id || !model.SamePackage(id, a.name, row.name) {
			continue
		}
		if reason := m.manifestConflict(a.manifests); reason != "" {
			return a.key, reason
		}
		return a.key, "after " + m.busyWhat()
	}
	return "", ""
}

// queuedNames are the queue's labels, oldest first.
func (m *App) queuedNames() []string {
	var names []string
	queue := m.actionQueue
	if (m.readingUpdate || m.settles.waiting) && len(queue) > 0 {
		queue = queue[1:] // the update being checked, which the running line names
	}
	for _, a := range queue {
		names = append(names, a.label)
	}
	return names
}

// clearActionQueue drops the queued actions (esc).
func (m *App) clearActionQueue() int {
	n := len(m.actionQueue)
	m.settles.drop()
	if n > 0 {
		m.actionQueue = nil
		logging.Info("Dropped %s at your request", plural(n, "queued action"))
	}
	return n
}

// runQueuedActions starts queued actions once nothing is saved or
// reloaded, in order, until one starts work or opens a dialog. An action on
// a project a command works on waits, with the later actions on that
// project; actions on other projects go ahead of it.
func (m *App) runQueuedActions() ui.Effect {
	var effects []ui.Effect
	var held []string // the projects of the actions that wait
	ran := false
	for i := 0; i < len(m.actionQueue) && !m.actionBusy() && !m.anyOverlayActive(); {
		if m.workspaceStale {
			n := len(m.actionQueue)
			m.actionQueue = nil
			effects = append(effects, m.errorStatus(fmt.Sprintf("%s dropped: the workspace is out of date; fix files and Ctrl+R", plural(n, "queued action"))))
			break
		}
		next := m.actionQueue[i]
		if m.manifestConflict(next.manifests) != "" || slices.ContainsFunc(next.manifests, func(p string) bool { return slices.Contains(held, p) }) {
			held = append(held, next.manifests...)
			i++
			continue
		}
		if next.waits != nil && next.waits(m) {
			break // an event to come, such as its package's data, resumes it
		}
		m.actionQueue = slices.Delete(slices.Clone(m.actionQueue), i, i+1)
		m.acting = &next.item
		effects = append(effects, next.run(m))
		m.acting = nil
		ran = true
	}
	if ran && m.detail.queued {
		m.refreshDetail() // its "queued" line is gone
	}
	return ui.Batch(effects...)
}

// queuedRow finds a's package among the rows of the project it was
// pressed in, which the reloads since may have rebuilt.
func (m *App) queuedRow(a queuedAction) (packageRow, bool) {
	var rows []packageRow
	if a.item == m.selectedItemKey() {
		rows = m.packages.rows
	} else {
		rows = m.rowsForItem(a.item)
	}
	for _, row := range rows {
		if row.eco != nil && row.rule == nil && row.eco.project().project.Ecosystem == a.ecosystem &&
			model.SamePackage(a.ecosystem, row.name, a.name) && (a.item == "" || row.eco.Dep.Kind == a.kind) {
			return row, true
		}
	}
	return packageRow{}, false
}

// rowsForItem builds the rows of the Projects panel item key, unsorted:
// one project's, or for "" every project's merged as All Projects shows
// them.
func (m *App) rowsForItem(key string) []packageRow {
	if key != "" {
		for _, p := range m.eco.projects {
			if ecoProjectKey(p) == key {
				return m.ecoRows([]*ecoProject{p}, false)
			}
		}
		return nil
	}
	var rows []packageRow
	for _, id := range ecosystemOrder {
		var projects []*ecoProject
		for _, p := range m.eco.projects {
			if p.project.Ecosystem == id {
				projects = append(projects, p)
			}
		}
		rows = append(rows, m.ecoRows(projects, true)...)
	}
	return rows
}

// queuedGone is the status of a queued action whose package is no longer
// listed.
func (m *App) queuedGone(a queuedAction) ui.Effect {
	return m.noticeStatus(fmt.Sprintf("Queued %s %s skipped: it is no longer listed", a.key, a.name))
}

// queueUpdate queues u or U on row.
func (m *App) queueUpdate(row packageRow, scope actionScope) ui.Effect {
	key := updateKey(scope)
	if m.isUpdating(row) {
		// Its update is running; once it ends this would update it again
		// or say it is still loading. A press on a queued package is
		// dropped the same way, in queueAction. Pressing the key again on
		// the package being updated is how a key held down arrives in a
		// terminal that does not mark repeats: the cursor walks on.
		m.heldUpdate = true
		return nil
	}
	a, asked := m.updateAction(row, key, scope)
	if at := m.queuedAt(a); at >= 0 {
		m.heldUpdate = m.heldUpdate || at == 0 && m.settles.waiting
		return nil
	}
	effect := m.queueAction(a)
	req, version, ok := m.updatePinsRequest(row, scope)
	if !ok || m.queuedAt(a) < 0 {
		return effect
	}
	// A pin moves only after a question. Ask it now, while the press is
	// fresh, not later over the result of what runs; the confirmed update then
	// waits its turn. One that runs before this is settled asks by itself.
	generation := m.eco.generation
	return ui.Batch(effect, m.settleOffLoop(m.settleOne(req), func(m *App, answer keyAnswer) ui.Effect {
		at := m.queuedAt(a)
		if at < 0 || m.actionQueue[at].asked != asked || generation != m.eco.generation || m.anyOverlayActive() {
			return nil
		}
		question := updatePinsQuestion(answer.one, version)
		if len(question.pins) == 0 {
			return nil
		}
		m.actionQueue = slices.Delete(slices.Clone(m.actionQueue), at, at+1)
		*asked = question
		m.confirmUpdate = newConfirmUpdate(m, row.name, question.version, m.askedPins(question.pins), func() ui.Effect {
			return m.queueAction(a)
		})
		m.confirmUpdate.queues = true
		return nil
	}))
}

// updateAction is u or U on row as a queued action. asked is what a question
// asked when the key was pressed covered.
func (m *App) updateAction(row packageRow, key string, scope actionScope) (a queuedAction, asked *answeredPins) {
	asked = &answeredPins{}
	a = queuedAction{key: key, name: row.name, item: m.actingItem(), ecosystem: row.eco.project().project.Ecosystem, kind: row.eco.Dep.Kind, manifests: m.rowManifests(row, scope), asked: asked}
	pressed := a
	a.run = func(m *App) ui.Effect {
		found, ok := m.queuedRow(pressed)
		if !ok {
			return m.queuedGone(pressed)
		}
		return m.updateEcoPackageAsked(found, scope, *asked, nil)
	}
	a.waits = func(m *App) bool {
		// The reload before it is reading the package's versions again.
		found, ok := m.queuedRow(pressed)
		return ok && found.loading && scope != scopeAll
	}
	return a, asked
}

// pickAction is v on row with version picked as a queued action.
func (m *App) pickAction(row packageRow, version string, scope actionScope) queuedAction {
	a := queuedAction{key: "v", name: row.name, version: version, item: m.actingItem(), ecosystem: row.eco.project().project.Ecosystem, kind: row.eco.Dep.Kind, manifests: m.rowManifests(row, scope)}
	a.run = func(m *App) ui.Effect {
		found, ok := m.queuedRow(a)
		if !ok {
			return m.queuedGone(a)
		}
		return m.applyEcoVersion(found, version, scope)
	}
	return a
}

// queueRemoveConfirm queues d on row: its confirmation opens once nothing
// runs.
func (m *App) queueRemoveConfirm(row packageRow) ui.Effect {
	a := queuedAction{key: "d", name: row.name, item: m.selectedItemKey(), ecosystem: row.eco.project().project.Ecosystem, kind: row.eco.Dep.Kind, label: "remove " + row.name,
		manifests: refManifests(m.ecoRemoveRefs(row.eco))}
	a.run = func(m *App) ui.Effect {
		found, ok := m.queuedRow(a)
		if !ok {
			return m.queuedGone(a)
		}
		m.confirmRemove = newConfirmRemove(m, found.name)
		m.confirmRemove.ecoRefs = found.eco.refs
		if a.item == m.selectedItemKey() {
			m.confirmRemove.ecoRefs = m.ecoRemoveRefs(found.eco)
		}
		return nil
	}
	return m.queueAction(a)
}

// queueRemove queues a confirmed removal of name.
func (m *App) queueRemove(name string, refs []ecoRef) ui.Effect {
	if len(refs) == 0 {
		return nil
	}
	first := refs[0].project.project
	a := queuedAction{key: "remove", name: name, item: m.selectedItemKey(), ecosystem: first.Ecosystem, kind: first.Dependencies[refs[0].index].Kind, label: "remove " + name, manifests: refManifests(refs)}
	a.run = func(m *App) ui.Effect {
		found, ok := m.queuedRow(a)
		if !ok {
			return m.queuedGone(a)
		}
		current := found.eco.refs
		if a.item == m.selectedItemKey() {
			current = m.ecoRemoveRefs(found.eco)
		}
		return m.removeEcoPackage(name, current)
	}
	return m.queueAction(a)
}

// queueAdd queues an add of name at version in kind to targets.
func (m *App) queueAdd(name, version string, kinds []string, targets []*ecoProject) ui.Effect {
	if len(targets) == 0 {
		return nil
	}
	keys := make([]string, len(targets))
	for i, p := range targets {
		keys[i] = ecoProjectKey(p)
	}
	from, source, sourceName := m.eco.addFrom, m.eco.addSource, m.eco.addSourceName
	var manifests []string
	for _, p := range targets {
		manifests = append(manifests, p.project.Manifest)
	}
	a := queuedAction{key: "add", name: name, item: m.selectedItemKey(), ecosystem: targets[0].project.Ecosystem, label: "add " + name, manifests: manifests}
	a.run = func(m *App) ui.Effect {
		// The reloads since replaced the projects; add to the same ones.
		var current []*ecoProject
		var currentKinds []string
		for _, p := range m.eco.projects {
			for i, key := range keys {
				if ecoProjectKey(p) == key {
					current = append(current, p)
					currentKinds = append(currentKinds, kinds[i])
				}
			}
		}
		if len(current) == 0 {
			return m.noticeStatus("Queued add of " + name + " skipped: its projects are no longer listed")
		}
		m.eco.addFrom, m.eco.addSource, m.eco.addSourceName = from, source, sourceName
		return m.addEcoPackageKinds(name, version, currentKinds, current)
	}
	return m.queueAction(a)
}
