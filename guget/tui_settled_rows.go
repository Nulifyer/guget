package main

import (
	"context"
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/model"
	style "github.com/nulifyer/guget/internal/ui/style"
)

// A row first shows its package's own target. What u writes can be lower, or
// nothing, once the packages and projects it shares versions with have had
// their say (model.Settle). That takes too long for the event loop, so each
// row with an update is settled off it, as u settles it, on a copy of what is
// known. The rows then change in place, all at once.

// settledKey is a row of a view: its first declaration, and whether the row
// is of All Projects.
type settledKey struct {
	ref ecoRef
	all bool
}

// settledRow is what u writes for a row: to[i] into its i-th declaration,
// empty where it stays, and what must move with it (model.BlockersOf).
type settledRow struct {
	to    []string
	needs []model.Blocker
}

// settledRows are the rows settled since what is known of the packages last
// changed, and the run that settles more.
type settledRows struct {
	known map[settledKey]settledRow
	// wanted is set while the list may have rows that are not in known.
	wanted bool
	run    int
	cancel context.CancelFunc
}

// rowsSettledMsg ends a run.
type rowsSettledMsg struct {
	run  int
	rows map[settledKey]settledRow
}

// forget drops what was settled: what it was settled from has changed.
func (s *settledRows) forget() {
	s.known = nil
	s.stop()
}

func (s *settledRows) stop() {
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	s.run++
}

// judged is the row with its package's own target, which u starts from.
func (r *ecoRow) judged() *ecoRow {
	if r.own == nil {
		return r
	}
	return &ecoRow{Row: *r.own, refs: r.refs}
}

// settles reports whether u may write something else than the row shows: it
// has an update to write.
func (r *ecoRow) settles() bool {
	return r.State != model.Loading && (r.Update != "" || r.PastHold != "") && !allReadOnly(r.refs)
}

// settled shows what u writes in a row, and reports whether the row changed.
func (r *ecoRow) settled(s settledRow) bool {
	if r.own != nil {
		return false
	}
	own := r.Row
	shown, changed := own.Settled(s.to, s.needs)
	if !changed {
		return false
	}
	// The column keeps the width the row's own target gave it.
	r.ownWidth = style.Width(availableText(&own))
	r.own, r.Row = &own, shown
	return true
}

// showSettled shows in rows what is known of what u writes for them, and
// reports whether one changed.
func (m *App) showSettled(rows []packageRow) (changed bool) {
	all := m.selectedEco() == nil
	for _, row := range rows {
		if row.eco == nil || !row.eco.settles() {
			continue
		}
		if s, ok := m.packages.settled.known[settledKey{row.eco.refs[0], all}]; ok {
			changed = row.eco.settled(s) || changed
		}
	}
	return changed
}

// settleRows starts settling the rows the list shows once every package has
// its answer, in place of a run for rows it no longer shows. The run sends
// what it finds, as the package lookups do: it is no part of what the event
// at hand does.
func (m *App) settleRows() {
	s := &m.packages.settled
	if !s.wanted || m.send == nil || m.eco.loading || slices.ContainsFunc(m.eco.projects, func(p *ecoProject) bool { return p.assessments == nil || slices.Contains(p.stale, true) }) {
		return
	}
	s.wanted = false
	s.stop()
	all := m.selectedEco() == nil
	var rows []*ecoRow
	for _, row := range m.packages.rows {
		if row.eco == nil || row.eco.own != nil || !row.eco.settles() {
			continue
		}
		if _, ok := s.known[settledKey{row.eco.refs[0], all}]; !ok {
			rows = append(rows, row.eco)
		}
	}
	if len(rows) == 0 {
		return
	}
	// Answers are written into these slices as they arrive.
	copies := make(map[*ecoProject]*ecoProject, len(m.eco.projects))
	projects := make([]*ecoProject, len(m.eco.projects))
	for i, p := range m.eco.projects {
		c := *p
		c.assessments, c.stale = slices.Clone(p.assessments), slices.Clone(p.stale)
		projects[i], copies[p] = &c, &c
	}
	type job struct {
		key      settledKey
		refs     []ecoRef
		pastHold bool
		failed   bool
	}
	jobs := make([]job, len(rows))
	for i, r := range rows {
		jobs[i] = job{key: settledKey{r.refs[0], all}, refs: slices.Clone(r.refs), pastHold: r.Update == "",
			failed: r.State == model.Failed || r.State == model.NoCommonVersion}
		for k := range jobs[i].refs {
			jobs[i].refs[k].project = copies[r.refs[k].project]
		}
	}
	ctx, cancel := context.WithCancel(m.ecoContext())
	s.cancel = cancel
	run, every, send := s.run, m.updatesEveryProject(scopeSelected), m.send
	go func() {
		defer cancel()
		msg := rowsSettledMsg{run: run, rows: make(map[settledKey]settledRow, len(jobs))}
		for _, j := range jobs {
			if ctx.Err() != nil {
				return
			}
			if j.failed {
				msg.rows[j.key] = settledRow{to: make([]string, len(j.refs))} // u refuses
				continue
			}
			if row, ok := settleRow(projects, j.refs, keyRequest(every, j.pastHold), j.pastHold); ok {
				msg.rows[j.key] = row
			}
		}
		if ctx.Err() == nil {
			send(msg)
		}
	}()
}

