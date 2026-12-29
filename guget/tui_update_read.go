package main

import (
	"context"
	"errors"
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
	moves    []ecosystem.PlannedMove
	failures []ecosystem.ReadFailure
	read     *updateRead
}

// updateRead is what was read for one press of a key, over all its reads.
type updateRead struct {
	movesRead
	// timedOut ends the reading: the update goes ahead.
	timedOut bool
}

// readForUpdate starts reading what ups need before they are written, and
// puts again at the head of the queue, to run when the read ends. It
// reports false when there is nothing to read, and the caller goes ahead,
// taking unreadNote for what the reads could not finish.
func (m *App) readForUpdate(ups []ecoUpdate, again queuedAction) (ui.Effect, bool) {
	done := m.updateRead
	if done == nil {
		done = &updateRead{}
	}
	m.unreadNote = readFailureNote(done.timedOut, done.failures)
	if done.timedOut {
		return nil, false
	}
	type read struct {
		reader      ecosystem.UpdateReader
		moves       []ecosystem.PlannedMove
		prereleases bool
	}
	var reads []*read
	for _, up := range ups {
		planned := plannedMoves(up)
		for i, ref := range up.edited {
			reader, ok := ref.project.adapter.(ecosystem.UpdateReader)
			if !ok || done.skips(planned[i]) {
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
			r.moves = append(r.moves, planned[i])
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
	run := again.run
	again.run = func(m *App) ui.Effect {
		m.updateRead = done
		defer func() { m.updateRead = nil }()
		return run(m)
	}
	m.actionQueue = append([]queuedAction{again}, m.actionQueue...)
	logging.Debug("Reading the dependencies of the versions to write")
	ctx := m.ecoContext()
	return func() ui.Event {
		ctx, cancel := context.WithTimeout(ctx, updateReadLimit)
		defer cancel()
		msg := updateReadMsg{read: done}
		for _, r := range unread {
			msg.moves = append(msg.moves, r.moves...)
			msg.failures = append(msg.failures, r.reader.ReadForUpdate(ctx, r.moves, r.prereleases)...)
		}
		msg.timedOut = errors.Is(ctx.Err(), context.DeadlineExceeded)
		return msg
	}, true
}

// toRead is the update as readForUpdate takes it: its moves before they were
// lowered to settle, as reading may show those fit after all.
func (up *ecoUpdate) toRead() []ecoUpdate {
	return []ecoUpdate{{edited: up.reads, versions: up.readVersions}}
}

// toRead is ecoUpdate.toRead of an update of many packages.
func (s bulkSettlement) toRead() ecoUpdate {
	var up ecoUpdate
	for _, read := range s.Reads {
		up.edited = append(up.edited, ecoRef{s.owners[read.Ref.Project], read.Ref.Dep})
		up.versions = append(up.versions, read.To)
	}
	return up
}

// updateReadEnded takes the end of a read: the rows choose again, and the
// queue runs the update, which reads what it now chooses instead.
func (m *App) updateReadEnded(msg updateReadMsg) {
	m.readingUpdate = false
	msg.read.timedOut = msg.timedOut
	logReadFailures(msg.timedOut, msg.read.add(msg.moves, msg.failures))
	m.packages.needs.checked = nil // it may have read what failed before
	m.refreshRowsKeepingSelection()
}

// takeUnreadNote is what the reads before the running update could not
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
