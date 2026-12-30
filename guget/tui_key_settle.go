package main

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/model"
	ui "github.com/nulifyer/guget/internal/ui"
)

// What u, U, v and Ctrl+U write is settled off the event loop, on copies of
// the projects: with hundreds of projects that takes a second. The action
// waits at the head of the queue meanwhile, as it does while its dependencies
// are read (tui_update_read.go), and goes on with the answer. An answer is
// for the projects it was settled from: once they are loaded again, or esc
// was pressed, it is dropped, and an action still queued settles anew.

// keySettles are the settles that run or wait for their turn.
type keySettles struct {
	// run numbers those whose answer still counts; drop starts a new one.
	run    int
	ctx    context.Context
	cancel context.CancelFunc
	// turn is held by the one that works: a settle cannot be interrupted, so
	// one dropped may still be at it.
	turn chan struct{}
	// waiting is set while the action at the head of the queue waits for its
	// settle, since when.
	waiting bool
	since   time.Time
}

// keyAnswer is what a settle found: what u, U or v write, or Ctrl+U's plan.
type keyAnswer struct {
	one  *singleUpdate
	plan *shownUpdatePlan
	// reads are the moves whose needs were not all read when it was settled.
	reads []ecoUpdate
}

// keySettledMsg ends a settle; then takes its answer.
type keySettledMsg struct {
	run    int
	answer keyAnswer
	then   func(*App, keyAnswer) ui.Effect
}

// settleOffLoop runs settle, and then with its answer on the event loop.
func (m *App) settleOffLoop(settle func() keyAnswer, then func(*App, keyAnswer) ui.Effect) ui.Effect {
	s := &m.settles
	if s.cancel == nil {
		s.ctx, s.cancel = context.WithCancel(m.ecoContext())
	}
	if s.turn == nil {
		s.turn = make(chan struct{}, 1)
	}
	run, ctx, turn := s.run, s.ctx, s.turn
	return func() ui.Event {
		select {
		case turn <- struct{}{}:
		case <-ctx.Done():
			return nil
		}
		defer func() { <-turn }()
		if ctx.Err() != nil {
			return nil
		}
		return keySettledMsg{run, settle(), then}
	}
}

// drop forgets every settle under way.
func (s *keySettles) drop() {
	if s.cancel != nil {
		s.cancel()
	}
	s.run++
	s.ctx, s.cancel, s.waiting = nil, nil, false
}

// settleFirst settles before the action again goes on: again waits at the
// head of the queue, and goOn takes the answer. Where that no longer counts,
// again runs as any queued action does.
func (m *App) settleFirst(again queuedAction, settle func() keyAnswer, goOn func(*App, keyAnswer) ui.Effect) ui.Effect {
	if again.label == "" {
		again.label = again.name
	}
	var answer *keyAnswer
	key, title, read, generation := m.actionKey, m.actionTitle, m.updateRead, m.eco.generation
	run, waits := again.run, again.waits
	again.run = func(m *App) ui.Effect {
		// The history names the key that was pressed.
		wasKey, wasTitle := m.actionKey, m.actionTitle
		m.actionKey, m.actionTitle = key, title
		defer func() { m.actionKey, m.actionTitle, m.updateRead = wasKey, wasTitle, nil }()
		if answer == nil || generation != m.eco.generation {
			return run(m)
		}
		m.updateRead = read
		if len(answer.reads) > 0 && len(unreadMoves(answer.reads, &updateRead{})) == 0 {
			// The background read has them now: what they need counts too.
			return goOn(m, keyAnswer{})
		}
		return goOn(m, *answer)
	}
	again.waits = func(m *App) bool {
		return (answer == nil || generation != m.eco.generation) && waits != nil && waits(m)
	}
	m.actionQueue = append([]queuedAction{again}, m.actionQueue...)
	m.settles.waiting, m.settles.since = true, m.timeNow()
	logging.Debug("Checking the versions %s writes", pressedText(again))
	return m.settleOffLoop(settle, func(m *App, found keyAnswer) ui.Effect {
		m.settles.waiting = false
		answer = &found
		return nil // the queue goes on with it
	})
}

// keySettled takes the end of a settle that was not dropped.
func (m *App) keySettled(msg keySettledMsg) ui.Effect {
	if msg.run != m.settles.run {
		return nil
	}
	return msg.then(m, msg.answer)
}

// stopSettling is esc while the action at the head of the queue waits for its
// settle: nothing is written, and the rest of the queue goes too.
func (m *App) stopSettling() ui.Effect {
	stopped := "■ Stopped " + pressedText(m.actionQueue[0])
	rest := m.queuedNames()
	m.clearActionQueue()
	return m.setStatus(stopped+droppedNote(rest, m.statusRoom()-len(stopped)), false)
}

// pressedText names an action by its key and package: "u vite", "ctrl+u".
func pressedText(a queuedAction) string {
	if a.key == a.name {
		return a.key
	}
	return a.key + " " + a.name
}

// projectCopies are copies of the projects for work off the event loop, which
// writes answers into the originals as they arrive, and each one's copy.
func (m *App) projectCopies() ([]*ecoProject, map[*ecoProject]*ecoProject) {
	projects, copies := make([]*ecoProject, len(m.eco.projects)), make(map[*ecoProject]*ecoProject, len(m.eco.projects))
	for i, p := range m.eco.projects {
		c := *p
		c.assessments, c.stale = slices.Clone(p.assessments), slices.Clone(p.stale)
		projects[i], copies[p] = &c, &c
	}
	return projects, copies
}

