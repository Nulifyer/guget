package model

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/updates"
)

// SettleRequest is an update of many packages at once: the TUI's Ctrl+U, or
// the CLI's update without a package.
type SettleRequest struct {
	// Packages are the declarations in scope, those of one package together.
	Packages [][]Ref
	// IncludePinned moves exact pins too, and takes holds past themselves.
	IncludePinned bool
	// EveryProject is set for an update of all projects
	// (ecosystem.LinkedBlockers).
	EveryProject bool
}

// Why is the reason a declaration stays, or stops below its own target.
type Why int

const (
	// WhyNothing: it moves to its own target, or has none.
	WhyNothing Why = iota
	// WhyLoading: an assessment of the package has not arrived.
	WhyLoading
	// WhyUnanswered: a source failed for the package in some project, so a
	// newer version may be missing (SettledMove.Unread).
	WhyUnanswered
	// WhyReadOnly: guget cannot edit it.
	WhyReadOnly
	// WhyPinned and WhyHeld: an exact pin, or a hold with nothing newer
	// inside it.
	WhyPinned
	WhyHeld
	// WhyLinked: a project referencing its project ends lower (Cap).
	WhyLinked
	// WhyEntry: it shares its version entry with another project's
	// declaration of the package (With), which cannot take its own target.
	WhyEntry
	// WhyShared: another package (Package) takes its version from the same
	// definition and lacks its own target.
	WhyShared
	// WhyNeeds: what By says is not met by the update.
	WhyNeeds
)

// SettledMove is what an update does to one declaration.
type SettledMove struct {
	Ref Ref
	// Of is the index in SettleRequest.Packages.
	Of int
	// At is the version it is at, and Own the one it would move to alone:
	// past its hold when nothing newer is inside it. Own is empty when there
	// is none.
	At, Own string
	// To is the version it moves to, empty when it stays.
	To string
	// Along is set when another move of the package writes the entry it
	// takes its version from: it needs no edit of its own.
	Along bool
	Why   Why
	// By is what a move that stays waits for (WhyNeeds), or the package it
	// shares a definition with when no newer version fits both (WhyShared).
	By *Blocker
	// With is WhyEntry's other declaration, Package WhyShared's other
	// package, and Cap WhyLinked's.
	With    Ref
	Package string
	Cap     *Cap
	// Unread is what a source said about a package another project has beside
	// the entry, for WhyUnanswered, when that is the reason.
	Unread string
}

// Change is how far the move goes.
func (m SettledMove) Change() ecosystem.Change {
	return ecosystem.UpdateType(m.Ref.Project.Adapter.Versioning(), m.At, m.To)
}

// Compat is the compatibility of To with the declaration's project.
func (m SettledMove) Compat() ecosystem.Compatibility { return publishedAs(m.Ref, m.To).Compat }

// Settlement is the outcome of Settle.
type Settlement struct {
	// Moves are the declarations in scope, in the request's order.
	Moves []SettledMove
	// Outside are declarations of packages outside the scope that writing a
	// shared definition would move too, and that cannot: By says why.
	Outside []SettledMove
	// Reads are the versions, before they were lowered to settle, of the
	// packages that move. What they need may not be read yet
	// (ecosystem.UpdateReader): the caller reads it and settles again.
	Reads []Move
}

