package model

import (
	"cmp"
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// reasons finds what keeps declarations below a version once the moves of s
// are made.
type reasons struct {
	*coupling
	s     *Settlement
	moved *movedProjects
	after map[*Project]ecosystem.Project
	// groups are the declarations of s.Moves that move together, by each of
	// them, and keeps what keeps the first of a group below a version.
	groups map[Ref][]Ref
	keeps  map[raised]*Blocker
}

// reasonsAfter makes each reason say what keeps the declaration below its own
// target once the update is made. It was found before all the moves were known:
// one of them may meet it, or change what the package it names allows. One that
// stops with others for a reason of theirs has that one.
func (s *Settlement) reasonsAfter(ws *Workspace, req SettleRequest) {
	r := &reasons{coupling: &coupling{ws: ws, sharers: newSharers(ws), definitions: true, everyProject: req.EveryProject}, s: s,
		moved: s.movedProjects(ws), after: map[*Project]ecosystem.Project{}, groups: map[Ref][]Ref{}, keeps: map[raised]*Blocker{}}
	for i := range s.Moves {
		m := &s.Moves[i]
		if m.Why != WhyNeeds && m.Why != WhyNothing {
			continue
		}
		own, id := m.Own, m.Ref.Project.Ecosystem
		if own == "" && m.Why == WhyNeeds {
			// It waits for the target of one that shares its version.
			group := r.linked(*m)
			if at := slices.IndexFunc(s.Moves, func(o SettledMove) bool { return o.Own != "" && slices.Contains(group, o.Ref) }); at >= 0 {
				own = s.Moves[at].Own
			}
		}
		if own == "" || m.To == own ||
			m.By != nil && m.By.Limit == "" && r.moved.set[place{id, m.By.Project, nameKey(id, m.By.Name)}] == "" && m.By.isAsDeclared(ws, id) {
			continue // nothing keeps it, or the update does not change what does
		}
		users := r.consumers(m.Ref)
		if by := cmp.Or(r.keeping(users, own, m.By), r.keepingLinked(*m, own)); by != nil {
			m.Why, m.By = WhyNeeds, by
		} else if with := sharingWith(users, own, m.By); with != "" {
			if m.By != nil && m.By.Minimum != "" && !SamePackage(id, with, m.By.Name) {
				// Of the version the definition would take, when it still stands.
				to := r.moved.set[place{id, m.By.Project, nameKey(id, m.By.Name)}]
				if to == "" && !m.By.isAsDeclared(ws, id) {
					// It was going to move, and stays.
					if at := slices.IndexFunc(ws.Projects, func(p *Project) bool { return p.Ecosystem == id && p.Manifest == m.By.Project }); at >= 0 {
						to = currentIn(ws.Projects[at], m.By.Name)
					}
				}
				if by := *m.By; !MeetsMinimum(m.Ref.Project.Adapter.Versioning(), cmp.Or(to, by.Requested), by.Minimum) {
					by.Requested = cmp.Or(to, by.Requested)
					m.By = &by
					continue
				}
			}
			if m.Why, m.By, m.Package = WhyShared, nil, with; m.To == "" {
				m.By = &Blocker{Name: with, Project: m.Ref.Project.Manifest, Shares: true}
			}
		} else {
			r.stopsWith(m, own)
		}
	}
	for i := range s.Moves {
		if m := &s.Moves[i]; m.Why == WhyNeeds && m.By.Stays {
			r.referencedUser(m)
		}
	}
}

// referencedUser names, for m that a project referencing another user of its
// entry keeps back, that user: the project does not reference m's.
func (r *reasons) referencedUser(m *SettledMove) {
	at := slices.IndexFunc(r.ws.Projects, func(p *Project) bool { return p.Manifest == m.By.Project })
	if at < 0 || slices.Contains(r.ws.Projects[at].References, m.Ref.Project.Manifest) {
		return
	}
	for _, u := range r.consumers(m.Ref) {
		if SharesEntry(m.Ref, u) && slices.Contains(r.ws.Projects[at].References, u.Project.Manifest) {
			m.Why, m.By, m.With = WhyEntry, nil, u
			return
		}
	}
}

// sharingWith is the package that takes its version from the definition the
// first of users does and keeps it below version, best the one of before, else
// one that lacks version, or "".
func sharingWith(users []Ref, version string, before *Blocker) string {
	id, with := users[0].Project.Ecosystem, ""
	for _, u := range users[1:] {
		name := u.Dependency().Name
		switch {
		case SamePackage(id, name, users[0].Dependency().Name):
		case before != nil && SamePackage(id, name, before.Name):
			return name
		case with == "" || lacks(u, version, false):
			with = name
		}
	}
	return with
}

// stopsWith gives m, which nothing keeps below own but the others that end
// where it does, the one of those that does not go there.
func (r *reasons) stopsWith(m *SettledMove, own string) {
	group := r.linked(*m)
	links := func(o Ref) bool {
		return slices.Contains(o.Project.References, m.Ref.Project.Manifest) || slices.Contains(m.Ref.Project.References, o.Project.Manifest)
	}
	if m.To != "" && slices.Contains(r.s.Linked, m.To) && (m.By == nil || !m.By.Stays) && slices.ContainsFunc(group, links) {
		m.Why, m.By = WhyNothing, nil // linked projects share it
		return
	}
	for _, ref := range group {
		at := r.ends(ref)
		if m.To == "" && at != "" && ecosystem.Newer(ref.Project.Adapter.Versioning(), at, own) {
			// It would go where that one is, past its own target.
			if by := r.keeping(r.consumers(m.Ref), at, m.By); by != nil {
				m.Own, m.Why, m.By = at, WhyNeeds, by
				return
			}
		}
		switch {
		case ref == m.Ref || at == "" || !ecosystem.Newer(ref.Project.Adapter.Versioning(), own, at):
			continue
		case SharesEntry(m.Ref, ref):
			m.Why, m.By, m.With = WhyEntry, nil, ref
		case at == CurrentVersion(ref):
			m.Why, m.By, m.Cap = WhyLinked, nil, &Cap{Ref: m.Ref, By: ref, To: m.To}
		case slices.Contains(ref.Project.References, m.Ref.Project.Manifest):
			m.Why, m.By = WhyNeeds, &Blocker{Name: ref.Dependency().Name, Requested: at, Project: ref.Project.Manifest, Stays: true}
		default:
			continue
		}
		return
	}
}

// keeping is what keeps users below version, about the package of before when
// that still does, else one that no version lifts, or nil.
func (r *reasons) keeping(users []Ref, version string, before *Blocker) *Blocker {
	var now *Blocker
	for _, user := range users {
		id := user.Project.Ecosystem
		for _, need := range r.unmetBy(user, version) {
			if before != nil && SamePackage(id, need.Name, before.Name) {
				return &need
			}
			if now == nil || now.Limit == "" && need.Limit != "" {
				now = &need
			}
		}
	}
	return now
}

// keepingLinked is keeping for the declarations that move together with m.
func (r *reasons) keepingLinked(m SettledMove, version string) *Blocker {
	group := r.linked(m)
	key := raised{group[0], version}
	by, known := r.keeps[key]
	if !known {
		by = r.keeping(group, version, nil)
		r.keeps[key] = by
	}
	return by
}

// linked are m and the declarations of its package that share its version by an
// entry or by project references, in turn.
func (r *reasons) linked(m SettledMove) []Ref {
	if group := r.groups[m.Ref]; group != nil {
		return group
	}
	group := []Ref{m.Ref}
	for i := 0; i < len(group); i++ {
		a := group[i]
		for _, o := range r.s.Moves {
			b := o.Ref
			if o.Of == m.Of && !slices.Contains(group, b) && (SharesEntry(a, b) ||
				slices.Contains(a.Project.References, b.Project.Manifest) || slices.Contains(b.Project.References, a.Project.Manifest)) {
				group = append(group, b)
			}
		}
	}
	for _, ref := range group {
		r.groups[ref] = group
	}
	return group
}

// ends is the version ref is at once the update is made.
func (r *reasons) ends(ref Ref) string {
	return cmp.Or(r.moved.set[placeOf(ref.Project, ref.Dependency().Name)], CurrentVersion(ref))
}

// unmetBy are the needs and limits of ref at version that the update leaves.
func (r *reasons) unmetBy(ref Ref, version string) []Blocker {
	project, id, v := ref.Project, ref.Project.Ecosystem, ref.Project.Adapter.Versioning()
	left, known := r.after[project]
	if !known {
		left = r.coupling.after(project, r.moved.set)
		if _, limits := project.Adapter.(ecosystem.UpdateLimiter); limits {
			left.Moved = r.moved.of(ref).Project.Moved
		}
		r.after[project] = left
	}
	var out []Blocker
	for _, b := range needsOf(project, left, ref.Dep, publishedAs(ref, version), r.everyProject) {
		need, ok := blockerOf(ref, b)
		to := r.moved.set[place{id, need.Project, nameKey(id, need.Name)}]
		if !ok || need.Minimum != "" && MeetsMinimum(v, to, need.Minimum) {
			continue
		}
		if need.Limit == "" || left.Moved == nil {
			need.Requested = cmp.Or(to, need.Requested)
		}
		out = append(out, need)
	}
	return append(out, r.pastLimits(ref, version)...)
}

// pastLimits are the packages of ref's project that end past what ref allows
// at version, each as it is now when that is past it already.
func (r *reasons) pastLimits(ref Ref, version string) []Blocker {
	ub, ok := ref.Project.Adapter.(ecosystem.UpperBounder)
	if !ok {
		return nil
	}
	id, name := ref.Project.Ecosystem, ref.Dependency().Name
	names := ub.UpperBounded(ref.Project.Project, ref.Dep, publishedAs(ref, version))
	if len(names) == 0 {
		return nil
	}
	project := *ref.Project
	project.Moved = moveSet{placeOf(ref.Project, name): version}.movesIn(id, r.moved.of(ref).Project.Moved)
	var out []Blocker
	for i, d := range project.Dependencies {
		if i == ref.Dep || !slices.ContainsFunc(names, func(n string) bool { return SamePackage(id, n, d.Name) }) {
			continue
		}
		other := Ref{&project, i}
		by := func(b Blocker) bool { return b.Project == project.Manifest && SamePackage(id, b.Name, name) }
		at := r.ends(Ref{ref.Project, i})
		limits := limitsOf([]Ref{other}, at)
		k := slices.IndexFunc(limits, by)
		if at == "" || k < 0 {
			continue
		}
		if now := CurrentVersion(other); slices.ContainsFunc(limitsOf([]Ref{other}, now), by) {
			at = now
		}
		out = append(out, Blocker{Name: d.Name, Requested: at, Limit: limits[k].Limit, Asks: version, Project: project.Manifest})
	}
	return out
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
