package main

import (
	"context"
	"errors"
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/logging"
)

// What a new version needs through packages nothing declares can keep u below
// it (tui_update_read.go). Once NuGet has every answer and the rows are
// settled, those needs are read in the background with the reading list uses
// (readNeedsOf): first for the rows shown, then for the rest of the workspace.
// The rows shown then change once, all together. The reads take a share of the
// requests a source gets (ecosystem.WithBackground), and one goroutine.

// rowNeeds is what the background read found since the projects were loaded.
type rowNeeds struct {
	run    int
	cancel context.CancelFunc
	// checked are the rows it covered, and notes what it could not read for
	// them (readFailureNote).
	checked map[settledKey]bool
	notes   map[settledKey]string
	// failed are the packages not to ask for again before the next load.
	failed *ecosystem.FailedReads
	// logged are those the log names, once whatever is loaded since.
	logged map[string]bool
	// rest is set once the rows of the whole workspace are covered.
	rest bool
}

// rowNeedsReadMsg ends the read of one batch of rows.
type rowNeedsReadMsg struct {
	run, settledRun int
	// covered are the batch's rows with what was not read, and rows, of those
	// that had something to read, what u writes now.
	covered  map[settledKey]string
	rows     map[settledKey]settledRow
	failures []ecosystem.ReadFailure
	rest     bool
}

// reset stops the read and forgets it: a load replaces the projects.
func (n *rowNeeds) reset() {
	if n.cancel != nil {
		n.cancel()
	}
	*n = rowNeeds{run: n.run + 1, logged: n.logged}
}

// readRowNeeds starts reading what the settled rows of the list need, or else
// what the others of the workspace do, unless a read runs or the answers are
// still to come (needsAnswers). Their arrival settles the rows again.
func (m *App) readRowNeeds() {
	n := &m.packages.needs
	if n.cancel != nil || m.send == nil || m.eco.loading || slices.ContainsFunc(m.eco.batches, needsAnswers) || !slices.ContainsFunc(m.eco.projects, readsNeeds) {
		return
	}
	all := m.selectedEco() == nil
	var rows []*ecoRow
	for _, row := range m.packages.rows {
		if row.eco == nil || !readsNeeds(row.eco.project()) {
			continue
		}
		key := settledKey{row.eco.refs[0], all}
		if s, ok := m.packages.settled.known[key]; ok && len(s.reads.edited) > 0 && !n.checked[key] {
			rows = append(rows, row.eco.judged())
		}
	}
	rest := len(rows) == 0
	if rest && n.rest {
		return
	}
	if n.failed == nil {
		n.failed = &ecosystem.FailedReads{}
	}
	projects, jobs := m.settleJobs(rows, all)
	for i := range jobs {
		jobs[i].reads = m.packages.settled.known[jobs[i].key].reads
	}
	originals := make(map[*ecoProject]*ecoProject, len(projects))
	for i, p := range projects {
		originals[p] = m.eco.projects[i]
	}
	ctx, cancel := context.WithCancel(ecosystem.WithFailedReads(ecosystem.WithBackground(m.ecoContext()), n.failed))
	n.cancel = cancel
	msg := rowNeedsReadMsg{run: n.run, settledRun: m.packages.settled.run, rest: rest || all && m.eco.filter == ""}
	every, prereleases, send := rest || all, m.updateTarget.AlwaysPrerelease(), m.send
	m.needsReads.begin()
	go func() {
		defer m.needsReads.end()
		defer cancel()
		if rest {
			jobs = needsJobs(projects, originals)
		}
		msg.read(ctx, projects, jobs, every, prereleases)
		if ctx.Err() == nil {
			for key, row := range msg.rows {
				msg.rows[key] = row.among(originals)
			}
			send(msg)
		}
	}()
}

// needsAnswers reports whether the adapter of b reads needs and may not know
// every package yet. The rows can all have an answer before that, from the load
// before or without its advisories, but Unread would find nothing to read.
func needsAnswers(b *assessBatch) bool {
	_, reads := b.adapter.(ecosystem.UpdateReader)
	return reads && !b.done
}

