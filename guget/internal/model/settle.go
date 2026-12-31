package model

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/updates"
)

// SettleRequest is an update: of many packages at once (the TUI's Ctrl+U, the
// CLI's update without a package), or of one (u, U and v, update PACKAGE).
type SettleRequest struct {
	// Packages are the declarations in scope, those of one package together.
	Packages [][]Ref
	// IncludePinned moves exact pins too, and takes holds past themselves
	// where they have a form that follows (Row.BoundHold): the others stay
	// inside. It is for a request without a Pick. A version past one that does
	// not fit is lowered, as that of any other declaration.
	IncludePinned bool
	// EveryProject is set for an update of all projects
	// (ecosystem.LinkedBlockers). Without it the update changes the projects
	// of Packages, and in others only what shares a version with them.
	EveryProject bool
	// Pick, when set, is the version each declaration of Packages is asked
	// to move to, in place of its update target, and Options how it is
	// treated.
	Pick    UpdatePick
	Options UpdateOptions
	// Needs is what becomes of a move that needs another package moved.
	Needs Needs
}

// Needs says what an update does when a version it writes needs another
// package moved.
type Needs int

const (
	// HoldBack: the move stays, unless the update moves that package far
	// enough itself (Ctrl+U, update).
	HoldBack Needs = iota
	// AddNeeded: the package is moved too, to its own update target or the
	// newest version that fits (u, update PACKAGE).
	AddNeeded
	// IgnoreNeeds: the versions picked are written as they are, whatever
	// else has a say in them (v, --version).
	IgnoreNeeds
)

// Role is how a declaration came into an update.
type Role int

const (
	// RoleAsked: it is in the request.
	RoleAsked Role = iota
	// RoleNeeded: a move needs it moved (AddNeeded).
	RoleNeeded
	// RoleSharer: it takes its version from an entry or a definition the
	// update writes.
	RoleSharer
)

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
	// WhyNeeds: what By says is not met by the update. To is then the newest
	// version that does without, if there is one.
	WhyNeeds
)

// SettledMove is what an update does to one declaration.
type SettledMove struct {
	Ref  Ref
	Role Role
	// Of is the index in SettleRequest.Packages, or -1.
	Of int
	// At is the version it is at, and Own the one it would move to alone:
	// past its hold when nothing newer is inside it. Own is empty when there
	// is none.
	At, Own string
	// To is the version it moves to, empty when it stays.
	To string
	// Along is set when another move writes the entry or definition it takes
	// its version from: it needs no edit of its own.
	Along bool
	Why   Why
	// By is what a move that stays waits for, or what keeps one below its
	// own target (WhyNeeds), or the package it
	// shares a definition with when no newer version fits both (WhyShared).
	By *Blocker
	// With is WhyEntry's other declaration, Package WhyShared's other
	// package, and Cap WhyLinked's.
	With    Ref
	Package string
	Cap     *Cap
	// Unread is what a source said, and of which package in which project,
	// for WhyUnanswered when the package's own declarations in scope were
	// answered: another user of the entry was not, or a package beside it.
	Unread string
	// SameEntry is set for a sharer that is another user of an entry the
	// update writes for its package, rather than of a definition it writes
	// for another one.
	SameEntry bool
	// Bound is set for a declaration kept inside its hold, as the hold has no
	// form to go past it: one with nothing newer inside, and with
	// IncludePinned also one that moves there.
	Bound bool
	// Lacks is set for a sharer whose source does not list To (IgnoreNeeds).
	Lacks bool
	// Limits are what keeps it, once the update is made, below Over, the
	// version its target takes without them (Row.Limits, Offer.Capped): what
	// the other packages allow at the versions the update leaves them at.
	Limits []Blocker
	Over   string
}

