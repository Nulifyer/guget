package model

import (
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// A row's limits are those of the installed packages. An update that moves one
// of these can leave another limit, or none.

// movesOf is what s moves, by package and project.
func (s *Settlement) movesOf(ws *Workspace) moveSet {
	t := &coupling{ws: ws, sharers: newSharers(ws), definitions: true}
	set := moveSet{}
	for _, moves := range [][]SettledMove{s.Moves, s.Also} {
		for _, m := range moves {
			if m.To != "" && !m.Along {
				t.set(set, m.Ref, m.To)
			}
		}
	}
	return set
}

// movesIn is the ecosystem.Project.Moved of the projects of id for set.
func (set moveSet) movesIn(id ecosystem.ID) *ecosystem.Moves {
	return &ecosystem.Moves{To: func(manifest, name string) string { return set[place{id, manifest, nameKey(id, name)}] }}
}

// limits reports whether set moves a package that limits m, whose row is row.
func (set moveSet) limits(m SettledMove, row Row) bool {
	id := m.Ref.Project.Ecosystem
	moves := func(b Blocker) bool { return b.Limit != "" && set[place{id, b.Project, nameKey(id, b.Name)}] != "" }
	return m.By != nil && moves(*m.By) || slices.ContainsFunc(row.Limits, moves)
}

// anyLimits reports whether another package limits one of s.Moves.
func (s *Settlement) anyLimits(rows rowMemo) bool {
	return slices.ContainsFunc(s.Moves, func(m SettledMove) bool {
		return m.By != nil && m.By.Limit != "" || len(rows.of(m.Ref, "").Limits) > 0
	})
}

// movedProjects are copies of projects with ecosystem.Project.Moved for set.
type movedProjects struct {
	set    moveSet
	moves  map[ecosystem.ID]*ecosystem.Moves
	copies map[*Project]*Project
}

func (s *Settlement) movedProjects(ws *Workspace) *movedProjects {
	return &movedProjects{set: s.movesOf(ws), moves: map[ecosystem.ID]*ecosystem.Moves{}, copies: map[*Project]*Project{}}
}

func (c *movedProjects) of(ref Ref) Ref {
	if c.copies[ref.Project] == nil {
		id, next := ref.Project.Ecosystem, *ref.Project
		if c.moves[id] == nil {
			c.moves[id] = c.set.movesIn(id)
		}
		next.Moved = c.moves[id]
		c.copies[ref.Project] = &next
	}
	return Ref{c.copies[ref.Project], ref.Dep}
}

// limitsAfter sets the Limits and Over of s.Moves.
func (s *Settlement) limitsAfter(ws *Workspace, rows rowMemo) {
	if !s.anyLimits(rows) {
		return
	}
	after := s.movedProjects(ws)
	for i := range s.Moves {
		m := &s.Moves[i]
		row := rows.of(m.Ref, "")
		if len(row.Limits) > 0 && after.set.limits(*m, row) {
			row = rows.of(after.of(m.Ref), "")
		}
		m.Limits, m.Over = row.Limits, row.Offer.Capped
	}
}
