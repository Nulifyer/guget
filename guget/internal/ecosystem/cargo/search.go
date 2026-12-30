package cargo

import (
	"errors"
	"fmt"
	"slices"
)

// This file is the part of Cargo's activate_deps_loop that takes a step
// back: when no candidate of a dependency can be activated, it returns to
// the newest choice that had a part in that and tries the choice's next
// candidate. Skipping the choices in between changes no result, since each
// would end the same way.

// searchSteps bounds the candidates one search tries.
const searchSteps = 50000

// noDecision stands for the workspace's members, which are always active.
const noDecision = -1

// errNoFit is a resolution Cargo refuses too: no versions fit together.
var errNoFit = errors.New("no versions fit together")

// search is what a resolution keeps to take steps back.
type search struct {
	decisions []*decision
	undo      []func()
	steps     int
	// bad are the packages that, active together, leave a dependency
	// without a candidate, by the dependency (resolveDep.key).
	bad map[string][][]string
}

func (s *search) onUndo(f func()) {
	if s != nil {
		s.undo = append(s.undo, f)
	}
}

func (s *search) rewind(to int) {
	for i := len(s.undo) - 1; i >= to; i-- {
		s.undo[i]()
	}
	s.undo = s.undo[:to]
}

// decision is one dependency given a candidate, and the state before it.
type decision struct {
	parent *pkgSummary
	info   depInfo
	next   int // the candidate to try next
	// by is the decision whose package asks for the dependency.
	by int
	// because are the decisions that rule out the candidates tried so far.
	because map[int]bool
	// conflicts are the packages that did, which Cargo remembers.
	conflicts []string
	// resumed is set once the search has come back to this decision.
	resumed bool
	// stepwise is set when because may lack a reason: the search then goes
	// back one decision at a time.
	stepwise bool
	chosen   *pkgSummary
	fresh    bool // chosen was not active before

	frames []depsFrame
	time   int
	undo   int
}

// resolveSearching is resolve with Cargo's backtracking.
func resolveSearching(q queryer, members []*pkgSummary) (*resolution, error) {
	r := newResolution(q, nil)
	r.search = &search{bad: map[string][][]string{}}
	if err := r.activateMembers(members); err != nil {
		return r, err
	}
	for {
		from, info, ok := r.popMostConstrained()
		if !ok {
			return r, nil
		}
		d := &decision{parent: from.parent, info: info, by: from.by, because: map[int]bool{}, time: r.time, undo: len(r.search.undo)}
		for _, f := range r.frames {
			d.frames = append(d.frames, *f)
		}
		for {
			ok, err := r.try(d)
			if err != nil {
				return r, err
			}
			if ok {
				break
			}
			if r.pending {
				return r, nil // resolved again once the missing index file is here
			}
			if d = r.stepBack(d); d == nil {
				return r, errNoFit
			}
		}
	}
}

// try activates d's next candidate that can be, and reports whether there
// was one.
func (r *resolution) try(d *decision) (bool, error) {
	for d.next < len(d.info.candidates) {
		if r.search.steps++; r.search.steps > searchSteps {
			return false, fmt.Errorf("%w: stopped after %d candidates", errBacktrack, searchSteps)
		}
		cand := d.info.candidates[d.next]
		d.next++
		prev := r.activations[cand.slot()]
		if prev != nil && prev != cand {
			r.blame(d, prev.id())
			continue
		}
		if holder, ok := r.links[cand.links]; ok && cand.links != "" && holder != cand.id() {
			r.blame(d, holder)
			continue
		}
		if err := r.q.pick(d.info.dep, cand); err != nil {
			return false, err
		}
		frame, err := r.activate(d.parent, d.info.dep, cand, d.info.features, false)
		if errors.Is(err, errConflict) {
			d.conflicts = append(d.conflicts, d.parent.id())
			continue
		}
		if err != nil {
			return false, err
		}
		if known := r.knownBad(frame, cand.id()); known != nil {
			for _, id := range known {
				if id != cand.id() {
					r.blame(d, id)
				}
			}
			r.search.rewind(d.undo)
			continue
		}
		if frame != nil {
			frame.by = len(r.search.decisions)
			r.push(frame)
		}
		d.chosen, d.fresh = cand, prev == nil
		r.search.decisions = append(r.search.decisions, d)
		return true, nil
	}
	return false, nil
}

// blame notes that the active package id rules out a candidate of d.
func (r *resolution) blame(d *decision, id string) {
	d.because[r.decisionOf(id)] = true
	d.conflicts = append(d.conflicts, id)
}

// knownBad is why one of frame's dependencies is known to have no
// candidate while the packages now active are, or nil.
func (r *resolution) knownBad(frame *depsFrame, cand string) []string {
	if frame == nil {
		return nil
	}
	active := func(id string) bool {
		return id == cand || slices.ContainsFunc(r.order, func(s *pkgSummary) bool { return s.id() == id })
	}
	for _, info := range frame.siblings {
		for _, ids := range r.search.bad[info.dep.key()] {
			if !slices.ContainsFunc(ids, func(id string) bool { return !active(id) }) {
				return ids
			}
		}
	}
	return nil
}

// key is what Cargo compares two dependencies by.
func (d *resolveDep) key() string {
	return fmt.Sprintf("%q", []any{d.source, d.pkgName, d.nameInToml, d.reqText, d.locked, d.features, d.defaultFeatures, d.optional, d.dev})
}

// decisionOf is the decision that activated the package, or noDecision for
// a member.
func (r *resolution) decisionOf(id string) int {
	for i, d := range r.search.decisions {
		if d.fresh && d.chosen.id() == id {
			return i
		}
	}
	return noDecision
}

// stepBack returns to the newest decision with a part in d having no
// candidate left, as it was before its choice, or nil when there is none.
func (r *resolution) stepBack(d *decision) *decision {
	s := r.search
	because := map[int]bool{d.by: true}
	for i := range d.because {
		because[i] = true
	}
	if !d.resumed {
		s.bad[d.info.dep.key()] = append(s.bad[d.info.dep.key()], append([]string{}, d.conflicts...))
	}
	stepwise := d.stepwise
	if d.by != noDecision && !s.decisions[d.by].fresh && !d.resumed {
		// A package already active was asked for more features. Cargo goes
		// back to where the package was activated, past the request, and
		// from there one choice at a time.
		delete(because, d.by)
		because[r.decisionOf(d.parent.id())] = true
		stepwise = true
	}
	to := noDecision
	for i := range because {
		to = max(to, i)
	}
	if d.stepwise {
		to = len(s.decisions) - 1
	}
	if to == noDecision {
		return nil
	}
	back := s.decisions[to]
	s.rewind(back.undo)
	s.decisions = s.decisions[:to]
	r.time, r.frames = back.time, nil
	for _, f := range back.frames {
		r.frames = append(r.frames, &f)
	}
	delete(because, to)
	for i := range because {
		back.because[i] = true
	}
	back.resumed, back.stepwise = true, back.stepwise || stepwise
	return back
}