// NeedsYes reports whether the move takes an exact pin along, or goes past a
// hold: the user has to agree to it.
func (m SettledMove) NeedsYes() bool {
	d := m.Ref.Dependency()
	crosses, _ := HoldCrossing(d, m.Ref.Project.Adapter.Versioning(), m.To)
	return m.To != "" && (d.Pinned || crosses)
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
	// Reads are the versions of the packages that move, before they were
	// lowered to settle and as written, and those of packages outside the
	// scope that a shared definition moves too. What they need may not be read
	// yet (ecosystem.UpdateReader): the caller reads it and settles again.
	Reads []Move

	// Passed are the limits and needs of projects linked to the ones the
	// update changes, which it leaves alone and does not meet. There are none
	// with IgnoreNeeds.
	Passed []PassedNeed

	// The rest is for an update that does not hold moves back (Needs).

	// Also are the declarations the update moves besides those in scope: the
	// needed ones, and the sharers, which are Along.
	Also []SettledMove
	// Stop is the need nothing meets, and Waiting a needed package whose
	// versions have not arrived; nothing moves then.
	Stop    *Blocker
	Waiting string
	// Linked are the versions linked projects share (UpdateChoice.Linked).
	Linked []string

	tooNew []tooNew
}

// PassedNeed is what the moves of Packages[Of] need of a project the update
// leaves alone.
type PassedNeed struct {
	Of int
	Blocker
}

// settleOnce is Settle with each entry at its newest version or where it is;
// what keeps one that several projects use from moving goes to tooNew.
func settleOnce(ws *Workspace, req SettleRequest, rows rowMemo) Settlement {
	pick, opts := req.Pick, req.Options
	if pick == nil {
		opts = UpdateOptions{SkipPins: !req.IncludePinned}
		pick = func(r Row) (string, bool) {
			if req.IncludePinned && !r.BoundHold() {
				return r.UpdatePastHolds(), r.State == Loading
			}
			return r.UpdateTo(), r.State == Loading
		}
	}
	opts.rows = rows
	var s Settlement
	sharers := newSharers(ws)
	users := &coupling{ws: ws, sharers: sharers, definitions: true}
	unknown := unread // a source failed for a user of an entry
	if req.Needs == HoldBack {
		unknown = failed
	}
	beside := map[*Project]string{}
	reach := newReach(req)
	// writes[k] is the index in s.Moves of the k-th edit.
	var writes []int
	along := map[int]int{} // by index, the move that writes its entry
	for of, refs := range req.Packages {
		first := len(s.Moves)
		state := WhyNothing
		for _, ref := range refs {
			row := rows.of(ref, "")
			own, loading := pick(row)
			bound := (own == "" || req.IncludePinned) && ref.Dependency().Edit.Supported && row.BoundHold()
			m := SettledMove{Ref: ref, Of: of, At: row.Current, Own: cmp.Or(own, row.PastHold), Bound: bound}
			if bound && own == "" && req.Needs == HoldBack {
				m.Why = WhyHeld
			}
			s.Moves = append(s.Moves, m)
			switch {
			case req.Needs == HoldBack && loading:
				state = WhyLoading
			case state == WhyNothing && req.Needs != IgnoreNeeds && unknown(ref):
				state = WhyUnanswered
			}
		}
		if state != WhyNothing {
			for i := range refs {
				m := &s.Moves[first+i]
				if m.Why = state; state == WhyUnanswered && !m.Ref.Dependency().Edit.Supported {
					m.Why = WhyReadOnly
				}
			}
			continue
		}
		var outside []Ref
		stays := make([]bool, len(refs))
		if req.Needs != IgnoreNeeds {
			outside = outsideUsers(sharers, refs)
			said := map[string]string{}
			for i, ref := range refs {
				d := ref.Dependency()
				entry := entryKey(ref.Project.Ecosystem, d) + "\x00" + VersionDefinition(ref.Project.Ecosystem, d)
				unread, known := said[entry]
				if !known || d.VersionOwner == "" {
					unread = unreadUser(ref, users.consumers(ref), unknown, beside)
					said[entry] = unread
				}
				s.Moves[first+i].Unread, stays[i] = unread, unread != ""
			}
		}
		c, weighed := chooseWithUsers(refs, stays, outside, reach, opts, pick)
		s.Linked = append(s.Linked, c.Linked...)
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
				m.Why, m.Cap, m.Unread = WhyReadOnly, nil, ""
				continue
			case stays[i]:
				m.Why, m.Cap = WhyUnanswered, nil
				continue
			case slices.Contains(c.Pins, m.Ref):
				if m.Why, m.Cap = WhyHeld, nil; d.Pinned {
					m.Why = WhyPinned
				}
				continue
			case m.Why == WhyHeld:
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
				if with := entryLimit(m, weighed, pick, rows); with >= 0 {
					m.Why, m.With = WhyEntry, slices.Concat(refs, outside)[with]
				}
			}
		}
	}
	s.settle(ws, sharers, writes, req, reach, pick)
	for at, writer := range along {
		m, w := &s.Moves[at], s.Moves[writer]
		if m.To != w.To {
			m.To, m.Why, m.By, m.Package = w.To, w.Why, w.By, w.Package
		}
	}
	return s
}

