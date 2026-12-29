package model

import (
	"cmp"
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/updates"
)

// tooNew are versions the project of ref cannot take: they need by, which the
// update does not meet. ref is the declaration that moves, or the user of its
// entry in the project by is about.
type tooNew struct {
	ref      Ref
	versions []string
	by       Blocker
}

// Settle decides which version each declaration in scope moves to, and why
// one stays. It reads the rows alone. A package takes its targets with
// ChooseUpdate; the declarations of other projects that take their version
// from an entry it writes are weighed too, in scope or not. Packages that
// share a definition then get one version (SettleShared), and a move that
// needs another package goes ahead only when the update moves that one far
// enough (SettleBulk), or takes that one along (AddNeeded). One for which
// neither holds moves to the newest version that does without, unless it goes
// past a pin or a hold without IncludePinned. A package a source did not answer for stays in every
// project, and so does an entry with a user, in scope or not, whose source
// failed. With IgnoreNeeds the versions picked are only checked against the
// declarations in scope. An update of some projects also says what the others
// need for it (Settlement.Passed), and one of versions picked what no source
// has for them.
func Settle(ws *Workspace, req SettleRequest) Settlement {
	s := settleLower(ws, req)
	if req.Needs == IgnoreNeeds || !req.EveryProject && req.Needs != AddNeeded {
		s.passLinked(ws, req)
	}
	return s
}

// passLinked sets s.Passed for an update that does not add what it needs.
func (s *Settlement) passLinked(ws *Workspace, req SettleRequest) {
	t := &coupling{ws: ws, sharers: newSharers(ws), definitions: true}
	var all []Move
	of := make([][]Move, len(req.Packages))
	for _, m := range s.Moves {
		if m.To != "" && !m.Along {
			move := Move{m.Ref, m.To}
			all = append(all, move)
			if _, ok := m.Ref.Project.Adapter.(ecosystem.LinkedBlockers); ok {
				of[m.Of] = append(of[m.Of], move)
			}
		}
	}
	for i, moves := range of {
		for _, need := range t.passedBy(moves, all, i) {
			if need.Lack != "" || !req.EveryProject {
				s.Passed = append(s.Passed, need)
			}
		}
	}
	if req.Needs == IgnoreNeeds {
		s.Reads = all
	}
}

// settleLower is Settle without what linked projects need.
func settleLower(ws *Workspace, req SettleRequest) Settlement {
	rows := rowMemo{}
	first := settleOnce(ws, req, rows)
	s, left := first, newLeftOut(ws)
	var past []tooNew
	for left.add(s.tooNew) {
		past = append(past, s.tooNew...)
		s = left.original(settleOnce(left.ws, left.request(req), rows))
	}
	if len(past) == 0 {
		return first
	}
	for i := range s.Moves {
		m, was := &s.Moves[i], first.Moves[i]
		m.Own, m.Bound = was.Own, was.Bound
		at := slices.IndexFunc(past, func(p tooNew) bool {
			return p.ref == m.Ref || SamePackage(m.Ref.Project.Ecosystem, p.ref.Dependency().Name, m.Ref.Dependency().Name) && SharesEntry(p.ref, m.Ref)
		})
		switch {
		case m.To == "" && was.To == "" && was.Why != WhyNothing:
			if req.Needs == AddNeeded && was.Why == WhyNeeds {
				return first // no version fits: the update stops there
			}
			*m = was
		case m.To != "" && m.To != m.Own && at >= 0:
			m.Why, m.By, m.With, m.Package = WhyNeeds, &past[at].by, Ref{}, ""
		}
	}
	if s.Stop != nil || s.Waiting != "" {
		return first
	}
	for _, o := range first.Outside {
		key := VersionDefinition(o.Ref.Project.Ecosystem, o.Ref.Dependency())
		if !slices.ContainsFunc(s.Outside, func(m SettledMove) bool { return m.Ref == o.Ref }) &&
			!slices.ContainsFunc(s.Moves, func(m SettledMove) bool {
				return m.To != "" && VersionDefinition(m.Ref.Project.Ecosystem, m.Ref.Dependency()) == key
			}) {
			s.Outside = append(s.Outside, o)
		}
	}
	return s
}

// leftOut is a workspace with versions marked as ones projects cannot use.
type leftOut struct {
	ws *Workspace
	// copies are the projects of ws by the ones they stand for, and of the
	// other way around.
	copies, of map[*Project]*Project
}

func newLeftOut(ws *Workspace) *leftOut {
	return &leftOut{ws: &Workspace{Projects: slices.Clone(ws.Projects)}, copies: map[*Project]*Project{}, of: map[*Project]*Project{}}
}

// add marks the versions of past, and reports whether one was not yet.
func (l *leftOut) add(past []tooNew) (added bool) {
	for _, p := range past {
		at := l.copy(p.ref)
		without, ok := withoutVersions(at, p.versions...)
		if !ok {
			continue
		}
		added = true
		l.ws.Projects[slices.Index(l.ws.Projects, at.Project)] = without.Project
		l.copies[p.ref.Project], l.of[without.Project] = without.Project, p.ref.Project
	}
	return added
}

func (l *leftOut) copy(ref Ref) Ref {
	return Ref{cmp.Or(l.copies[ref.Project], ref.Project), ref.Dep}
}

func (l *leftOut) request(req SettleRequest) SettleRequest {
	packages := make([][]Ref, len(req.Packages))
	for i, refs := range req.Packages {
		for _, ref := range refs {
			packages[i] = append(packages[i], l.copy(ref))
		}
	}
	req.Packages = packages
	return req
}