// refsAmong are refs with to's project in place of each one's own.
func refsAmong(refs []ecoRef, to map[*ecoProject]*ecoProject) []ecoRef {
	if refs == nil {
		return nil
	}
	out := make([]ecoRef, len(refs))
	for i, ref := range refs {
		out[i] = ecoRef{to[ref.project], ref.index}
	}
	return out
}

func inverted(of map[*ecoProject]*ecoProject) map[*ecoProject]*ecoProject {
	out := make(map[*ecoProject]*ecoProject, len(of))
	for from, to := range of {
		out[to] = from
	}
	return out
}

// among is a settled update, before makeChanges, of to's projects.
func (up ecoUpdate) among(to map[*ecoProject]*ecoProject) ecoUpdate {
	for _, refs := range []*[]ecoRef{&up.edited, &up.picked, &up.with, &up.along, &up.asks, &up.reads, &up.pins, &up.unchanged} {
		*refs = refsAmong(*refs, to)
	}
	scope := make([]*ecoProject, len(up.scope))
	for i, p := range up.scope {
		scope[i] = to[p]
	}
	up.scope = scope
	settled := make(map[ecoRef]model.SettledMove, len(up.settled))
	for ref, move := range up.settled {
		settled[ecoRef{to[ref.project], ref.index}] = move
	}
	up.settled = settled
	return up
}

// settleOne is the settle of req off the event loop.
func (m *App) settleOne(req singleRequest) func() keyAnswer {
	projects, copies := m.projectCopies()
	refs := refsAmong(req.refs, copies)
	req.refs = refs
	reads, relativePath := &m.needsReads, m.relativePath
	return func() keyAnswer {
		one, unread := settleRead(reads, func() (singleUpdate, []ecoUpdate) {
			one := updateOne(projects, req, relativePath).withoutFollowers(refs)
			return one, one.toRead()
		})
		originals := inverted(copies)
		one.ecoUpdate = one.among(originals)
		for i := range unread {
			unread[i] = unread[i].among(originals)
		}
		return keyAnswer{one: &one, reads: unread}
	}
}

// settleShownPlan is the settle of Ctrl+U's plan for rows off the event loop.
func (m *App) settleShownPlan(rows []packageRow) func() keyAnswer {
	projects, copies := m.projectCopies()
	shown, packages := updatePackages(rows)
	for i := range packages {
		packages[i] = refsAmong(packages[i], copies)
	}
	reads, every, all := &m.needsReads, m.updatesEveryProject(scopeSelected), m.eco.projects
	return func() keyAnswer {
		plan, unread := settleRead(reads, func() (shownUpdatePlan, []ecoUpdate) {
			settled := settleEcoPackages(projects, packages, false, every)
			return planShown(shown, settled), []ecoUpdate{settled.toRead()}
		})
		originals := inverted(copies)
		for mp, p := range plan.settled.owners {
			plan.settled.owners[mp] = originals[p]
		}
		plan.settled.projects = all
		for i := range unread {
			unread[i] = unread[i].among(originals)
		}
		return keyAnswer{plan: &plan, reads: unread}
	}
}

// readCount counts the background reads (readRowNeeds), to tell whether one
// was at work during a settle.
type readCount struct{ running, begun atomic.Int64 }

func (c *readCount) begin() { c.running.Add(1); c.begun.Add(1) }
func (c *readCount) end()   { c.running.Add(-1) }

// settleRead settles with everything read of what the result needs, or
// returns what is still unread of it. A background read can bring some of it
// during a settle, which then saw only a part: it settles again.
func settleRead[T any](reads *readCount, settle func() (T, []ecoUpdate)) (T, []ecoUpdate) {
	var last []ecoUpdate
	for {
		begun, running := reads.begun.Load(), reads.running.Load() > 0
		result, needs := settle()
		if len(unreadMoves(needs, &updateRead{})) > 0 {
			return result, needs
		}
		if !running && begun == reads.begun.Load() || last != nil && slices.EqualFunc(needs, last, sameMoves) {
			return result, nil
		}
		last = needs
	}
}

func sameMoves(a, b ecoUpdate) bool {
	return slices.Equal(a.edited, b.edited) && slices.Equal(a.versions, b.versions)
}

// unreadUpdate is moves whose needs one adapter has not read.
type unreadUpdate struct {
	reader      ecosystem.UpdateReader
	moves       []ecosystem.PlannedMove
	prereleases bool
}

// unreadMoves are the moves of ups whose needs are not read, less those done
// failed to read.
func unreadMoves(ups []ecoUpdate, done *updateRead) []*unreadUpdate {
	var reads []*unreadUpdate
	for _, up := range ups {
		planned := plannedMoves(up)
		for i, ref := range up.edited {
			reader, ok := ref.project.adapter.(ecosystem.UpdateReader)
			if !ok || done.skips(planned[i]) {
				continue
			}
			policy := ref.project.updateTarget
			var r *unreadUpdate
			for _, known := range reads {
				if known.reader == reader && known.prereleases == policy.AlwaysPrerelease() {
					r = known
				}
			}
			if r == nil {
				r = &unreadUpdate{reader: reader, prereleases: policy.AlwaysPrerelease()}
				reads = append(reads, r)
			}
			r.moves = append(r.moves, planned[i])
		}
	}
	return slices.DeleteFunc(reads, func(r *unreadUpdate) bool { return !r.reader.Unread(r.moves, r.prereleases) })
}

// settlingText is the running line's word for the settle, or "" while it is
// too short to say so (savingNoticeDelay).
func (m *App) settlingText() string {
	if !m.settles.waiting || m.timeNow().Sub(m.settles.since) < savingNoticeDelay || len(m.actionQueue) == 0 {
		return ""
	}
	return " checking versions for " + strings.TrimSpace(m.actionQueue[0].label) + "..."
}
