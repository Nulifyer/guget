package model

import (
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// BulkMove is one edit of an update of many packages at once (the TUI's
// Ctrl+U, the CLI's update without a package): Package moves to To in
// Projects, every project whose version of Package the edit sets (one
// project, or every user of a shared central entry). Needs are what those
// projects must have for To: another package of theirs at a minimum
// version, as the adapter's ecosystem.UpdateBlockers reports them.
type BulkMove struct {
	Ecosystem  ecosystem.ID
	Versioning ecosystem.Versioning
	Package    string
	To         string
	Projects   []string
	Needs      []Blocker
	// At is the version Projects are at, which they keep when the move is
	// held back; empty when unknown. Referencing are the projects that
	// build against one of Projects, directly or through others (NuGet's
	// ProjectReference), and ReferencingAt, when known, the version of Package
	// each is at without a move of the run, or empty.
	At            string
	Referencing   []string
	ReferencingAt []string
	// Clashes are the moves of the same run this one cannot go along with.
	Clashes []Clash
}

// Clash is a move, by its index in the run, whose version does not work
// with another's: while With goes ahead, the move it belongs to stays, for
// the reason Why.
type Clash struct {
	With int
	Why  Blocker
}

// SettleBulk decides which moves of one bulk update go ahead. A move goes
// ahead when each of its needs is met by another move of the same run: one
// that sets the needed package in the same project to a version at least
// the minimum. Otherwise it is held back, and so, in turn, is every move
// whose need only that move met, until nothing changes. Each project is
// settled on its own: a move held back in one project holds back nothing in
// another, except that no project moves a package past the version a project
// that builds against it ends at: restore would refuse that (NuGet's NU1605),
// so such a move is held back too (Blocker.Stays). A move that clashes with one
// that goes ahead stays as well. It returns, for each move, the need that held
// it back, or nil when it goes ahead. The moves may be of several ecosystems.
func SettleBulk(moves []BulkMove) []*Blocker {
	held := make([]*Blocker, len(moves))
	sets := map[place][]int{} // the moves of each package in each project
	if slices.ContainsFunc(moves, func(m BulkMove) bool { return len(m.Referencing) > 0 }) {
		for i, move := range moves {
			for _, project := range move.Projects {
				at := place{move.Ecosystem, project, nameKey(move.Ecosystem, move.Package)}
				sets[at] = append(sets[at], i)
			}
		}
	}
	for {
		// What the moves still going ahead set, per project and package.
		set := map[string][]string{}
		for i, move := range moves {
			if held[i] != nil {
				continue
			}
			for _, project := range move.Projects {
				key := string(move.Ecosystem) + "\x00" + project + "\x00" + nameKey(move.Ecosystem, move.Package)
				set[key] = append(set[key], move.To)
			}
		}
		changed := false
		for i, move := range moves {
			if held[i] != nil {
				continue
			}
			for _, need := range move.Needs {
				key := string(move.Ecosystem) + "\x00" + need.Project + "\x00" + nameKey(move.Ecosystem, need.Name)
				met := slices.ContainsFunc(set[key], func(to string) bool {
					return MeetsMinimum(move.Versioning, to, need.Minimum)
				})
				if !met {
					need := need
					held[i] = &need
					changed = true
					break
				}
			}
		}
		for i, move := range moves {
			if held[i] != nil || len(move.Referencing) == 0 {
				continue
			}
			if stays := lowerReferrer(moves, held, sets, move); stays != nil {
				held[i] = stays
				changed = true
			}
		}
		if !changed {
			// One at a time: what a clash holds back can hold back others,
			// and end their clashes.
			for i, move := range moves {
				at := slices.IndexFunc(move.Clashes, func(c Clash) bool { return held[c.With] == nil })
				if held[i] == nil && at >= 0 {
					held[i] = &moves[i].Clashes[at].Why
					changed = true
					break
				}
			}
		}
		if !changed {
			return held
		}
	}
}

// lowerReferrer is the reason move must stay too: a project that builds
// against move's and ends at an older version of the package than move.To,
// with the moves not held back; nil when there is none.
func lowerReferrer(moves []BulkMove, held []*Blocker, sets map[place][]int, move BulkMove) *Blocker {
	lower := func(project, at string) *Blocker {
		if at == "" || !ecosystem.Newer(move.Versioning, move.To, at) {
			return nil
		}
		return &Blocker{Name: move.Package, Requested: at, Project: project, Stays: true}
	}
	for i, project := range move.Referencing {
		setters := sets[place{move.Ecosystem, project, nameKey(move.Ecosystem, move.Package)}]
		for _, j := range setters {
			at := moves[j].To
			if held[j] != nil {
				at = moves[j].At
			}
			if by := lower(project, at); by != nil {
				return by
			}
		}
		if len(setters) == 0 && i < len(move.ReferencingAt) {
			if by := lower(project, move.ReferencingAt[i]); by != nil {
				return by
			}
		}
	}
	return nil
}

// MeetsMinimum reports whether version meets a Blocker's Minimum: a
// version with ">=" or ">" before it (NuGet), or a requirement in the
// ecosystem's own syntax, such as an npm peer range ("4.0.18", "^4.0.0",
// ">=3 <5").
func MeetsMinimum(v ecosystem.Versioning, version, minimum string) bool {
	if minimum == "" {
		// A limit no version is known to lift (Blocker.Limit).
		return false
	}
	if bound, ok := strings.CutPrefix(minimum, ">"); ok {
		bound, orEqual := strings.CutPrefix(bound, "=")
		if c, ok := v.Compare(version, bound); ok {
			return c > 0 || (c == 0 && orEqual)
		}
	}
	m, ok := v.Matches(minimum, version)
	return ok && m
}

// BulkMovesOf are the bulk moves of refs[i]'s declaration to version
// to[i], in ws: the projects each sets, which are its own and every
// project of ws sharing its version entry, and what each of them needs
// first, with everyProject also of the projects that restore with them
// (ecosystem.LinkedBlockers).
func BulkMovesOf(ws *Workspace, refs []Ref, to []string, everyProject bool) []BulkMove {
	return bulkMovesOf(ws, newSharers(ws), refs, to, everyProject)
}

func bulkMovesOf(ws *Workspace, sharers *sharers, refs []Ref, to []string, everyProject bool) []BulkMove {
	moves := make([]BulkMove, len(refs))
	for i, ref := range refs {
		moves[i] = bulkMoveOf(sharers, ref, to[i], everyProject)
		moves[i].At = versionOf(resolvedDependency(ref), ref.Project.Adapter.Versioning()).current
		for _, p := range ws.Projects {
			if p.Ecosystem == ref.Project.Ecosystem && slices.ContainsFunc(moves[i].Projects, func(m string) bool { return slices.Contains(p.References, m) }) {
				moves[i].Referencing = append(moves[i].Referencing, p.Manifest)
				at := ""
				if everyProject { // an update of some projects can leave the others lower
					at = currentIn(p, moves[i].Package)
				}
				moves[i].ReferencingAt = append(moves[i].ReferencingAt, at)
			}
		}
	}
	sharedNeeds(refs, moves)
	findClashes(ws, sharers, refs, moves)
	return moves
}

// currentIn is the version p has the package name at, or "".
func currentIn(p *Project, name string) string {
	at := slices.IndexFunc(p.Dependencies, func(d ecosystem.Dependency) bool { return SamePackage(p.Ecosystem, d.Name, name) })
	if at < 0 {
		return ""
	}
	return CurrentVersion(Ref{p, at})
}

// findClashes sets the Clashes of moves. Needs compare each move with what
// its projects are at now; this compares it with what the other moves
// leave them at: a version can ask for a package inside a range the one
// installed did not ask for, as typescript-eslint 8 allows typescript
// <6.1.0 where 7 allowed any. The package that would leave the range
// stays. Only peers cap a package so: what NuGet's dependencies allow is
// settled with its limits, and Python's tools resolve the whole project.
func findClashes(ws *Workspace, sharers *sharers, refs []Ref, moves []BulkMove) {
	t := &coupling{ws: ws, sharers: sharers}
	set := moveSet{}
	at := map[place][]int{}
	for i, ref := range refs {
		if _, ok := ref.Project.Adapter.(ecosystem.PeerBlockers); !ok {
			continue
		}
		t.set(set, ref, moves[i].To)
		for _, c := range t.consumers(ref) {
			p := placeOf(c.Project, c.Dependency().Name)
			at[p] = append(at[p], i)
		}
	}
	if len(set) == 0 {
		return
	}
	after := map[*Project]ecosystem.Project{}
	for i, ref := range refs {
		if _, ok := ref.Project.Adapter.(ecosystem.PeerBlockers); !ok {
			continue
		}
		for _, c := range t.consumers(ref) {
			left, ok := after[c.Project]
			if !ok {
				left = t.after(c.Project, set)
				after[c.Project] = left
			}
			for _, b := range needsOf(c.Project, left, c.Dep, ecosystem.PublishedVersion{Version: moves[i].To}, false) {
				need, ok := blockerOf(c, b)
				if !ok || slices.Contains(moves[i].Needs, need) {
					continue
				}
				for _, j := range at[placeOf(c.Project, need.Name)] {
					if j == i {
						continue
					}
					if passes(refs[j], moves[j], need.Minimum) {
						why := Blocker{Name: moves[i].Package, Requested: moves[i].To, Limit: moves[j].Package + " " + need.Minimum, Project: c.Project.Manifest}
						moves[j].Clashes = append(moves[j].Clashes, Clash{With: i, Why: why})
					} else {
						if need.Limit != "" {
							need.Requested = moves[j].To // it is the new version that caps this one
						}
						moves[i].Clashes = append(moves[i].Clashes, Clash{With: j, Why: need})
					}
				}
			}
		}
	}
}

// passes reports whether move takes ref from a version that meets
// requirement, or past one, to a version that does not.
func passes(ref Ref, move BulkMove, requirement string) bool {
	a := ref.Assessment()
	if a == nil || requirement == "" {
		return false
	}
	return slices.ContainsFunc(a.Versions, func(p ecosystem.PublishedVersion) bool {
		return MeetsMinimum(move.Versioning, p.Version, requirement) && ecosystem.Newer(move.Versioning, move.To, p.Version) &&
			(move.At == "" || !ecosystem.Newer(move.Versioning, move.At, p.Version))
	})
}

func bulkMoveOf(sharers *sharers, ref Ref, to string, everyProject bool) BulkMove {
	dep := ref.Dependency()
	move := BulkMove{Ecosystem: ref.Project.Ecosystem, Versioning: ref.Project.Adapter.Versioning(), Package: dep.Name, To: to}
	consumers := append([]Ref{ref}, sharers.of(ref.Project.Ecosystem, dep)...)
	seen := map[string]bool{}
	for _, c := range consumers {
		key := c.Project.Manifest + "\x00" + nameKey(c.Project.Ecosystem, c.Dependency().Name)
		if seen[key] {
			continue
		}
		seen[key] = true
		move.Projects = append(move.Projects, c.Project.Manifest)
		for _, b := range needsOf(c.Project, c.Project.Project, c.Dep, ecosystem.PublishedVersion{Version: to}, everyProject) {
			if need, ok := blockerOf(c, b); ok && !slices.Contains(move.Needs, need) {
				move.Needs = append(move.Needs, need)
			}
		}
	}
	return move
}