// original is s, settled in l, with the declarations of the workspace itself.
func (l *leftOut) original(s Settlement) Settlement {
	back := func(ref *Ref) {
		if ref.Project != nil {
			ref.Project = cmp.Or(l.of[ref.Project], ref.Project)
		}
	}
	for _, moves := range [][]SettledMove{s.Moves, s.Outside, s.Also} {
		for i := range moves {
			back(&moves[i].Ref)
			back(&moves[i].With)
			if c := moves[i].Cap; c != nil {
				back(&c.Ref)
				back(&c.By)
			}
		}
	}
	for i := range s.Reads {
		back(&s.Reads[i].Ref)
	}
	for i := range s.tooNew {
		back(&s.tooNew[i].ref)
	}
	return s
}

// userIn is the user of ref's entry or definition in the project need is about,
// and whether ref can move to an older version than to for it: the project's
// policy minds what a version works with, and to is not past a pin or a hold,
// unless the update takes those along (pastHolds).
func (t *coupling) userIn(ref Ref, to string, need Blocker) (Ref, bool) {
	users := t.consumers(ref)
	user := ref
	if at := slices.IndexFunc(users, func(u Ref) bool { return u.Project.Manifest == need.Project && !u.Project.Imported }); at >= 0 && !need.Stays {
		user = users[at]
	}
	return user, !need.Shares && (t.pastHolds || !(SettledMove{Ref: ref, To: to}).NeedsYes()) && updates.PolicyOrDefault(string(user.Project.Policy)).ChecksCompatibility()
}

// atOrPast are to, the versions of ref newer than it, so that the choice only
// goes down, and those between the one ref is at and to that refuses says
// cannot be taken.
func atOrPast(ref Ref, to string, refuses func(ecosystem.PublishedVersion) bool) []string {
	a := ref.Assessment()
	if a == nil {
		return nil
	}
	var out []string
	v, at := ref.Project.Adapter.Versioning(), CurrentVersion(ref)
	for _, pv := range a.Versions {
		if !ecosystem.Newer(v, to, pv.Version) || (at == "" || ecosystem.Newer(v, pv.Version, at)) && !pv.Compat.Disqualifies() && refuses(pv) {
			out = append(out, pv.Version)
		}
	}
	return out
}

// tooNewInBulk are the versions that keep refs[k] from moving to moves[k].To,
// for each k that held[k] holds back. One that waits for another such move is
// left until that one has its version.
func tooNewInBulk(ws *Workspace, sharers *sharers, refs []Ref, moves []BulkMove, held []*Blocker, req SettleRequest) []tooNew {
	t := &coupling{ws: ws, sharers: sharers, definitions: true, pastHolds: req.IncludePinned}
	var sets map[place][]int
	// setters reports whether is holds for one of the moves of the package
	// need names, in its project.
	setters := func(id ecosystem.ID, need Blocker, is func(j int) bool) bool {
		if sets == nil {
			sets = map[place][]int{}
			for j, move := range moves {
				for _, project := range move.Projects {
					at := place{move.Ecosystem, project, nameKey(move.Ecosystem, move.Package)}
					sets[at] = append(sets[at], j)
				}
			}
		}
		return slices.ContainsFunc(sets[place{id, need.Project, nameKey(id, need.Name)}], is)
	}
	lowers := func(j int) bool {
		if held[j] == nil {
			return false
		}
		_, ok := t.userIn(refs[j], moves[j].To, *held[j])
		return ok
	}
	var out []tooNew
	for k, need := range held {
		if need == nil || !lowers(k) {
			continue
		}
		user, _ := t.userIn(refs[k], moves[k].To, *need)
		id, v, to := moves[k].Ecosystem, moves[k].Versioning, moves[k].To
		if setters(id, *need, func(j int) bool {
			return j != k && lowers(j) && (need.Stays || MeetsMinimum(v, moves[j].To, need.Minimum))
		}) {
			continue
		}
		refuses := func(pv ecosystem.PublishedVersion) bool {
			if need.Stays {
				return ecosystem.Newer(v, pv.Version, need.Requested)
			}
			return slices.ContainsFunc(needsOf(user.Project, user.Project.Project, user.Dep, pv, req.EveryProject), func(b ecosystem.Blocker) bool {
				n, ok := blockerOf(user, b)
				return ok && !setters(id, n, func(j int) bool { return lowers(j) || MeetsMinimum(v, moves[j].To, n.Minimum) })
			})
		}
		out = append(out, tooNew{user, atOrPast(user, to, refuses), *need})
	}
	return out
}

// tooNewAlone are the versions that keep each of asked from moving with what
// it needs: nothing meets that.
func (t *coupling) tooNewAlone(asked []Move) []tooNew {
	var out []tooNew
	for _, move := range asked {
		t.tries = 0
		_, need, ok := t.together([]Move{move})
		if ok || need == nil {
			continue
		}
		user, ok := t.userIn(move.Ref, move.To, *need)
		if !ok {
			continue
		}
		refuses := func(pv ecosystem.PublishedVersion) bool {
			start := []Move{{move.Ref, pv.Version}}
			set := moveSet{}
			t.set(set, move.Ref, pv.Version)
			n, dep, unmet := t.unmet(start, set)
			return unmet && !slices.ContainsFunc(t.declarations(user.Project.Ecosystem, n, dep), func(d Ref) bool { return len(t.candidates(d, n, start)) > 0 })
		}
		out = append(out, tooNew{user, atOrPast(user, move.To, refuses), *need})
	}
	return out
}