// Settle decides which version each declaration in scope moves to, and why
// one stays. It reads the rows alone. A package takes its targets with
// ChooseUpdate; the declarations of other projects that take their version
// from an entry it writes are weighed too, in scope or not. Packages that
// share a definition then get one version (SettleShared), and a move that
// needs another package goes ahead only when the update moves that one far
// enough (SettleBulk). A package a source did not answer for stays in every
// project.
func Settle(ws *Workspace, req SettleRequest) Settlement {
	pick := func(r Row) (string, bool) {
		if req.IncludePinned {
			return r.UpdatePastHolds(), r.State == Loading
		}
		return r.UpdateTo(), r.State == Loading
	}
	var s Settlement
	sharers := newSharers(ws)
	written := map[string]bool{}
	for _, refs := range req.Packages {
		for _, ref := range refs {
			if d := ref.Dependency(); d.VersionOwner != "" {
				written[entryKey(ref.Project.Ecosystem, d)] = true
			}
		}
	}
	// writes[k] is the index in s.Moves of the k-th edit.
	var writes []int
	along := map[int]int{} // by index, the move that writes its entry
	for of, refs := range req.Packages {
		first := len(s.Moves)
		state, unread := WhyNothing, ""
		for _, ref := range refs {
			row := NewRow([]Ref{ref}, "")
			own, loading := pick(row)
			if own == "" {
				own = row.PastHold
			}
			s.Moves = append(s.Moves, SettledMove{Ref: ref, Of: of, At: CurrentVersion(ref), Own: own})
			if loading {
				state = WhyLoading
			} else if state != WhyLoading && failed(ref) {
				state = WhyUnanswered
			}
		}
		outside := outsideUsers(sharers, refs)
		if state == WhyNothing {
			if unread = unreadBeside(outside, written); unread != "" {
				state = WhyUnanswered
			}
		}
		if state != WhyNothing {
			for i := range refs {
				m := &s.Moves[first+i]
				if m.Why, m.Unread = state, unread; state == WhyUnanswered && !m.Ref.Dependency().Edit.Supported {
					m.Why = WhyReadOnly
				}
			}
			continue
		}
		c, users := chooseWithUsers(refs, outside, written, UpdateOptions{SkipPins: !req.IncludePinned}, pick)
		index := make(map[Ref]int, len(refs))
		for i, ref := range refs {
			index[ref] = first + i
		}
		edits := map[int]bool{}
		for i, ref := range c.Edited {
			if at, ok := index[ref]; ok {
				s.Moves[at].To = c.Versions[i]
				writes, edits[at] = append(writes, at), true
			}
		}
		for i := range c.Capped {
			if at, ok := index[c.Capped[i].Ref]; ok {
				s.Moves[at].Why, s.Moves[at].Cap = WhyLinked, &c.Capped[i]
			}
		}
		for i := range refs {
			at := first + i
			m := &s.Moves[at]
			d := m.Ref.Dependency()
			switch {
			case edits[at]:
			case !d.Edit.Supported:
				m.Why, m.Cap = WhyReadOnly, nil
				continue
			case slices.Contains(c.Pins, m.Ref):
				if m.Why, m.Cap = WhyHeld, nil; d.Pinned {
					m.Why = WhyPinned
				}
				continue
			case !slices.Contains(c.Unchanged, m.Ref):
				writer := slices.IndexFunc(refs, func(w Ref) bool {
					return edits[index[w]] && w.Dependency().VersionOwner == d.VersionOwner && (sameEntry(w, m.Ref) || m.Ref.listsOver(w))
				})
				if writer < 0 {
					m.Why = WhyLoading // a project sharing its entry is
					continue
				}
				m.Along, along[at] = true, first+writer
				m.To = s.Moves[first+writer].To
			}
			if m.Why == WhyNothing && m.Own != "" && m.To != m.Own {
				if with := entryLimit(m, users, pick); with >= 0 {
					m.Why, m.With = WhyEntry, slices.Concat(refs, outside)[with]
				}
			}
		}
	}
	s.settle(ws, writes, req.EveryProject, pick)
	for at, writer := range along {
		m, w := &s.Moves[at], s.Moves[writer]
		if m.To != w.To {
			m.To, m.Why, m.By, m.Package = w.To, w.Why, w.By, w.Package
		}
	}
	return s
}

// settle settles the edits of s.Moves[writes[k]] together.
func (s *Settlement) settle(ws *Workspace, writes []int, everyProject bool, pick UpdatePick) {
	// The order of the packages and projects decides nothing.
	slices.SortStableFunc(writes, func(i, j int) int {
		a, b := s.Moves[i].Ref, s.Moves[j].Ref
		return cmp.Or(strings.Compare(PackageKey(a.Project.Ecosystem, a.Dependency().Name), PackageKey(b.Project.Ecosystem, b.Dependency().Name)),
			strings.Compare(a.Project.Manifest, b.Project.Manifest))
	})
	refs, to := make([]Ref, len(writes)), make([]string, len(writes))
	for k, at := range writes {
		refs[k], to[k] = s.Moves[at].Ref, s.Moves[at].To
	}
	chosen := slices.Clone(to)
	refs, to = WithSharers(ws, refs, to)
	shared := SettleShared(ws, refs, to, "", pick)
	for k, move := range shared {
		if move.With == "" {
			continue
		}
		to[k] = move.To
		if k < len(writes) {
			m := &s.Moves[writes[k]]
			m.To, m.Why, m.Package = move.To, WhyShared, move.With
		}
	}
	moves := BulkMovesOf(ws, refs, to, everyProject)
	for k, move := range shared {
		if move.Held != nil {
			moves[k].Needs = append([]Blocker{*move.Held}, moves[k].Needs...)
		}
	}
	for k, need := range SettleBulk(moves) {
		if need == nil {
			continue
		}
		why := WhyNeeds
		if need.Shares {
			why = WhyShared
		}
		if k < len(writes) {
			m := &s.Moves[writes[k]]
			m.To, m.Why, m.By = "", why, need
		} else if !need.Shares {
			s.Outside = append(s.Outside, SettledMove{Ref: refs[k], Of: -1, At: CurrentVersion(refs[k]), Own: to[k], Why: why, By: need})
		}
	}
	moving := map[int]bool{}
	for _, at := range writes {
		if s.Moves[at].To != "" {
			moving[s.Moves[at].Of] = true
		}
	}
	for k, at := range writes {
		if moving[s.Moves[at].Of] {
			s.Reads = append(s.Reads, Move{s.Moves[at].Ref, chosen[k]})
		}
	}
}

// failed reports whether a source of ref's package did not answer.
func failed(ref Ref) bool {
	a, d := ref.Assessment(), ref.Dependency()
	if a == nil || !FromRegistry(d) || d.Role == ecosystem.RoleVendored {
		return false
	}
	return a.Err != "" && !ecosystem.Deliberate(a.Err) || len(a.Unanswered) > 0
}