// settle settles the edits of s.Moves[writes[k]] together.
func (s *Settlement) settle(ws *Workspace, sharers *sharers, writes []int, req SettleRequest, reach *reach, pick UpdatePick) {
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
	if req.Needs == IgnoreNeeds {
		s.addSharers(&coupling{ws: ws, sharers: sharers, definitions: true}, refs, to)
		return
	}
	chosen := slices.Clone(to)
	if req.Needs == HoldBack {
		refs, to = WithSharers(ws, refs, to)
	}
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
	if req.Needs == AddNeeded {
		s.addNeeded(ws, sharers, writes, shared, req, reach)
		return
	}
	moves := bulkMovesOf(ws, sharers, refs, to, req.EveryProject)
	for k, move := range shared {
		if move.Held != nil {
			moves[k].Needs = append([]Blocker{*move.Held}, moves[k].Needs...)
		}
	}
	held := SettleBulk(moves)
	s.tooNew = tooNewInBulk(ws, sharers, refs, moves, held, req)
	for k, need := range held {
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
			if m := s.Moves[at]; m.To != "" && m.To != chosen[k] {
				s.Reads = append(s.Reads, Move{m.Ref, m.To})
			}
		}
	}
	for k := len(writes); k < len(refs); k++ {
		if held[k] == nil {
			s.Reads = append(s.Reads, Move{refs[k], to[k]})
		}
	}
}

// addNeeded moves what the edits of s.Moves[writes[k]] need along with them
// (coupling), and lists it with what shares their versions. shared are the
// versions their definitions leave them. When a need cannot be met nothing
// moves.
func (s *Settlement) addNeeded(ws *Workspace, sharers *sharers, writes []int, shared []SharedMove, req SettleRequest, reach *reach) {
	var asked []Move
	for k, at := range writes {
		m := &s.Moves[at]
		if held := shared[k].Held; held != nil {
			m.To, m.Why, m.By = "", WhyShared, held
			continue
		}
		asked = append(asked, Move{m.Ref, m.To})
	}
	if len(asked) == 0 {
		return
	}
	t := &coupling{ws: ws, sharers: sharers, everyProject: req.EveryProject, definitions: true, reach: reach, pastHolds: req.IncludePinned}
	all, stop, ok := t.together(asked)
	if !ok {
		s.Stop, s.Waiting = stop, t.waiting
		if t.waiting == "" {
			s.tooNew = t.tooNewAlone(asked)
		}
		for _, at := range writes {
			if m := &s.Moves[at]; m.To != "" {
				m.To, m.Why, m.By = "", WhyNeeds, stop
			}
		}
		return
	}
	s.Passed = t.passedBy(all, all, 0)
	for _, move := range all[len(asked):] {
		row := NewRow([]Ref{move.Ref}, "")
		s.Also = append(s.Also, SettledMove{Ref: move.Ref, Role: RoleNeeded, Of: -1, At: CurrentVersion(move.Ref), Own: cmp.Or(row.UpdateTo(), row.PastHold), To: move.To})
	}
	refs, to := make([]Ref, len(all)), make([]string, len(all))
	for i, move := range all {
		refs[i], to[i] = move.Ref, move.To
	}
	s.addSharers(t, refs, to)
	s.Reads = all
	for _, m := range s.Also {
		if m.Role == RoleSharer {
			s.Reads = append(s.Reads, Move{m.Ref, m.To})
		}
	}
}

