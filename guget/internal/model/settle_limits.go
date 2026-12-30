package model

import (
	"cmp"
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/updates"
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

// limitsAfter sets the Limits and Over of s.Moves. judged are those a package
// limits only once it has moved.
func (s *Settlement) limitsAfter(ws *Workspace, rows rowMemo, judged map[Ref]bool) {
	if len(judged) == 0 && !s.anyLimits(rows) {
		return
	}
	after := s.movedProjects(ws)
	for i := range s.Moves {
		m := &s.Moves[i]
		row := rows.of(m.Ref, "")
		if judged[m.Ref] || len(row.Limits) > 0 && after.set.limits(*m, row) {
			row = rows.of(after.of(m.Ref), "")
		}
		m.Limits, m.Over = row.Limits, row.Offer.Capped
	}
}

// liftLimits settles again, with the packages that limit others at the versions
// s moves them to, when one of those allows more than the installed version: a
// second update would take it. It keeps s when that moves nothing further. What
// then goes past another limit is for limiting to settle.
func liftLimits(ws *Workspace, req SettleRequest, rows rowMemo, s Settlement) Settlement {
	for s.anyLimits(rows) {
		after := s.movedProjects(ws)
		again := newLeftOut(ws)
		t := &coupling{ws: ws, sharers: newSharers(ws), definitions: true}
		further := false
		for _, m := range s.Moves {
			target, ok := after.lifts(m, rows)
			if !ok {
				continue
			}
			further = further || m.To != target
			for _, user := range t.consumers(m.Ref) {
				again.replace(user.Project, after.of(user).Project)
			}
		}
		if !further {
			break
		}
		next := again.original(settleLower(again.ws, again.request(req), rows))
		if !goesHigher(s, next) {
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

// limiting settles an update so that no package it moves ends at a version
// that allows another one only below the version that one ends at.
type limiting struct {
	ws   *Workspace
	req  SettleRequest
	rows rowMemo
	// judged are the declarations that stop below what a package allows at
	// its new version, and tried those with that version.
	judged map[Ref]bool
	tried  map[overLimit]bool
	// moved is set once a declaration was judged by moves of others, which the
	// update may then no longer make.
	moved bool
	// refused are the versions left out for allowing too little, stay the
	// declarations that then move nowhere, and why has the reason of each.
	refused []tooNew
	stay    map[Ref]bool
	why     map[Ref]*Blocker
}

// overLimit is ref, which the update leaves at version at, past what by, a
// package it moves, then allows.
type overLimit struct {
	ref Ref
	at  string
	by  Blocker
}

// settle is s without its overLimits. The package limited stops below the
// limit. One installed past it stays, as no update moves it down, and the one
// that limits it takes the newest version that allows it.
func (l *limiting) settle(s Settlement) Settlement {
	first := s
	if l.req.Needs == HoldBack {
		s = liftLimits(l.ws, l.req, l.rows, s)
		l.moved = goesHigher(first, s)
	}
	s, fits := l.lower(s)
	for fits && l.moved {
		// Where the limits ended was not known when these were judged.
		next, ok := l.lower(l.again(&s, s.movedProjects(l.ws)))
		if !ok || !goesHigher(s, next) {
			break
		}
		s = next
	}
	for i := range s.Moves {
		m, was := &s.Moves[i], first.Moves[i]
		by := l.why[m.Ref]
		if by == nil || m.To == was.To {
			continue
		}
		if l.req.Needs == AddNeeded && m.To == "" {
			return first.stopped(by)
		}
		m.Own, m.Why, m.By, m.With, m.Package = was.Own, WhyNeeds, by, Ref{}, ""
	}
	return s
}

// lower settles s again until it has no overLimits, and reports whether it got
// there.
func (l *limiting) lower(s Settlement) (_ Settlement, ok bool) {
	for s.Stop == nil && s.Waiting == "" {
		after := s.movedProjects(l.ws)
		over := l.over(&s, after)
		t := &coupling{ws: l.ws, sharers: newSharers(l.ws), definitions: true}
		refused := false
		for _, o := range over {
			if o.at == CurrentVersion(o.ref) || l.tried[o] || len(l.limitsBy(after.of(o.ref), CurrentVersion(o.ref), o.by)) > 0 {
				refused = l.refuse(t, after.set, o) || refused
			}
		}
		if !refused {
			for _, o := range over {
				if l.tried[o] {
					continue
				}
				if l.tried == nil {
					l.tried = map[overLimit]bool{}
				}
				l.tried[o], refused = true, true
				l.judge(t, o.ref)
			}
		}
		if !refused {
			return s, len(over) == 0
		}
		s = l.again(&s, after)
	}
	return s, false
}

// stopped is s, of an update that adds what it needs, when nothing meets need.
func (s Settlement) stopped(need *Blocker) Settlement {
	moves := slices.Clone(s.Moves)
	for i := range moves {
		if m := &moves[i]; m.To != "" {
			m.To, m.Along, m.Why, m.By = "", false, WhyNeeds, need
		}
	}
	return Settlement{Moves: moves, Stop: need, Linked: s.Linked}
}

// again settles the update without the versions refused, and with the judged
// declarations limited as after has them.
func (l *limiting) again(s *Settlement, after *movedProjects) Settlement {
	l.moved = true
	t := &coupling{ws: l.ws, sharers: newSharers(l.ws), definitions: true}
	for _, m := range s.Moves {
		// One that a move lets go further stays judged by that.
		if row := l.rows.of(m.Ref, ""); m.To != "" && len(row.Limits) > 0 && (row.Offer.Update == "" || ecosystem.Newer(row.Versioning(), m.To, row.Offer.Update)) {
			l.judge(t, m.Ref)
		}
	}
	left := newLeftOut(l.ws)
	left.add(l.refused)
	for ref := range l.stay {
		left.put(ref.Project, withoutNewer(left.copy(ref)).Project)
	}
	for ref := range l.judged {
		next := *left.copy(ref).Project
		next.Moved = after.of(ref).Project.Moved
		left.put(ref.Project, &next)
	}
	req := left.request(l.req)
	next := settleLower(left.ws, req, l.rows)
	if req.Needs == HoldBack {
		next = liftLimits(left.ws, req, l.rows, next)
	}
	return left.original(next)
}

// judge marks ref, and what shares its version, as judged.
func (l *limiting) judge(t *coupling, ref Ref) {
	if l.judged == nil {
		l.judged = map[Ref]bool{}
	}
	for _, user := range t.consumers(ref) {
		l.judged[user] = true
	}
}

// put has next stand for project, in place of an earlier copy.
func (l *leftOut) put(project, next *Project) {
	was := cmp.Or(l.copies[project], project)
	l.ws.Projects[slices.Index(l.ws.Projects, was)] = next
	l.copies[project], l.of[next] = next, project
}

// over are the overLimits of s, whose moves after has. A pair that did not
// work together before the update is none of them.
func (l *limiting) over(s *Settlement, after *movedProjects) []overLimit {
	capped := map[string]bool{}
	for _, p := range l.ws.Projects {
		ub, ok := p.Adapter.(ecosystem.UpperBounder)
		if !ok || p.Imported || len(after.set) == 0 {
			continue
		}
		for i, d := range p.Dependencies {
			if to := after.set[placeOf(p, d.Name)]; to != "" {
				for _, name := range ub.UpperBounded(p.Project, i, publishedAs(Ref{p, i}, to)) {
					capped[PackageKey(p.Ecosystem, name)] = true
				}
			}
		}
	}
	if l.moved {
		for _, m := range s.Moves {
			if m.To != "" {
				capped[PackageKey(m.Ref.Project.Ecosystem, m.Ref.Dependency().Name)] = true
			}
		}
	}
	if len(capped) == 0 {
		return nil
	}
	var out []overLimit
	for _, p := range l.ws.Projects {
		if _, ok := p.Adapter.(ecosystem.UpperBounder); !ok || p.Imported {
			continue
		}
		for i, d := range p.Dependencies {
			ref := Ref{p, i}
			if !capped[PackageKey(p.Ecosystem, d.Name)] {
				continue
			}
			at := cmp.Or(after.set[placeOf(p, d.Name)], CurrentVersion(ref))
			for _, by := range limitsOf([]Ref{after.of(ref)}, at) {
				to := after.set[place{p.Ecosystem, by.Project, nameKey(p.Ecosystem, by.Name)}]
				if (to != "" && sameVersion(p.Adapter.Versioning(), to, by.Requested) || to == "" && l.moved && !by.OwnPin()) && len(l.limitsBy(ref, CurrentVersion(ref), by)) == 0 {
					out = append(out, overLimit{ref, at, by})
				}
			}
		}
	}
	return out
}

// limitsBy are the limits on ref at version by the package by names.
func (l *limiting) limitsBy(ref Ref, version string, by Blocker) []Blocker {
	return slices.DeleteFunc(limitsOf([]Ref{ref}, version), func(b Blocker) bool {
		return b.Project != by.Project || !SamePackage(ref.Project.Ecosystem, b.Name, by.Name)
	})
}

// refuse leaves out the versions of the package o.by names, from the one it
// moves to down to the newest that allows o, or that o is at when that package
// stays. It reports false when they already were.
func (l *limiting) refuse(t *coupling, set moveSet, o overLimit) bool {
	id := o.ref.Project.Ecosystem
	var by Ref
	for _, p := range l.ws.Projects {
		if p.Ecosystem == id && p.Manifest == o.by.Project {
			if at := slices.IndexFunc(p.Dependencies, func(d ecosystem.Dependency) bool { return SamePackage(id, d.Name, o.by.Name) }); at >= 0 {
				by = Ref{p, at}
			}
		}
	}
	if by.Project == nil || l.stay[by] {
		return false
	}
	to := set[placeOf(by.Project, by.Dependency().Name)]
	if to == "" {
		for _, user := range t.consumers(o.ref) {
			l.refused = append(l.refused, tooNew{ref: user, versions: []string{o.at}, by: o.by})
		}
		return o.at != CurrentVersion(o.ref)
	}
	if l.why == nil {
		l.why, l.stay = map[Ref]*Blocker{}, map[Ref]bool{}
	}
	why := &Blocker{Name: o.ref.Dependency().Name, Requested: o.at, Limit: o.by.Limit, Asks: o.by.Requested, Project: o.ref.Project.Manifest}
	if at := CurrentVersion(o.ref); !l.tried[o] {
		why.Requested = at
	}
	users := t.consumers(by)
	lowers := !(SettledMove{Ref: by, To: to}).NeedsYes() || l.req.IncludePinned
	for _, user := range users {
		if l.why[user] == nil {
			l.why[user] = why
		}
		lowers = lowers && updates.PolicyOrDefault(string(user.Project.Policy)).ChecksCompatibility()
	}
	if !lowers {
		for _, user := range users {
			l.stay[user] = true
		}
		return true
	}
	fits := func(version string) bool {
		only := moveSet{}
		t.set(only, by, version)
		project := *o.ref.Project
		project.Moved = only.movesIn(id)
		return len(l.limitsBy(Ref{&project, o.ref.Dep}, why.Requested, o.by)) == 0
	}
	versions := []string{to}
	v, at := by.Project.Adapter.Versioning(), CurrentVersion(by)
	if a := by.Assessment(); a != nil {
		for _, pv := range a.Versions { // newest first
			if !ecosystem.Newer(v, to, pv.Version) || at != "" && !ecosystem.Newer(v, pv.Version, at) || pv.Compat.Disqualifies() {
				continue
			}
			if fits(pv.Version) {
				break
			}
			versions = append(versions, pv.Version)
		}
	}
	for _, user := range users {
		l.refused = append(l.refused, tooNew{ref: user, versions: versions, by: *why})
	}
	return true
}