// settleRow is what u writes for the row of refs, among projects, as req asks
// for it; pastHold is set when it goes past the row's hold, which the detail
// panel says can take an edit by hand.
func settleRow(projects []*ecoProject, refs []ecoRef, req model.SettleRequest, pastHold bool) (settledRow, bool) {
	s := settleEco(projects, [][]ecoRef{refs}, req)
	up := s.single(projects, refs, req)
	row := settledRow{to: make([]string, len(refs))}
	if up.waiting != "" || up.loading > 0 || len(s.Moves) != len(refs) {
		return row, false
	}
	if up.unanswered != "" || !pastHold && up.holdRefusal(func(path string) string { return path }) != "" {
		return row, true
	}
	for i, move := range s.Moves {
		row.to[i] = move.To
	}
	if len(up.with) > 0 {
		own := model.NewRow(s.of(s.Moves), "")
		if shown, changed := own.Settled(row.to, nil); changed {
			row.needs = model.BlockersOf(s.workspace, &shown, req.EveryProject)
		}
	}
	return row, true
}

// rowsSettled shows what a run found. The rows keep their places as the sort
// has them, and the cursor its package.
func (m *App) rowsSettled(msg rowsSettledMsg) {
	s := &m.packages.settled
	if msg.run != s.run {
		return // the packages or the view changed since
	}
	s.cancel = nil
	if s.known == nil {
		s.known = map[settledKey]settledRow{}
	}
	for key, row := range msg.rows {
		s.known[key] = row
	}
	if !m.showSettled(m.packages.rows) {
		return
	}
	var selected *ecoRow
	if m.packages.cursor < len(m.packages.rows) {
		selected = m.packages.rows[m.packages.cursor].eco
	}
	top := m.packages.atTop && m.packages.cursor == m.firstSelectableRow()
	m.sortRowsAgain()
	if top {
		m.packages.cursor = m.firstSelectableRow()
	} else if at := slices.IndexFunc(m.packages.rows, func(r packageRow) bool { return r.eco != nil && r.eco == selected }); at >= 0 {
		m.packages.cursor = at
	}
	m.clampOffset()
	offset := m.detail.vp.YOffset()
	m.refreshDetail()
	if m.packages.cursor < len(m.packages.rows) && m.packages.rows[m.packages.cursor].eco == selected {
		m.detail.vp.SetYOffset(offset)
	}
}

// sortRowsAgain sorts the rows the list has, whose updates changed, and counts
// them again for the section rules.
func (m *App) sortRowsAgain() {
	rowsBy := map[ecosystem.ID][]packageRow{}
	var ids []ecosystem.ID
	for _, row := range m.packages.rows {
		if row.eco == nil {
			continue
		}
		if _, ok := rowsBy[row.eco.Ecosystem]; !ok {
			ids = append(ids, row.eco.Ecosystem)
		}
		rowsBy[row.eco.Ecosystem] = append(rowsBy[row.eco.Ecosystem], row)
	}
	for _, id := range ids {
		// Rows alike in every key keep the order they were built in.
		slices.SortFunc(rowsBy[id], func(a, b packageRow) int { return a.eco.built - b.eco.built })
		m.sortedPackageRows(rowsBy[id])
	}
	m.packages.rows = sectionRows(ids, rowsBy)
}