// addSharers lists the declarations that move because refs[i] moves to to[i]:
// those that take their version from the same entry or definition.
func (s *Settlement) addSharers(t *coupling, refs []Ref, to []string) {
	listed := map[Ref]bool{}
	named := map[string]bool{} // packages a project declares
	name := func(ref Ref) string {
		return entryKey(ref.Project.Ecosystem, ref.Dependency())
	}
	list := func(ref Ref) { listed[ref], named[name(ref)] = true, true }
	for _, m := range s.Moves {
		list(m.Ref)
	}
	for _, ref := range refs {
		list(ref)
	}
	var files []SettledMove
	for i, ref := range refs {
		id, d := ref.Project.Ecosystem, ref.Dependency()
		for _, c := range t.consumers(ref) {
			o := c.Dependency()
			same := SamePackage(id, o.Name, d.Name)
			if listed[c] || o.Role == ecosystem.RoleIndirect || same && (!SharesEntry(ref, c) && !readsFrom(c, ref) || o.Role == ecosystem.RoleManaged && o.VersionOwner == c.Project.Manifest) {
				continue // the entry itself moves no one
			}
			listed[c] = true
			m := SettledMove{Ref: c, Role: RoleSharer, Of: -1, At: CurrentVersion(c), To: to[i], Along: true, SameEntry: same, Lacks: lacks(c, to[i], same)}
			if c.Project.Imported {
				files = append(files, m)
				continue
			}
			named[name(c)] = true
			s.Also = append(s.Also, m)
		}
	}
	for _, m := range files {
		// A file projects import is listed for what none of them declares.
		if !named[name(m.Ref)] {
			named[name(m.Ref)] = true
			s.Also = append(s.Also, m)
		}
	}
}

// readsFrom reports whether c takes its version from ref, the entry an
// imported file has of its own.
func readsFrom(c, ref Ref) bool {
	d, o := ref.Dependency(), c.Dependency()
	return ref.Project.Imported && d.VersionOwner == ref.Project.Manifest && !c.Project.Imported && o.EffectiveSpec == d.EffectiveSpec && o.Condition == d.Condition
}

// lacks reports whether ref's source answered and does not list version, in
// the one spelling a definition gives it when ref is another package.
func lacks(ref Ref, version string, same bool) bool {
	a := ref.Assessment()
	if a == nil || a.Err != "" || len(a.Versions) == 0 {
		return false
	}
	if same {
		_, ok := findVersion(ref.Project.Adapter.Versioning(), a.Versions, version)
		return !ok
	}
	return !spells(ref, version)
}

// failed reports whether a source of ref's package did not answer.
func failed(ref Ref) bool {
	a := ref.Assessment()
	return unread(ref) || a != nil && len(a.Unanswered) > 0 && FromRegistry(ref.Dependency()) && ref.Dependency().Role != ecosystem.RoleVendored
}

// unread reports whether nothing is known of ref's package because of that.
func unread(ref Ref) bool {
	a, d := ref.Assessment(), ref.Dependency()
	return a != nil && FromRegistry(d) && d.Role != ecosystem.RoleVendored && a.Err != "" && !ecosystem.Deliberate(a.Err)
}

// reach is what an update may write.
type reach struct {
	// all is set when it may write every declaration.
	all bool
	// written are the entries (entryKey) it writes, or with needed packages
	// (AddNeeded) those its projects use, and projects its projects.
	written  map[string]bool
	projects map[string]bool
	adds     bool
}

func newReach(req SettleRequest) *reach {
	r := &reach{written: map[string]bool{}, projects: map[string]bool{}, adds: req.Needs == AddNeeded}
	r.all = r.adds && req.EveryProject
	for _, refs := range req.Packages {
		for _, ref := range refs {
			if d := ref.Dependency(); d.VersionOwner != "" {
				r.written[entryKey(ref.Project.Ecosystem, d)] = true
			}
			if !r.adds || r.projects[ref.Project.Manifest] {
				continue
			}
			r.projects[ref.Project.Manifest] = true
			for _, d := range ref.Project.Dependencies {
				if d.VersionOwner != "" {
					r.written[entryKey(ref.Project.Ecosystem, d)] = true
				}
			}
		}
	}
	return r
}

