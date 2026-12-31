package model

import (
	"cmp"
	"maps"
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// togetherTries bounds the sets of versions coupling.together weighs.
const togetherTries = 200

// together is start and, after it, the other declarations that must move for
// it, each with its version, by the adapter's ecosystem.UpdateBlockers: what
// the new versions need, what those need in turn, and so on, so that one
// question can name them all. A declaration whose own range allows a version
// that fits is not one of them: only its lockfile moves.
//
// Each takes u's own version when that fits, else the newest usable version
// that does. When none fits, or a declaration cannot be edited, ok is false
// and stop is the need that is left unmet. With t.waiting set instead, the
// versions of the package it names have not arrived.
func (t *coupling) together(start []Move) (all []Move, stop *Blocker, ok bool) {
	set := moveSet{}
	for _, move := range start {
		t.set(set, move.Ref, move.To)
	}
	return t.solve(start, set)
}

// Move is one declaration and the version it moves to.
type Move struct {
	Ref Ref
	To  string
}

// place is one package in one project.
type place struct {
	id       ecosystem.ID
	manifest string
	name     string
}

func placeOf(p *Project, name string) place {
	return place{p.Ecosystem, p.Manifest, nameKey(p.Ecosystem, name)}
}

// moveSet is the version each package moves to, in every project whose
// version a move sets.
type moveSet map[place]string

type coupling struct {
	ws      *Workspace
	sharers *sharers
	// everyProject is set for an update of all projects: what the ones that
	// restore with a moved declaration's need counts too
	// (ecosystem.LinkedBlockers).
	everyProject bool
	// definitions counts the other packages that take their version from the
	// definition a move writes (VersionDefinition) as its consumers, and
	// reach, when set, is what the moves may write: a need of a project
	// linked to them is passed over (passedBy).
	definitions bool
	reach       *reach
	// pastHolds is set when the user agreed to moves past pins and holds
	// (SettleRequest.IncludePinned).
	pastHolds bool
	users     map[string][]Ref // by definition, built when first asked
	tries     int
	waiting   string
	// offers are what each declaration can move to, worked out once: the
	// search asks again for every set of versions it weighs.
	offers map[Ref]*offers
}

// offers is one declaration's row and the versions it can move to.
type offers struct {
	row       Row
	consumers []Ref
	// newest are the versions that are not left out for themselves
	// (unlisted, deprecated, a prerelease), newest first.
	newest []string
	usable map[string]bool
}

func (t *coupling) offersOf(ref Ref) *offers {
	if o := t.offers[ref]; o != nil {
		return o
	}
	o := &offers{row: NewRow([]Ref{ref}, ""), consumers: t.consumers(ref), usable: map[string]bool{}}
	if t.offers == nil {
		t.offers = map[Ref]*offers{}
	}
	t.offers[ref] = o
	if o.row.State == Loading || o.row.Assessment == nil {
		return o
	}
	v, list := o.row.Versioning(), o.row.Assessment.Versions
	prerelease := o.row.Offer.Prerelease
	if at, ok := findVersion(v, list, o.row.Current); ok && at.Prerelease {
		prerelease = true
	}
	for i := range list {
		if p := &list[i]; !p.Unlisted && p.Deprecated == "" && (!p.Prerelease || prerelease) {
			o.newest = append(o.newest, p.Version)
		}
	}
	slices.SortStableFunc(o.newest, func(a, b string) int {
		c, _ := v.Compare(b, a)
		return c
	})
	return o
}

// usableBy reports whether every project the entry gives a version to can
// use version.
func (t *coupling) usableBy(o *offers, version string) bool {
	usable, ok := o.usable[version]
	if !ok {
		usable = !slices.ContainsFunc(o.consumers, func(c Ref) bool {
			if t.definitions && !SamePackage(c.Project.Ecosystem, c.Dependency().Name, o.row.Name) && !spells(c, version) {
				return true
			}
			p := publishedAs(c, version)
			return p.Compat == ecosystem.Incompatible || p.Compat == ecosystem.Dropped
		})
		o.usable[version] = usable
	}
	return usable
}

// consumers are ref and every declaration sharing its version entry.
func (t *coupling) consumers(ref Ref) []Ref {
	out := []Ref{ref}
	for _, other := range t.sharers.of(ref.Project.Ecosystem, ref.Dependency()) {
		if other.Project.Manifest != ref.Project.Manifest || other.Dep != ref.Dep {
			out = append(out, other)
		}
	}
	if key := VersionDefinition(ref.Project.Ecosystem, ref.Dependency()); t.definitions && key != "" {
		for _, other := range t.usersOf(key) {
			if !SamePackage(ref.Project.Ecosystem, other.Dependency().Name, ref.Dependency().Name) {
				out = append(out, other)
			}
		}
	}
	return out
}

// usersOf are the declarations taking their version from the definition key.
func (t *coupling) usersOf(key string) []Ref {
	if t.users == nil {
		t.users = map[string][]Ref{}
		for _, p := range t.ws.Projects {
			for i, d := range p.Dependencies {
				if k := VersionDefinition(p.Ecosystem, d); k != "" && FromRegistry(d) && d.Role != ecosystem.RoleVendored && d.Role != ecosystem.RoleIndirect {
					t.users[k] = append(t.users[k], Ref{p, i})
				}
			}
		}
	}
	return t.users[key]
}

func (t *coupling) set(set moveSet, ref Ref, to string) {
	for _, c := range t.consumers(ref) {
		set[placeOf(c.Project, c.Dependency().Name)] = to
	}
}

// solve adds to moves until each need of every one is met, trying the
// next version of a declaration when what follows from one does not work
// out.
func (t *coupling) solve(moves []Move, set moveSet) ([]Move, *Blocker, bool) {
	t.tries++
	need, dep, ok := t.unmet(moves, set)
	if !ok {
		return moves, nil, true
	}
	if _, moved := set[place{moves[0].Ref.Project.Ecosystem, need.Project, nameKey(moves[0].Ref.Project.Ecosystem, need.Name)}]; moved {
		return nil, &need, false // it moves already, to a version that does not fit
	}
	var stop *Blocker
	for _, ref := range t.declarations(moves[0].Ref.Project.Ecosystem, need, dep) {
		for _, version := range t.candidates(ref, need, moves) {
			if t.tries >= togetherTries {
				return nil, cmp.Or(stop, &need), false
			}
			next := maps.Clone(set)
			added := append(slices.Clone(moves), Move{ref, version})
			t.set(next, ref, version)
			for _, twin := range t.twins(ref) {
				added = append(added, Move{twin, version})
				t.set(next, twin, version)
			}
			all, why, ok := t.solve(added, next)
			if ok {
				return all, nil, true
			}
			if _, moved := next[place{ref.Project.Ecosystem, why.Project, nameKey(ref.Project.Ecosystem, why.Name)}]; stop == nil && !moved {
				stop = why
			}
		}
	}
	if stop == nil {
		stop = &need
	}
	return nil, stop, false
}

// unmet is the first need of moves that set does not meet, and the index
// of its declaration in its project, or -1 for one known by name.
func (t *coupling) unmet(moves []Move, set moveSet) (first Blocker, dep int, ok bool) {
	dep = -1
	t.eachUnmet(moves, set, func(need Blocker, at int, passed bool) bool {
		if !passed {
			first, dep, ok = need, at, true
		}
		return passed
	})
	return first, dep, ok
}

// passedBy are the needs moves, those of package of, leave unmet once all are
// made, a solution: those of the projects that restore with theirs
// (ecosystem.LinkedBlockers) and that they leave alone.
func (t *coupling) passedBy(moves, all []Move, of int) []PassedNeed {
	linked := *t
	linked.everyProject = true
	set := moveSet{}
	for _, move := range all {
		t.set(set, move.Ref, move.To)
	}
	var out []PassedNeed
	linked.eachUnmet(moves, set, func(need Blocker, dep int, _ bool) bool {
		// One known by its place is of the project that moves.
		if passed := (PassedNeed{of, need}); dep < 0 && !slices.Contains(out, passed) {
			out = append(out, passed)
		}
		return true
	})
	return out
}

// eachUnmet calls yield with each need of moves that set does not meet, until
// it returns false. passed is set for one in a project linked to theirs that
// the update leaves alone.
func (t *coupling) eachUnmet(moves []Move, set moveSet, yield func(need Blocker, dep int, passed bool) bool) {
	for _, move := range moves {
		consumers := t.consumers(move.Ref)
		for _, c := range consumers {
			for _, b := range needsOf(c.Project, t.after(c.Project, set), c.Dep, publishedAs(c, move.To), t.everyProject) {
				need, ok := blockerOf(c, b)
				if !ok {
					continue
				}
				if to, moved := set[place{c.Project.Ecosystem, need.Project, nameKey(c.Project.Ecosystem, need.Name)}]; moved && MeetsMinimum(c.Project.Adapter.Versioning(), to, need.Minimum) {
					continue
				}
				dep := b.Dep
				if b.Project != "" {
					dep = -1
				}
				passed := t.reach != nil && !t.reach.all && !t.reach.projects[need.Project] &&
					!slices.ContainsFunc(consumers, func(o Ref) bool { return o.Project.Manifest == need.Project })
				if !yield(need, dep, passed) {
					return
				}
			}
		}
	}
}

// needsOf are what the declaration dep of p, as after has it, needs moved
// before it can move to to: by the adapter's UpdateBlockers, and with
// everyProject by its LinkedBlockers. An adapter that reads needs from its own
// files knows nothing of the moves p.made, which can meet one.
func needsOf(p *Project, after ecosystem.Project, dep int, to ecosystem.PublishedVersion, everyProject bool) []ecosystem.Blocker {
	var out []ecosystem.Blocker
	if ub, ok := p.Adapter.(ecosystem.UpdateBlockers); ok {
		out = ub.Blockers(after, dep, to)
	}
	if lb, ok := p.Adapter.(ecosystem.LinkedBlockers); ok && everyProject {
		out = append(slices.Clip(out), lb.LinkedBlockers(after, dep, to)...)
	}
	if p.made == nil {
		return out
	}
	return slices.DeleteFunc(slices.Clone(out), func(b ecosystem.Blocker) bool {
		need, ok := blockerOf(Ref{p, dep}, b)
		to := p.made.To(need.Project, need.Name)
		return ok && to != "" && MeetsMinimum(p.Adapter.Versioning(), to, need.Minimum)
	})
}

// NeedsOf are what ref needs moved before it can move to to, in its own project
// and in those that restore with it.
func NeedsOf(ref Ref, to string) []Blocker {
	var out []Blocker
	for _, b := range needsOf(ref.Project, ref.Project.Project, ref.Dep, publishedAs(ref, to), true) {
		if need, ok := blockerOf(ref, b); ok {
			out = append(out, need)
		}
	}
	return out
}

// after is p as set leaves it: each package moved is asked for, and
// installed, at exactly its new version.
func (t *coupling) after(p *Project, set moveSet) ecosystem.Project {
	out := p.Project
	out.Dependencies = slices.Clone(out.Dependencies)
	v := p.Adapter.Versioning()
	for i, d := range out.Dependencies {
		to, moved := set[placeOf(p, d.Name)]
		if !moved || d.Role == ecosystem.RolePeer {
			continue
		}
		d.Resolved = to
		d.EffectiveSpec = exactly(v, d.EffectiveSpec, to)
		out.Dependencies[i] = d
	}
	return out
}

// exactly is a requirement for version alone, or the nearest the ecosystem
// writes: spec moved to it.
func exactly(v ecosystem.Versioning, spec, version string) string {
	for _, form := range []string{version, "==" + version} {
		if m, ok := v.Matches(form, version); ok && m {
			return form
		}
	}
	if moved, ok := v.Rewrite(spec, version); ok {
		return moved
	}
	return version
}

// publishedAs is version as ref's assessment lists it.
func publishedAs(ref Ref, version string) ecosystem.PublishedVersion {
	if a := ref.Assessment(); a != nil {
		if found, ok := findVersion(ref.Project.Adapter.Versioning(), a.Versions, version); ok {
			return found
		}
	}
	return ecosystem.PublishedVersion{Version: version}
}

// declarations are those of the package need names, in its project: the
// one the adapter pointed to, or every one of that name.
func (t *coupling) declarations(id ecosystem.ID, need Blocker, dep int) []Ref {
	var out []Ref
	for _, p := range t.ws.Projects {
		if p.Ecosystem != id || p.Manifest != need.Project {
			continue
		}
		if dep >= 0 && dep < len(p.Dependencies) {
			if ref := (Ref{p, dep}); t.reach.takes(ref) {
				return []Ref{ref}
			}
			return nil
		}
		for i, d := range p.Dependencies {
			if nameKey(id, d.Name) == nameKey(id, need.Name) && d.Role != ecosystem.RolePeer && t.reach.takes(Ref{p, i}) {
				out = append(out, Ref{p, i})
			}
		}
	}
	return out
}

// twins are the other declarations of ref's package in its project that
// ask for the same, such as an npm package in two dependency groups: they
// move with it.
func (t *coupling) twins(ref Ref) []Ref {
	d := ref.Dependency()
	var out []Ref
	for i, other := range ref.Project.Dependencies {
		if i != ref.Dep && other.Edit.Supported && other.Role != ecosystem.RolePeer && other.EffectiveSpec == d.EffectiveSpec &&
			nameKey(ref.Project.Ecosystem, other.Name) == nameKey(ref.Project.Ecosystem, d.Name) {
			out = append(out, Ref{ref.Project, i})
		}
	}
	return out
}

// candidates are the versions ref can move to that meet need, best first:
// the one the package already moves to in another project, u's own, then
// every newer one its project can use, newest first.
func (t *coupling) candidates(ref Ref, need Blocker, moves []Move) []string {
	d := ref.Dependency()
	if !d.Edit.Supported || need.Minimum == "" || need.Ceiling != "" {
		return nil
	}
	o := t.offersOf(ref)
	row := &o.row
	if row.State == Loading {
		t.waiting = d.Name
		return nil
	}
	if row.Assessment == nil {
		return nil
	}
	if t.definitions && slices.ContainsFunc(o.consumers, unread) {
		return nil // an entry with a user whose source failed stays
	}
	v := row.Versioning()
	var out []string
	add := func(version string) {
		if version != "" && !slices.Contains(out, version) && MeetsMinimum(v, version, need.Minimum) &&
			(row.Current == "" || ecosystem.Newer(v, version, row.Current)) {
			out = append(out, version)
		}
	}
	for _, move := range moves {
		if !SamePackage(ref.Project.Ecosystem, move.Ref.Dependency().Name, d.Name) {
			continue
		}
		if _, ok := findVersion(v, row.Assessment.Versions, move.To); ok && t.usableBy(o, move.To) {
			add(move.To)
		}
	}
	for _, own := range []string{row.UpdatePastHolds(), row.PastHold} {
		if len(o.consumers) == 1 || own != "" && t.usableBy(o, own) {
			add(own)
		}
	}
	for _, version := range o.newest {
		if MeetsMinimum(v, version, need.Minimum) && t.usableBy(o, version) {
			add(version)
		}
	}
	return out
}