// entryKey is the package a file gives a version to, for the declarations
// that take it from there.
func entryKey(id ecosystem.ID, d ecosystem.Dependency) string {
	return d.VersionOwner + "\x00" + PackageKey(id, d.Name)
}

// outsideUsers are the declarations outside refs, those of one
// package, that take their version from an entry one of refs does.
func outsideUsers(sharers *sharers, refs []Ref) []Ref {
	var out []Ref
	for _, ref := range refs {
		for _, o := range sharers.of(ref.Project.Ecosystem, ref.Dependency()) {
			if !o.Project.Imported && o.Dependency().Role != ecosystem.RoleIndirect && !slices.Contains(refs, o) && !slices.Contains(out, o) && SharesEntry(ref, o) {
				out = append(out, o)
			}
		}
	}
	return out
}

// unreadBeside is what a source said about a package that a project of
// outside has beside the entry it shares, when versions of the entry can only
// be weighed with it (ecosystem.PeerBlockers), or "".
func unreadBeside(outside []Ref, written map[string]bool) string {
	for _, o := range outside {
		if _, ok := o.Project.Adapter.(ecosystem.PeerBlockers); !ok {
			continue
		}
		for i, d := range o.Project.Dependencies {
			beside := Ref{o.Project, i}
			if d.Role != ecosystem.RolePeer && failed(beside) && !written[entryKey(o.Project.Ecosystem, d)] && beside.Assessment().Err != "" {
				return fmt.Sprintf("%s (%s, beside it in %s)", beside.Assessment().Err, d.Name, o.Project.Name)
			}
		}
	}
	return ""
}

// chooseWithUsers is ChooseUpdate of refs and outside, the declarations that
// share an entry with them. The update leaves the other packages of outside's
// projects where they are, so a version that needs one of those moved
// (ecosystem.UpdateBlockers) is not one its project can use. written are the
// entries the update may write (entryKey), which SettleBulk weighs. users are
// refs and outside as they were judged.
func chooseWithUsers(refs, outside []Ref, written map[string]bool, opts UpdateOptions, pick UpdatePick) (c UpdateChoice, users []Ref) {
	users = append(slices.Clone(refs), outside...)
	for {
		c = ChooseUpdate(users, opts, pick)
		refused := false
		for i := len(refs); i < len(users); i++ {
			user := users[i]
			at := slices.IndexFunc(c.Edited, func(e Ref) bool { return e == user || SharesEntry(e, user) })
			if at < 0 || !updates.PolicyOrDefault(string(user.Project.Policy)).ChecksCompatibility() || !needsOutside(user, c.Versions[at], written) {
				continue
			}
			if without, ok := withoutVersion(user, c.Versions[at]); ok {
				users[i], refused = without, true
			}
		}
		if !refused {
			for i, limit := range c.Capped {
				if at := slices.Index(users, limit.By); at >= len(refs) {
					c.Capped[i].By = outside[at-len(refs)]
				}
			}
			return c, users
		}
	}
}

// needsOutside reports whether user's project needs a package moved, that the
// update does not write, before it can take version.
func needsOutside(user Ref, version string, written map[string]bool) bool {
	return slices.ContainsFunc(needsOf(user.Project, user.Project.Project, user.Dep, publishedAs(user, version), false), func(b ecosystem.Blocker) bool {
		need, ok := blockerOf(user, b)
		return ok && !slices.ContainsFunc(user.Project.Dependencies, func(d ecosystem.Dependency) bool {
			return SamePackage(user.Project.Ecosystem, d.Name, need.Name) && written[entryKey(user.Project.Ecosystem, d)]
		})
	})
}

// withoutVersion is ref with version marked as one its project cannot use;
// ok is false when it is marked already.
func withoutVersion(ref Ref, version string) (_ Ref, ok bool) {
	project := *ref.Project
	project.Assessments = slices.Clone(project.Assessments)
	a := &project.Assessments[ref.Dep]
	a.Versions = slices.Clone(a.Versions)
	v := project.Adapter.Versioning()
	for i := range a.Versions {
		if pv := &a.Versions[i]; sameVersion(v, pv.Version, version) && pv.Compat != ecosystem.Incompatible {
			pv.Compat, ok = ecosystem.Incompatible, true
		}
	}
	return Ref{&project, ref.Dep}, ok
}

// entryLimit is the index in users of the declaration that keeps the entry m
// writes below m's own target: one whose own target is older, or that has
// none; -1 when m shares its entry with none.
func entryLimit(m *SettledMove, users []Ref, pick UpdatePick) int {
	with := -1
	v := m.Ref.Project.Adapter.Versioning()
	for i, u := range users {
		if u == m.Ref || !SharesEntry(m.Ref, u) {
			continue
		}
		own, _ := pick(NewRow([]Ref{u}, ""))
		if own == "" || ecosystem.Newer(v, m.Own, own) {
			return i
		}
		if with < 0 {
			with = i
		}
	}
	return with
}