// readsNeeds reports whether u may read more before it writes in p.
func readsNeeds(p *ecoProject) bool {
	_, reads := p.adapter.(ecosystem.UpdateReader)
	return reads
}

// needsJobs are the rows of All Projects with an update whose needs u reads.
func needsJobs(projects []*ecoProject, originals map[*ecoProject]*ecoProject) []settleJob {
	var jobs []settleJob
	for _, rows := range packageListRows(projects, projects, true, "") {
		for _, row := range rows {
			if r := row.eco; readsNeeds(r.project()) && r.settles() && row.err == nil {
				jobs = append(jobs, settleJob{key: settledKey{ecoRef{originals[r.refs[0].project], r.refs[0].index}, true}, refs: r.refs, pastHold: r.Update == ""})
			}
		}
	}
	return jobs
}

// read reads what jobs need, and settles again those that had something to
// read.
func (msg *rowNeedsReadMsg) read(ctx context.Context, projects []*ecoProject, jobs []settleJob, every, prereleases bool) {
	oneByOne := func(n int, do func(int)) {
		for i := 0; i < n && ctx.Err() == nil; i++ {
			do(i)
		}
	}
	reads := func(j settleJob) ecoUpdate {
		_, up := settleKeyed(projects, j.refs, keyRequest(every, j.pastHold), false)
		return up.toRead()[0]
	}
	msg.covered, msg.rows = map[settledKey]string{}, map[settledKey]settledRow{}
	var unread []settleJob
	oneByOne(len(jobs), func(i int) {
		msg.covered[jobs[i].key] = ""
		up := jobs[i].reads
		if len(up.edited) == 0 {
			up = reads(jobs[i])
		}
		if len(up.edited) > 0 && up.edited[0].project.adapter.(ecosystem.UpdateReader).Unread(plannedMoves(up), prereleases) {
			unread = append(unread, jobs[i])
		}
	})
	if len(unread) == 0 || ctx.Err() != nil {
		return
	}
	limited, cancel := context.WithTimeout(ctx, updateReadLimit)
	defer cancel()
	failures := readNeedsOf(limited, prereleases, len(unread), oneByOne, func(i int) ecoUpdate { return reads(unread[i]) })
	timedOut := errors.Is(limited.Err(), context.DeadlineExceeded)
	msg.failures = slices.Concat(failures...)
	oneByOne(len(unread), func(i int) {
		j := unread[i]
		msg.covered[j.key] = readFailureNote(timedOut, failures[i])
		if row, ok := settleRow(projects, j.refs, keyRequest(every, j.pastHold), j.pastHold); ok {
			msg.rows[j.key] = row
		}
	})
}

// rowNeedsRead shows what a batch found, and starts the next.
func (m *App) rowNeedsRead(msg rowNeedsReadMsg) {
	n := &m.packages.needs
	if msg.run != n.run {
		return // the projects were loaded again
	}
	n.cancel = nil
	n.rest = n.rest || msg.rest
	if n.checked == nil {
		n.checked = map[settledKey]bool{}
	}
	if n.notes == nil {
		n.notes = map[settledKey]string{}
	}
	if n.logged == nil {
		n.logged = map[string]bool{}
	}
	for key, note := range msg.covered {
		n.checked[key], n.notes[key] = true, note
	}
	for _, f := range msg.failures {
		if !n.logged[f.Name] {
			n.logged[f.Name] = true
			logging.Warn("%s", unreadNeedWarning(ecosystem.NuGet, f.Name, errors.New(logging.RedactCredentials(f.Err.Error()))))
		}
	}
	s := &m.packages.settled
	if len(msg.rows) > 0 {
		if msg.settledRun == s.run && s.known != nil {
			for key, row := range msg.rows {
				s.known[key] = row
			}
			m.showSettledAgain()
		} else {
			// The packages or the view changed since: settleRows settles these
			// with what was read.
			for key := range msg.rows {
				delete(s.known, key)
			}
			s.wanted = true
		}
		m.detailRow, m.detailUpdates = nil, nil
		offset := m.detail.vp.YOffset()
		m.refreshDetail()
		m.detail.vp.SetYOffset(offset)
	}
	m.readRowNeeds()
}