// takes reports whether the update may write ref.
func (r *reach) takes(ref Ref) bool {
	return r == nil || r.all || r.projects[ref.Project.Manifest] || r.written[entryKey(ref.Project.Ecosystem, ref.Dependency())]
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
	in := make(map[Ref]bool, len(refs))
	for _, ref := range refs {
		in[ref] = true
	}
	// Two projects that take an entry alike share it with the same others,
	// save those of their own, which the other one finds.
	type user struct {
		owner, spec, condition, ref string
		via                         ecosystem.Via
	}
	looked := map[user][]string{}
	for _, ref := range refs {
		d := ref.Dependency()
		as := user{d.VersionOwner, d.EffectiveSpec, d.Condition, d.VersionRef, d.Via}
		if by := looked[as]; d.VersionRef != "" && (len(by) > 1 || slices.Contains(by, ref.Project.Manifest)) {
			continue
		}
		looked[as] = append(looked[as], ref.Project.Manifest)
		for _, o := range sharers.of(ref.Project.Ecosystem, d) {
			if !in[o] && !o.Project.Imported && o.Dependency().Role != ecosystem.RoleIndirect && SharesEntry(ref, o) {
				out, in[o] = append(out, o), true
			}
		}
	}
	return out
}

// unreadUser is what a source said that did not answer (unknown) for one of
// users, the declarations that take their version from where ref does, or "".
// When they are of several projects it may also have failed for a package one
// of those has beside the entry, whose versions can only be weighed with it
// (ecosystem.PeerBlockers); beside has that for the projects looked at.
func unreadUser(ref Ref, users []Ref, unknown func(Ref) bool, beside map[*Project]string) string {
	users = slices.DeleteFunc(users, func(u Ref) bool { return u.Dependency().Role == ecosystem.RoleIndirect })
	for _, u := range users {
		// An imported file's own entry counts here only as a pin: the projects
		// that reference the package are users of their own.
		if u != ref && (!u.Project.Imported || len(u.Dependency().PinsFor) > 0) && unknown(u) {
			return fmt.Sprintf("%s (%s in %s)", sourceSaid(u), u.Dependency().Name, u.Project.Name)
		}
	}
	if !severalProjects(users) {
		return ""
	}
	for _, u := range users {
		if _, ok := u.Project.Adapter.(ecosystem.PeerBlockers); !ok || u.Project.Imported {
			continue
		}
		said, known := beside[u.Project]
		if !known {
			for i, d := range u.Project.Dependencies {
				if ref := (Ref{u.Project, i}); d.Role != ecosystem.RolePeer && unread(ref) {
					said = fmt.Sprintf("%s (%s, beside it in %s)", sourceSaid(ref), d.Name, u.Project.Name)
					break
				}
			}
			beside[u.Project] = said
		}
		if said != "" {
			return said
		}
	}
	return ""
}

// sourceSaid is the error of the source that did not answer for ref (failed).
func sourceSaid(ref Ref) string {
	a := ref.Assessment()
	if a.Err == "" {
		return a.Unanswered[0].Err
	}
	return strings.TrimPrefix(a.Err, ref.Dependency().Name+": ")
}

// severalProjects reports whether users are declarations of more than one
// project.
func severalProjects(users []Ref) bool {
	first := ""
	return slices.ContainsFunc(users, func(u Ref) bool {
		if u.Project.Imported {
			return false
		}
		if first == "" {
			first = u.Project.Manifest
		}
		return u.Project.Manifest != first
	})
}

