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
}

// SettleBulk decides which moves of one bulk update go ahead. A move goes
// ahead when each of its needs is met by another move of the same run: one
// that sets the needed package in the same project to a version at least
// the minimum. Otherwise it is held back, and so, in turn, is every move
// whose need only that move met, until nothing changes. Each project is
// settled on its own: a move held back in one project holds back nothing in
// another. It returns, for each move, the need that held it back, or nil
// when it goes ahead. The moves may be of several ecosystems.
func SettleBulk(moves []BulkMove) []*Blocker {
	held := make([]*Blocker, len(moves))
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
		if !changed {
			return held
		}
	}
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
// first.
func BulkMovesOf(ws *Workspace, refs []Ref, to []string) []BulkMove {
	sharers := newSharers(ws)
	moves := make([]BulkMove, len(refs))
	for i, ref := range refs {
		moves[i] = bulkMoveOf(sharers, ref, to[i])
	}
	return moves
}

func bulkMoveOf(sharers *sharers, ref Ref, to string) BulkMove {
	dep := ref.Dependency()
	move := BulkMove{Ecosystem: ref.Project.Ecosystem, Versioning: ref.Project.Adapter.Versioning(), Package: dep.Name, To: to}
	consumers := append([]Ref{ref}, sharers.of(ref.Project.Ecosystem, dep)...)
	ub, _ := ref.Project.Adapter.(ecosystem.UpdateBlockers)
	seen := map[string]bool{}
	for _, c := range consumers {
		key := c.Project.Manifest + "\x00" + nameKey(c.Project.Ecosystem, c.Dependency().Name)
		if seen[key] {
			continue
		}
		seen[key] = true
		move.Projects = append(move.Projects, c.Project.Manifest)
		if ub == nil {
			continue
		}
		for _, b := range ub.Blockers(c.Project.Project, c.Dep, ecosystem.PublishedVersion{Version: to}) {
			if b.Dep < 0 || b.Dep >= len(c.Project.Dependencies) {
				continue
			}
			move.Needs = append(move.Needs, Blocker{Name: c.Project.Dependencies[b.Dep].Name, Requested: b.Requested, Minimum: b.Minimum, Limit: b.Limit, Project: c.Project.Manifest})
		}
	}
	return move
}
