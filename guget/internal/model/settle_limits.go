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

// liftLimits settles again, with the packages that limit others at the versions
// s moves them to, when one of those allows more than the installed version: a
// second update would take it. It keeps s when that moves nothing further.
func liftLimits(ws *Workspace, req SettleRequest, rows rowMemo, s Settlement) Settlement {
	for s.anyLimits(rows) {
		after := s.movedProjects(ws)
		again := newLeftOut(ws)
		t := &coupling{ws: ws, sharers: newSharers(ws), definitions: true}
		var lifted []Ref
		further := false
		for _, m := range s.Moves {
			target, ok := after.lifts(m, rows)
			if !ok {
				continue
			}
			lifted, further = append(lifted, m.Ref), further || m.To != target
			for _, user := range t.consumers(m.Ref) {
				again.replace(user.Project, after.of(user).Project)
			}
		}
		if !further {
			break
		}
		next := again.original(settleLower(again.ws, again.request(req), rows))
		if !goesHigher(s, next) || next.breaksLimit(ws, t, lifted) {
			break
		}
		s = next
	}
	return s
}

// lifts reports whether m can go further once the packages that limit it have
// moved, and to which version.
func (c *movedProjects) lifts(m SettledMove, rows rowMemo) (target string, ok bool) {
	row := rows.of(m.Ref, "")
	if !m.Ref.Dependency().Edit.Supported || !c.set.limits(m, row) {
		return "", false
	}
	left := c.of(m.Ref)
	if m.By != nil && m.By.Limit != "" {
		needs := needsOf(left.Project, left.Project.Project, left.Dep, publishedAs(left, m.Own), false)
		return m.Own, !slices.ContainsFunc(needs, func(b ecosystem.Blocker) bool { return b.Limit != "" })
	}
	to := rows.of(left, "").Offer.Update
	return to, to != "" && (row.Offer.Update == "" || ecosystem.Newer(row.Versioning(), to, row.Offer.Update))
}

// breaksLimit reports whether s takes one of refs past what a package allows at
// the version s leaves that at.
func (s *Settlement) breaksLimit(ws *Workspace, t *coupling, refs []Ref) bool {
	after := s.movedProjects(ws)
	return slices.ContainsFunc(s.Moves, func(m SettledMove) bool {
		return m.To != "" && slices.Contains(refs, m.Ref) && slices.ContainsFunc(t.consumers(m.Ref), func(user Ref) bool {
			return SamePackage(user.Project.Ecosystem, user.Dependency().Name, m.Ref.Dependency().Name) && len(limitsOf([]Ref{after.of(user)}, m.To)) > 0
		})
	})
}

// limitLeft is limit, on one of moves, as the update leaves it. It reports false
// when the package that set it moves to a version that allows the move.
func (c *movedProjects) limitLeft(t *coupling, limit Blocker, moves []Move) (Blocker, bool) {
	id := moves[0].Ref.Project.Ecosystem
	if c.set[place{id, limit.Project, nameKey(id, limit.Name)}] == "" {
		return limit, true
	}
	for _, move := range moves {
		for _, user := range t.consumers(move.Ref) {
			for _, left := range limitsOf([]Ref{c.of(user)}, move.To) {
				if left.Project == limit.Project && SamePackage(id, left.Name, limit.Name) {
					return left, true
				}
			}
		}
	}
	return limit, false
}
