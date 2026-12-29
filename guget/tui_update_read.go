package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/toolrun"
	ui "github.com/nulifyer/guget/internal/ui"
)

// u and Ctrl+U write the versions the list shows, which are chosen from
// the packages the workspace references. A version about to be written may
// need one of those newer through dependencies nothing has read yet (NuGet
// packages no project declares). Those are read first, off the event loop,
// and the action then chooses again: u asks about what must move too, and
// where that package is one u holds back, it may write a lower version, or
// none.

// updateReadLimit bounds the read; past it the update goes ahead with what
// is known, and restore reports what it finds.
const updateReadLimit = 30 * time.Second

// updateReadMsg ends a read: timedOut is set when it did not finish, and
// failures are the packages no source supplied.
type updateReadMsg struct {
	timedOut bool
	failures []ecosystem.ReadFailure
}

// readForUpdate starts reading what ups need before they are written, and
// puts again at the head of the queue, to run when the read ends. It
// reports false when there is nothing to read, and the caller goes ahead,
// taking unreadNote for what the last read could not finish.
func (m *App) readForUpdate(ups []ecoUpdate, again queuedAction) (ui.Effect, bool) {
	if m.readGaveUp {
		m.readGaveUp = false
		return nil, false
	}
	m.unreadNote = ""
	type read struct {
		reader      ecosystem.UpdateReader
		moves       []ecosystem.PlannedMove
		prereleases bool
	}
	var reads []*read
	for _, up := range ups {
		for i, ref := range up.edited {
			reader, ok := ref.project.adapter.(ecosystem.UpdateReader)
			if !ok {
				continue
			}
			policy := ref.project.updateTarget
			var r *read
			for _, known := range reads {
				if known.reader == reader && known.prereleases == policy.AlwaysPrerelease() {
					r = known
				}
			}
			if r == nil {
				r = &read{reader: reader, prereleases: policy.AlwaysPrerelease()}
				reads = append(reads, r)
			}
			r.moves = append(r.moves, ecosystem.PlannedMove{Project: ref.project.project, Dep: ref.index, To: up.versions[i], Linked: up.readsLinked})
		}
	}
	var unread []*read
	for _, r := range reads {
		if r.reader.Unread(r.moves, r.prereleases) {
			unread = append(unread, r)
		}
	}
	if len(unread) == 0 {
		return nil, false
	}
	m.readingUpdate = true
	if again.label == "" {
		again.label = again.name
	}
	m.actionQueue = append([]queuedAction{again}, m.actionQueue...)
	logging.Debug("Reading the dependencies of the versions to write")
	ctx := m.ecoContext()
	return func() ui.Event {
		ctx, cancel := context.WithTimeout(ctx, updateReadLimit)
		defer cancel()
		var failures []ecosystem.ReadFailure
		for _, r := range unread {
			for _, f := range r.reader.ReadForUpdate(ctx, r.moves, r.prereleases) {
				if !slices.ContainsFunc(failures, func(known ecosystem.ReadFailure) bool { return known.Name == f.Name }) {
					failures = append(failures, f)
				}
			}
		}
		return updateReadMsg{timedOut: errors.Is(ctx.Err(), context.DeadlineExceeded), failures: failures}
	}, true
}

// toRead is the update as readForUpdate takes it: its moves before they were
// lowered to settle, as reading may show those fit after all.
func (up *ecoUpdate) toRead() []ecoUpdate {
	return []ecoUpdate{{edited: up.reads, versions: up.readVersions, readsLinked: up.readsLinked}}
}

// toRead is ecoUpdate.toRead of an update of many packages.
func (s bulkSettlement) toRead(linked bool) ecoUpdate {
	up := ecoUpdate{readsLinked: linked}
	for _, read := range s.Reads {
		up.edited = append(up.edited, ecoRef{s.owners[read.Ref.Project], read.Ref.Dep})
		up.versions = append(up.versions, read.To)
	}
	return up
}

// updateRead takes the end of a read: the rows choose again, and the queue
// runs the update.
func (m *App) updateRead(msg updateReadMsg) {
	m.readingUpdate = false
	m.unreadNote = readFailureNote(msg.timedOut, msg.failures)
	if m.unreadNote != "" {
		// The update goes ahead without them: once, as the read would
		// otherwise start again for the same packages.
		logReadFailures(msg.timedOut, msg.failures)
		m.readGaveUp = len(m.actionQueue) > 0
	}
	m.refreshRowsKeepingSelection()
}

// takeUnreadNote is what the read before the running update could not
// finish, once.
func (m *App) takeUnreadNote() string {
	note := m.unreadNote
	m.unreadNote = ""
	return note
}

// readFailureNote is the status token for a read that did not finish:
// "needs not checked: Lib.Mid", or "" when it did.
func readFailureNote(timedOut bool, failures []ecosystem.ReadFailure) string {
	var names []string
	for _, f := range failures {
		names = append(names, f.Name)
	}
	switch {
	case len(names) > 0:
		return "needs not checked: " + strings.Join(names, ", ")
	case timedOut:
		return "needs not checked: over " + toolrun.FormatDuration(updateReadLimit)
	}
	return ""
}

// logReadFailures says in the log what was not read, and what that risks.
func logReadFailures(timedOut bool, failures []ecosystem.ReadFailure) {
	for _, f := range failures {
		logging.Warn("Could not read %s to check what the versions to write need: %s; restore may fail (NU1605)", f.Name, logging.RedactCredentials(f.Err.Error()))
	}
	if timedOut {
		logging.Warn("Reading what the versions to write need took over %s; updating without it; restore may fail (NU1605)", toolrun.FormatDuration(updateReadLimit))
	}
}
