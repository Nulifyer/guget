package main

import (
	"fmt"
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/model"
	ui "github.com/nulifyer/guget/internal/ui"
)

// One package change runs at a time: guget saves it, reloads the workspace,
// and may run the package manager to bring a lockfile along. A package
// action pressed meanwhile (u, a, U, A, d, or an add) is queued instead of
// dropped, shown on the running line as "queued: vite, react-dom", and run
// in order once the work before it ends. Esc clears the queue.

// maxQueuedActions bounds the queue; a press past it is refused.
const maxQueuedActions = 20

// queuedAction is a package action waiting for the running work.
type queuedAction struct {
	// key is what was pressed ("u", "a", "U", "A", "d", "remove", "add");
	// name the package; item the Projects panel item it was pressed in.
	key, name, item string
	ecosystem       ecosystem.ID
	// label is the queue's text for it on the running line.
	label string
	// run starts the action once nothing else runs.
	run func(m *App) ui.Effect
	// waits, when set, holds the action and every one after it at the head
	// of the queue while it returns true: an update waits for its package's
	// data to load again after the reload before it.
	waits func(m *App) bool
}

// updatingPackage names the package an update is changing.
type updatingPackage struct {
	name      string
	ecosystem ecosystem.ID
}

// isUpdating reports whether row's package is the one an update is
// changing.
func (m *App) isUpdating(row packageRow) bool {
	u := m.updating
	return u != nil && row.eco != nil && row.eco.project().project.Ecosystem == u.ecosystem && model.SamePackage(u.ecosystem, row.name, u.name)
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

// actionBusy reports whether a package action must wait: a save, a
// reload, the projects' load, or a lockfile command runs.
func (m *App) actionBusy() bool {
	return m.ctx.Saving || m.ctx.Reloading || m.eco.loading || m.eco.refreshing > 0
}

// queueAction adds a to the queue, once: a second press of the same key
// on the same package waits only once.
func (m *App) queueAction(a queuedAction) ui.Effect {
	for _, queued := range m.actionQueue {
		if queued.key == a.key && queued.name == a.name && queued.item == a.item {
			return nil
		}
	}
	if len(m.actionQueue) >= maxQueuedActions {
		return m.errorStatus(fmt.Sprintf("Not queued: %d actions already wait; esc clears them", maxQueuedActions))
	}
	if a.label == "" {
		a.label = a.name
	}
	m.actionQueue = append(m.actionQueue, a)
	logging.Info("Queued %s %s until %s finishes", a.key, a.name, m.busyWhat())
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
	case m.eco.refreshing > 0:
		return m.refreshWait()
	case m.ctx.Saving:
		return "the save"
	}
	return "the workspace reload"
}

// queuedNames are the queue's labels, oldest first.
func (m *App) queuedNames() []string {
	var names []string
	for _, a := range m.actionQueue {
		names = append(names, a.label)
	}
	return names
}

// clearActionQueue drops the queued actions (esc).
func (m *App) clearActionQueue() int {
	n := len(m.actionQueue)
	if n > 0 {
		m.actionQueue = nil
		logging.Info("Dropped %s at your request", plural(n, "queued action"))
	}
	return n
}

// runQueuedActions starts queued actions once nothing runs, in order, until
// one starts work or opens a dialog.
func (m *App) runQueuedActions() ui.Effect {
	var effects []ui.Effect
	for len(m.actionQueue) > 0 && !m.actionBusy() && !m.anyOverlayActive() {
		if m.workspaceStale {
			n := len(m.actionQueue)
			m.actionQueue = nil
			effects = append(effects, m.errorStatus(fmt.Sprintf("%s dropped: the workspace is out of date; fix files and Ctrl+R", plural(n, "queued action"))))
			break
		}
		next := m.actionQueue[0]
		if next.waits != nil && next.waits(m) {
			break // an event to come, such as its package's data, resumes it
		}
		m.actionQueue = m.actionQueue[1:]
		effects = append(effects, next.run(m))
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
			model.SamePackage(a.ecosystem, row.name, a.name) {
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

// queueUpdate queues u, a, U, or A on row.
func (m *App) queueUpdate(row packageRow, useStable bool, scope actionScope) ui.Effect {
	key := map[bool]string{false: "u", true: "a"}[useStable]
	if scope == scopeAll {
		key = map[bool]string{false: "U", true: "A"}[useStable]
	}
	if m.isUpdating(row) {
		// Its update is running; once it ends this would update it again
		// or say it is still loading. A press on a queued package is
		// dropped the same way, in queueAction. Pressing the key again on
		// the package being updated is how a key held down arrives in a
		// terminal that does not mark repeats: the cursor walks on.
		m.heldUpdate = true
		return nil
	}
	a := queuedAction{key: key, name: row.name, item: m.selectedItemKey(), ecosystem: row.eco.project().project.Ecosystem}
	var asked []pinnedDecl
	askedVersion := ""
	a.run = func(m *App) ui.Effect {
		found, ok := m.queuedRow(a)
		if !ok {
			return m.queuedGone(a)
		}
		answered := asked
		if v, _ := m.updatePinsQuestion(found, useStable, scope); askedVersion != "" && v != "" && v != askedVersion {
			// The workspace changed under the question: it named another
			// version, so the update asks again.
			answered = nil
		}
		return m.updateEcoPackageAsked(found, useStable, scope, answered)
	}
	a.waits = func(m *App) bool {
		// The reload before it is reading the package's versions again.
		found, ok := m.queuedRow(a)
		return ok && found.loading && scope != scopeAll
	}
	if version, pins := m.updatePinsQuestion(row, useStable, scope); len(pins) > 0 && !m.anyOverlayActive() {
		// A pin moves only after a question. Ask it now, while the press
		// is fresh, not later over the result of what runs; the confirmed
		// update then waits its turn.
		asked, askedVersion = pins, version
		question := slices.Clone(pins)
		if len(question) == 1 && m.selectedEco() != nil {
			question[0].project = "" // the selected project needs no name
		}
		m.confirmUpdate = newConfirmUpdate(m, row.name, version, question, func() ui.Effect {
			return m.queueAction(a)
		})
		m.confirmUpdate.queues = true
		return nil
	}
	return m.queueAction(a)
}

// queueRemoveConfirm queues d on row: its confirmation opens once nothing
// runs.
func (m *App) queueRemoveConfirm(row packageRow) ui.Effect {
	a := queuedAction{key: "d", name: row.name, item: m.selectedItemKey(), ecosystem: row.eco.project().project.Ecosystem, label: "remove " + row.name}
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
	a := queuedAction{key: "remove", name: name, item: m.selectedItemKey(), ecosystem: refs[0].project.project.Ecosystem, label: "remove " + name}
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
	a := queuedAction{key: "add", name: name, item: m.selectedItemKey(), ecosystem: targets[0].project.Ecosystem, label: "add " + name}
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