// chooseWithUsers is ChooseUpdate of refs and outside, the declarations that
// share an entry with them. The update leaves the other packages of outside's
// projects where they are, so a version that needs one of those moved
// (ecosystem.UpdateBlockers) is not one its project can use. reach is what the
// update may write, which settle weighs. users are refs and outside as they
// were judged. refs[i] does not move when stays[i].
func chooseWithUsers(refs []Ref, stays []bool, outside []Ref, reach *reach, opts UpdateOptions, pick UpdatePick) (c UpdateChoice, users []Ref) {
	users = append(slices.Clone(refs), outside...)
	for i := range refs {
		if stays[i] {
			users[i] = withoutNewer(refs[i])
		}
	}
	for {
		c = ChooseUpdate(users, opts, pick)
		refused := false
		for i := len(refs); i < len(users); i++ {
			user := users[i]
			at := slices.IndexFunc(c.Edited, func(e Ref) bool { return e == user || SharesEntry(e, user) })
			if at < 0 || !updates.PolicyOrDefault(string(user.Project.Policy)).ChecksCompatibility() || !needsOutside(user, users, c.Versions[at], reach) {
				continue
			}
			if without, ok := withoutVersions(user, c.Versions[at]); ok {
				users[i], refused = without, true
			}
		}
		if !refused {
			asked := func(ref Ref) Ref {
				at := slices.Index(users, ref)
				if at < len(refs) {
					return refs[at]
				}
				return outside[at-len(refs)]
			}
			for i, limit := range c.Capped {
				c.Capped[i].Ref, c.Capped[i].By = asked(limit.Ref), asked(limit.By)
			}
			return c, users
		}
	}
}

// needsOutside reports whether user's project needs a package moved, that the
// update does not write, before it can take version. An update that adds what
// it needs passes the needs of projects without a user of the entry
// (Settlement.Passed).
func needsOutside(user Ref, users []Ref, version string, reach *reach) bool {
	return slices.ContainsFunc(needsOf(user.Project, user.Project.Project, user.Dep, publishedAs(user, version), false), func(b ecosystem.Blocker) bool {
		need, ok := blockerOf(user, b)
		if !ok {
			return false
		}
		in := user.Project
		if reach.adds {
			at := slices.IndexFunc(users, func(u Ref) bool { return u.Project.Manifest == need.Project })
			if at < 0 {
				return false
			}
			in = users[at].Project
		}
		for i, d := range in.Dependencies {
			if SamePackage(in.Ecosystem, d.Name, need.Name) && reach.takes(Ref{in, i}) {
				return false
			}
		}
		return true
	})
}

// withoutVersions is ref with versions marked as ones its project cannot use;
// ok is false when they are all marked already.
func withoutVersions(ref Ref, versions ...string) (_ Ref, ok bool) {
	project := *ref.Project
	project.Assessments = slices.Clone(project.Assessments)
	a := &project.Assessments[ref.Dep]
	a.Versions = slices.Clone(a.Versions)
	v := project.Adapter.Versioning()
	mark := func(is func(ecosystem.PublishedVersion) bool) (found bool) {
		for i := range a.Versions {
			if pv := &a.Versions[i]; is(*pv) {
				ok, found = ok || pv.Compat != ecosystem.Incompatible, true
				pv.Compat = ecosystem.Incompatible
			}
		}
		return found
	}
	spelled := map[string]bool{}
	for _, version := range versions {
		spelled[version] = true
	}
	if !mark(func(pv ecosystem.PublishedVersion) bool { return spelled[pv.Version] }) {
		for _, version := range versions {
			mark(func(pv ecosystem.PublishedVersion) bool { return sameVersion(v, pv.Version, version) })
		}
	}
	return Ref{&project, ref.Dep}, ok
}

// withoutNewer is ref without the versions newer than the one it is at.
func withoutNewer(ref Ref) Ref {
	project := *ref.Project
	project.Assessments = slices.Clone(project.Assessments)
	a := &project.Assessments[ref.Dep]
	v, at := project.Adapter.Versioning(), CurrentVersion(ref)
	a.Versions = slices.DeleteFunc(slices.Clone(a.Versions), func(pv ecosystem.PublishedVersion) bool {
		return at == "" || ecosystem.Newer(v, pv.Version, at)
	})
	return Ref{&project, ref.Dep}
}

// entryLimit is the index in users of the declaration that keeps the entry m
// writes below m's own target: one whose own target is older, or that has
// none; -1 when m shares its entry with none.
func entryLimit(m *SettledMove, users []Ref, pick UpdatePick, rows rowMemo) int {
	with := -1
	v := m.Ref.Project.Adapter.Versioning()
	for i, u := range users {
		if u == m.Ref || !SharesEntry(m.Ref, u) {
			continue
		}
		own, _ := pick(rows.of(u, ""))
		if own == "" || ecosystem.Newer(v, m.Own, own) {
			return i
		}
		if with < 0 {
			with = i
		}
	}
	return with
}
