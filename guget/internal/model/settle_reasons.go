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
	// unmet is what unmetBy found.
	unmet map[raised][]Blocker
	// waiting are what root worked out, once for all who share an entry.
	waiting map[entryAt]*waiting
}

// entryAt is where declarations take one version from, and a version they do
// not reach.
type entryAt struct {
	entry, definition, spec, condition, version string
}

// waiting is what keeps the declarations of an entryAt away.
type waiting struct {
	limit *Blocker         // on one of them itself
	names map[string]bool  // the packages that move with them (PackageKey)
	needs map[ask]*Blocker // and the limit behind each (rootsOf)
}

// ask is a requirement on the package of a place.
type ask struct {
	at      place
	minimum string
}

// reasonsAfter makes each reason say what keeps the declaration below its own
// target once the update is made. It was found before all the moves were known:
// one of them may meet it, or change what the package it names allows. One that
// stops with others for a reason of theirs has that one.
func (s *Settlement) reasonsAfter(ws *Workspace, req SettleRequest) {
	r := &reasons{coupling: &coupling{ws: ws, sharers: newSharers(ws), definitions: true, everyProject: req.EveryProject}, s: s,
		moved: s.movedProjects(ws), after: map[*Project]ecosystem.Project{}, groups: map[Ref][]Ref{}, keeps: map[raised]*Blocker{}, unmet: map[raised][]Blocker{}, waiting: map[entryAt]*waiting{}}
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
	for i := range s.Moves {
		if m := &s.Moves[i]; m.Why == WhyNeeds {
			m.By = cmp.Or(r.root(*m), m.By)
		}
	}
}

// root is the limit that stands behind the need m waits for, or nil: one on m
// itself, which meeting the need would leave, or what keeps every version away
// that meets the need (rootsOf).
func (r *reasons) root(m SettledMove) *Blocker {
	id, need := m.Ref.Project.Ecosystem, *m.By
	if m.Own == "" || need.Minimum == "" || need.Ceiling != "" || need.Lack != "" {
		return nil
	}
	w := r.waitingFor(m.Ref, m.Own)
	if w.limit != nil {
		return w.limit
	}
	// One not there is of another version than the one m does not reach.
	return w.needs[ask{place{id, need.Project, nameKey(id, need.Name)}, need.Minimum}]
}

func (r *reasons) waitingFor(ref Ref, version string) *waiting {
	id, d := ref.Project.Ecosystem, ref.Dependency()
	key := entryAt{entryKey(id, d), VersionDefinition(id, d), d.EffectiveSpec, d.Condition, version}
	if d.VersionOwner == "" {
		key.entry += ref.Project.Manifest
	}
	if w := r.waiting[key]; w != nil {
		return w
	}
	w := &waiting{names: map[string]bool{}, needs: map[ask]*Blocker{}}
	r.waiting[key] = w
	users := r.consumers(ref)
	for _, user := range users {
		w.names[PackageKey(id, user.Dependency().Name)] = true
	}
	for _, user := range users {
		for _, b := range r.unmetAt(user, version) {
			if b.Limit != "" {
				w.limit = &b
				return w
			}
			at := ask{place{id, b.Project, nameKey(id, b.Name)}, b.Minimum}
			if _, known := w.needs[at]; known {
				continue
			}
			w.needs[at], r.tries = nil, 0
			if roots := r.rootsOf(id, b, w.names); len(roots) > 0 {
				w.needs[at] = &roots[0]
			}
		}
	}
	return w
}

// rootsOf are the limits that each keep the package need names from every
// version that would meet need, itself or through what that version needs:
// updating that package first cannot help. waits are the packages that wait for
// it; a limit one of those sets is none, as moving that one can lift it.
func (r *reasons) rootsOf(id ecosystem.ID, need Blocker, waits map[string]bool) []Blocker {
	key := PackageKey(id, need.Name)
	if r.tries++; r.tries > togetherTries || need.Minimum == "" || need.Ceiling != "" || need.Lack != "" || waits[key] {
		return nil
	}
	refs := r.declarations(id, need, -1)
	if len(refs) == 0 || refs[0].Assessment() == nil {
		return nil
	}
	waits[key] = true
	defer delete(waits, key)
	ref := refs[0]
	v, ends := ref.Project.Adapter.Versioning(), r.ends(ref)
	var roots []Blocker
	first := true
	for _, pv := range ref.Assessment().Versions {
		if pv.Unlisted || pv.Prerelease && !v.Prerelease(ends) || pv.Compat.Disqualifies() ||
			!MeetsMinimum(v, pv.Version, need.Minimum) || ends != "" && !ecosystem.Newer(v, pv.Version, ends) {
			continue
		}
		limits := r.limitsAt(ref, pv.Version, waits)
		if first {
			roots, first = limits, false
		} else {
			roots = slices.DeleteFunc(roots, func(b Blocker) bool { return !slices.Contains(limits, b) })
		}
		if len(roots) == 0 {
			return nil
		}
	}
	return roots
}

// limitsAt are the limits of other packages that keep ref below version, then
// those of the packages it needs there (rootsOf).
func (r *reasons) limitsAt(ref Ref, version string, waits map[string]bool) []Blocker {
	id := ref.Project.Ecosystem
	unmet := r.unmetAt(ref, version)
	var out []Blocker
	for _, b := range unmet {
		if b.Limit != "" && b.Asks == "" && !b.OwnPin() && !waits[PackageKey(id, b.Name)] {
			out = append(out, b)
		}
	}
	for _, b := range unmet {
		out = append(out, r.rootsOf(id, b, waits)...)
	}
	return out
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

// keeping is what keeps users below version, or nil: a limit no version lifts
// before a need, and of either the one about the package of before.
func (r *reasons) keeping(users []Ref, version string, before *Blocker) *Blocker {
	var now *Blocker
	best := -1
	for _, user := range users {
		id := user.Project.Ecosystem
		for _, need := range r.unmetAt(user, version) {
			rank := 0
			if need.Limit != "" {
				rank = 2
			}
			if before != nil && SamePackage(id, need.Name, before.Name) {
				rank++
			}
			if rank > best {
				now, best = &need, rank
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

// unmetAt is unmetBy, worked out once.
func (r *reasons) unmetAt(ref Ref, version string) []Blocker {
	unmet, known := r.unmet[raised{ref, version}]
	if !known {
		unmet = r.unmetBy(ref, version)
		r.unmet[raised{ref, version}] = unmet
	}
	return unmet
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
