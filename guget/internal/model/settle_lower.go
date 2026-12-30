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
// need for it (Settlement.Passed); what the versions picked need is for the
// caller to say.
func Settle(ws *Workspace, req SettleRequest) Settlement {
	rows := rowMemo{}
	s := settleLower(ws, req, rows)
	if req.Needs != IgnoreNeeds {
		lim := &limiting{ws: ws, req: req, rows: rows}
		s = lim.settle(s)
		if req.Needs == HoldBack {
			s.reasonsAfter(ws, req)
		}
		s.limitsAfter(ws, rows, lim.judged)
	}
	if !req.EveryProject && req.Needs == HoldBack {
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
	var after *movedProjects
	for i, moves := range of {
		for _, need := range t.passedBy(moves, all, i) {
			if need.Limit != "" {
				if after == nil {
					after = s.movedProjects(ws)
				}
				left, ok := after.limitLeft(t, need.Blocker, moves)
				if !ok {
					continue
				}
				need.Blocker = left
			}
			s.Passed = append(s.Passed, need)
		}
	}
}

// reasonsAfter makes each reason say what keeps the declaration below its own
// target once the update is made. It was found before all the moves were known:
// one of them may meet it, or change what the package it names allows.
func (s *Settlement) reasonsAfter(ws *Workspace, req SettleRequest) {
	t := &coupling{ws: ws, sharers: newSharers(ws), definitions: true}
	set := moveSet{}
	for _, m := range s.Moves {
		if m.To != "" && !m.Along {
			t.set(set, m.Ref, m.To)
		}
	}
	after, moves := map[*Project]ecosystem.Project{}, map[ecosystem.ID]*ecosystem.Moves{}
	for i := range s.Moves {
		m := &s.Moves[i]
		if m.Why != WhyNeeds || m.By == nil || m.By.Stays || m.Own == "" {
			continue
		}
		id := m.Ref.Project.Ecosystem
		goes := func(need Blocker) string { return set[place{id, need.Project, nameKey(id, need.Name)}] }
		if goes(*m.By) == "" && m.By.isAsDeclared(ws, id) {
			continue // the update does not change it
		}
		var now *Blocker
		for _, user := range t.consumers(m.Ref) {
			project := user.Project
			if _, known := after[project]; !known {
				after[project] = t.after(project, set)
			}
			left := after[project]
			if _, limits := project.Adapter.(ecosystem.UpdateLimiter); limits && m.By.Limit != "" {
				if moves[id] == nil {
					moves[id] = set.movesIn(id)
				}
				left.Moved = moves[id]
			}
			for _, b := range needsOf(project, left, user.Dep, publishedAs(user, m.Own), req.EveryProject) {
				need, ok := blockerOf(user, b)
				to := goes(need)
				if !ok || need.Minimum != "" && MeetsMinimum(project.Adapter.Versioning(), to, need.Minimum) {
					continue
				}
				if need.Limit == "" || left.Moved == nil {
					need.Requested = cmp.Or(to, need.Requested)
				}
				if now == nil || SamePackage(id, need.Name, m.By.Name) && !SamePackage(id, now.Name, m.By.Name) {
					now = &need
				}
			}
		}
		if now != nil {
			m.By = now
		}
	}
}

// isAsDeclared reports whether b's Requested is what its package is declared
// or installed at, and not a version an update was going to move it to.
func (b Blocker) isAsDeclared(ws *Workspace, id ecosystem.ID) bool {
	return slices.ContainsFunc(ws.Projects, func(p *Project) bool {
		return p.Ecosystem == id && p.Manifest == b.Project && slices.ContainsFunc(p.Dependencies, func(d ecosystem.Dependency) bool {
			return SamePackage(id, d.Name, b.Name) && slices.Contains([]string{d.Spec, d.EffectiveSpec, d.Resolved}, b.Requested)
		})
	})
}

// settleLower is Settle without what linked projects need.
func settleLower(ws *Workspace, req SettleRequest, rows rowMemo) Settlement {
	first := settleOnce(ws, req, rows)
	s, past := lowerFrom(ws, req, rows, first, nil)
	if req.Needs == HoldBack && len(past) > 0 {
		s, past = raise(ws, req, rows, first, s, past)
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
		case at >= 0 && (m.To != "" && m.To != m.Own || m.To == "" && was.To != "" && m.Why == WhyNothing):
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

// lowerFrom settles req without the versions of past, and without those that
// turn out too new on the way, until none does. It returns past with those.
// s is the settlement the first ones come from.
func lowerFrom(ws *Workspace, req SettleRequest, rows rowMemo, s Settlement, past []tooNew) (Settlement, []tooNew) {
	left := newLeftOut(ws)
	if len(past) > 0 {
		left.add(past)
		s = left.original(settleOnce(left.ws, left.request(req), rows))
	}
	for left.add(s.tooNew) {
		past = append(past, s.tooNew...)
		s = left.original(settleOnce(left.ws, left.request(req), rows))
	}
	return s, past
}

// raiseTries bounds the settlements raise makes that come to nothing.
const raiseTries = 10

// raise gives versions left out in past another chance: what one needs can be
// met by where the other moves of s ended, which was not known when it was
// left out. A second run would take it.
func raise(ws *Workspace, req SettleRequest, rows rowMemo, first, s Settlement, past []tooNew) (Settlement, []tooNew) {
	tried := map[raised]bool{}
	for failed := 0; failed < raiseTries; {
		higher := false
		for _, try := range triesOf(ws, req, s, past, tried) {
			var next Settlement
			var left []tooNew
			if next, left = lowerFrom(ws, req, rows, first, without(past, try.with)); goesHigher(s, next) {
				s, past, higher = next, left, true
				break
			}
			tried[try.raised] = true
			if failed++; failed == raiseTries {
				break
			}
		}
		if !higher {
			break
		}
	}
	return s, past
}

// raised is a version left out for ref.
type raised struct {
	ref     Ref
	version string
}

// raiseTry is raised, or no one version, and what is let in again for it.
type raiseTry struct {
	raised
	with []raised
}

// triesOf are the versions of past, but for those tried, to let in again: the
// newest of each package that works with where s leaves the rest, all of them
// first; or, when there is none, each that works with others left out.
func triesOf(ws *Workspace, req SettleRequest, s Settlement, past []tooNew, tried map[raised]bool) []raiseTry {
	t := &coupling{ws: ws, sharers: newSharers(ws), definitions: true}
	set := moveSet{}
	for _, m := range s.Moves {
		if m.To != "" && !m.Along {
			t.set(set, m.Ref, m.To)
		}
	}
	var left []raised
	needs := map[raised][]Blocker{}
	after := map[*Project]ecosystem.Project{}
	newest := map[Ref]string{}
	for _, p := range past {
		project, id, v := p.ref.Project, p.ref.Project.Ecosystem, p.ref.Project.Adapter.Versioning()
		if _, known := after[project]; !known {
			after[project] = t.after(project, set)
		}
		at := cmp.Or(set[placeOf(project, p.ref.Dependency().Name)], CurrentVersion(p.ref))
		out := make(map[string]bool, len(p.versions))
		for _, version := range p.versions {
			out[version] = true
		}
		for _, pv := range p.ref.Assessment().Versions {
			version := pv.Version
			r := raised{p.ref, version}
			if _, seen := needs[r]; !out[version] || seen || tried[r] || pv.Compat.Disqualifies() || !ecosystem.Newer(v, version, at) {
				continue
			}
			if p.by.Stays {
				if stays := set[place{id, p.by.Project, nameKey(id, p.by.Name)}]; stays == "" || ecosystem.Newer(v, version, stays) {
					continue
				}
			}
			needs[r], left = nil, append(left, r)
			for _, b := range needsOf(project, after[project], p.ref.Dep, pv, req.EveryProject) {
				if need, ok := blockerOf(p.ref, b); ok && !MeetsMinimum(v, set[place{id, need.Project, nameKey(id, need.Name)}], need.Minimum) {
					needs[r] = append(needs[r], need)
				}
			}
			if len(needs[r]) == 0 && (newest[p.ref] == "" || ecosystem.Newer(v, version, newest[p.ref])) {
				newest[p.ref] = version
			}
		}
	}
	var tries []raiseTry
	var all []raised
	for _, r := range left {
		if newest[r.ref] == r.version {
			tries, all = append(tries, raiseTry{r, []raised{r}}), append(all, r)
		}
	}
	if len(tries) > 1 {
		return append([]raiseTry{{with: all}}, tries...)
	}
	if len(tries) == 1 {
		return tries
	}
	// What meets a need is worked out once for each: thousands of versions
	// can ask for the same.
	type ask struct {
		at      place
		minimum string
	}
	var meeting map[ask][]raised
	meets := func(by raised, need Blocker) []raised {
		id := by.ref.Project.Ecosystem
		key := ask{place{id, need.Project, nameKey(id, need.Name)}, need.Minimum}
		found, known := meeting[key]
		if !known {
			for _, o := range left {
				if placeOf(o.ref.Project, o.ref.Dependency().Name) == key.at && MeetsMinimum(by.ref.Project.Adapter.Versioning(), o.version, need.Minimum) {
					found = append(found, o)
				}
			}
			meeting[key] = found
		}
		return found
	}
	for n := -1; n != len(left); {
		n, meeting = len(left), map[ask][]raised{}
		var still []raised
		for _, r := range left {
			if !slices.ContainsFunc(needs[r], func(need Blocker) bool { return len(meets(r, need)) == 0 }) {
				still = append(still, r)
			}
		}
		left = still
	}
	for _, r := range left[:min(len(left), raiseTries)] {
		with, in := []raised{r}, map[raised]bool{r: true}
		for i := 0; i < len(with); i++ {
			for _, need := range needs[with[i]] {
				for _, o := range meets(with[i], need) {
					if !in[o] {
						with, in[o] = append(with, o), true
					}
				}
			}
		}
		tries = append(tries, raiseTry{r, with})
	}
	return tries
}

// without is past without the versions of again.
func without(past []tooNew, again []raised) []tooNew {
	in := make(map[raised]bool, len(again))
	for _, r := range again {
		in[r] = true
	}
	var out []tooNew
	for _, p := range past {
		p.versions = slices.DeleteFunc(slices.Clone(p.versions), func(version string) bool { return in[raised{p.ref, version}] })
		if len(p.versions) > 0 {
			out = append(out, p)
		}
	}
	return out
}

// goesHigher reports whether b moves a declaration further than a, and none
// less far.
func goesHigher(a, b Settlement) (higher bool) {
	for i, m := range a.Moves {
		v, to := m.Ref.Project.Adapter.Versioning(), b.Moves[i].To
		switch {
		case to == m.To:
		case to == "" || m.To != "" && !ecosystem.Newer(v, to, m.To):
			return false
		default:
			higher = true
		}
	}
	return higher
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

// replace puts next, a copy of project, in its place.
func (l *leftOut) replace(project, next *Project) {
	if l.copies[project] == nil {
		l.ws.Projects[slices.Index(l.ws.Projects, project)] = next
		l.copies[project], l.of[next] = next, project
	}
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
// left until that one has its version. One whose need a move that goes ahead
// passes is left while other versions still have to go: that move can come
// down for one of those.
func tooNewInBulk(ws *Workspace, sharers *sharers, refs []Ref, moves []BulkMove, held []*Blocker, req SettleRequest) []tooNew {
	b := &bulkLowering{coupling: coupling{ws: ws, sharers: sharers, definitions: true, pastHolds: req.IncludePinned},
		refs: refs, moves: moves, held: held, everyProject: req.EveryProject, reached: map[reached]bool{}}
	var out, passed, waiting []int
	for k, need := range held {
		if need == nil || !b.lowers(k) {
			continue
		}
		id := moves[k].Ecosystem
		switch {
		case b.setter(id, *need, func(j int) bool { return j != k && b.lowers(j) && (need.Stays || b.reaches(j, need.Minimum)) }):
			waiting = append(waiting, k)
		case !need.Stays && b.setter(id, *need, func(j int) bool { return j != k && b.reaches(j, need.Minimum) }):
			passed = append(passed, k)
		default:
			out = append(out, k)
		}
	}
	switch {
	case len(out) > 0:
	case len(passed) > 0:
		out = passed
	case len(waiting) > 0:
		out = waiting[:1] // they wait for each other
	}
	marks := make([]tooNew, len(out))
	for i, k := range out {
		marks[i] = b.tooNew(k)
	}
	return marks
}

// bulkLowering is what tooNewInBulk weighs.
type bulkLowering struct {
	coupling
	refs         []Ref
	moves        []BulkMove
	held         []*Blocker
	everyProject bool
	sets         map[place][]int // the moves of each package, built when first asked
	reached      map[reached]bool
}

// reached is a requirement on the package of a move.
type reached struct {
	move    int
	minimum string
}

// setter reports whether is holds for one of the moves of the package need
// names, in its project.
func (b *bulkLowering) setter(id ecosystem.ID, need Blocker, is func(j int) bool) bool {
	if b.sets == nil {
		b.sets = map[place][]int{}
		for j, move := range b.moves {
			for _, project := range move.Projects {
				at := place{move.Ecosystem, project, nameKey(move.Ecosystem, move.Package)}
				b.sets[at] = append(b.sets[at], j)
			}
		}
	}
	return slices.ContainsFunc(b.sets[place{id, need.Project, nameKey(id, need.Name)}], is)
}

// lowers reports whether move j is held back and can take an older version.
func (b *bulkLowering) lowers(j int) bool {
	if b.held[j] == nil {
		return false
	}
	_, ok := b.userIn(b.refs[j], b.moves[j].To, *b.held[j])
	return ok
}

// reaches reports whether move j, at its version or an older one it can still
// come down to, meets minimum.
func (b *bulkLowering) reaches(j int, minimum string) bool {
	key := reached{j, minimum}
	found, known := b.reached[key]
	if !known {
		move, a := b.moves[j], b.refs[j].Assessment()
		v := move.Versioning
		found = MeetsMinimum(v, move.To, minimum) || a != nil && slices.ContainsFunc(a.Versions, func(pv ecosystem.PublishedVersion) bool {
			return !pv.Compat.Disqualifies() && MeetsMinimum(v, pv.Version, minimum) && ecosystem.Newer(v, move.To, pv.Version) &&
				(move.At == "" || ecosystem.Newer(v, pv.Version, move.At))
		})
		b.reached[key] = found
	}
	return found
}

// tooNew are the versions move k, which is held back, cannot take: those that
// need what no other move can meet.
func (b *bulkLowering) tooNew(k int) tooNew {
	need, move := *b.held[k], b.moves[k]
	user, _ := b.userIn(b.refs[k], move.To, need)
	refuses := func(pv ecosystem.PublishedVersion) bool {
		if need.Stays {
			return ecosystem.Newer(move.Versioning, pv.Version, need.Requested)
		}
		return slices.ContainsFunc(needsOf(user.Project, user.Project.Project, user.Dep, pv, b.everyProject), func(blocker ecosystem.Blocker) bool {
			n, ok := blockerOf(user, blocker)
			return ok && !b.setter(move.Ecosystem, n, func(j int) bool {
				return b.lowers(j) && b.reaches(j, n.Minimum) || MeetsMinimum(move.Versioning, b.moves[j].To, n.Minimum)
			})
		})
	}
	return tooNew{user, atOrPast(user, move.To, refuses), need}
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
