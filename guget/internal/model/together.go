package model

import (
	"maps"
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/updates"
)

// togetherTries bounds the sets of versions Together weighs.
const togetherTries = 200

// Together are the other declarations of ws that must move for refs[i] to
// move to to[i], each with its version, by the adapter's
// ecosystem.UpdateBlockers: what the new versions need, what those need in
// turn, and so on, so that one question can name them all. A declaration
// whose own range allows a version that fits is not one of them: only its
// lockfile moves. moves is empty when nothing else has to change.
//
// Each takes u's own version when that fits, else the newest usable
// version that does. When none fits, or a declaration cannot be edited,
// stop is the need that is left unmet. waiting names a package needed
// whose versions have not arrived.
func Together(ws *Workspace, refs []Ref, to []string, policy updates.Policy) (moves []Move, stop *Blocker, waiting string) {
	if len(refs) == 0 {
		return nil, nil, ""
	}
	t := &coupling{ws: ws, sharers: newSharers(ws), policy: policy}
	set := moveSet{}
	for i, ref := range refs {
		t.set(set, ref, to[i])
	}
	start := make([]Move, len(refs))
	for i, ref := range refs {
		start[i] = Move{ref, to[i]}
	}
	all, stop, ok := t.solve(start, set)
	if !ok {
		return nil, stop, t.waiting
	}
	return all[len(refs):], nil, ""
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
	policy  updates.Policy
	tries   int
	waiting string
}

// consumers are ref and every declaration sharing its version entry.
func (t *coupling) consumers(ref Ref) []Ref {
	out := []Ref{ref}
	for _, other := range t.sharers.of(ref.Project.Ecosystem, ref.Dependency()) {
		if other.Project.Manifest != ref.Project.Manifest || other.Dep != ref.Dep {
			out = append(out, other)
		}
	}
	return out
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
				return nil, &need, false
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
func (t *coupling) unmet(moves []Move, set moveSet) (Blocker, int, bool) {
	for _, move := range moves {
		for _, c := range t.consumers(move.Ref) {
			ub, ok := c.Project.Adapter.(ecosystem.UpdateBlockers)
			if !ok {
				continue
			}
			for _, b := range ub.Blockers(t.after(c.Project, set), c.Dep, publishedAs(c, move.To)) {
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
				return need, dep, true
			}
		}
	}
	return Blocker{}, -1, false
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
			return []Ref{{p, dep}}
		}
		for i, d := range p.Dependencies {
			if nameKey(id, d.Name) == nameKey(id, need.Name) && d.Role != ecosystem.RolePeer {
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
	row := NewRow([]Ref{ref}, t.policy)
	if row.State == Loading {
		t.waiting = d.Name
		return nil
	}
	if row.Assessment == nil {
		return nil
	}
	v := row.Versioning()
	var out []string
	add := func(version string) {
		if version != "" && !slices.Contains(out, version) && MeetsMinimum(v, version, need.Minimum) &&
			(row.Current == "" || ecosystem.Newer(v, version, row.Current)) {
			out = append(out, version)
		}
	}
	// Every project the entry gives a version to must be able to use it.
	consumers := t.consumers(ref)
	usable := func(version string) bool {
		return !slices.ContainsFunc(consumers, func(c Ref) bool {
			p := publishedAs(c, version)
			return p.Compat == ecosystem.Incompatible || p.Compat == ecosystem.Dropped
		})
	}
	for _, move := range moves {
		if _, ok := findVersion(v, row.Assessment.Versions, move.To); ok && usable(move.To) && SamePackage(ref.Project.Ecosystem, move.Ref.Dependency().Name, d.Name) {
			add(move.To)
		}
	}
	for _, own := range []string{row.UpdatePastHolds(), row.PastHold} {
		if len(consumers) == 1 || own != "" && usable(own) {
			add(own)
		}
	}
	prerelease := false
	if at, ok := findVersion(v, row.Assessment.Versions, row.Current); ok {
		prerelease = at.Prerelease
	}
	newest := slices.Clone(row.Assessment.Versions)
	slices.SortStableFunc(newest, func(a, b ecosystem.PublishedVersion) int {
		c, _ := v.Compare(b.Version, a.Version)
		return c
	})
	for _, p := range newest {
		if !p.Unlisted && p.Deprecated == "" && (!p.Prerelease || prerelease || row.Offer.Prerelease) &&
			usable(p.Version) {
			add(p.Version)
		}
	}
	return out
}
