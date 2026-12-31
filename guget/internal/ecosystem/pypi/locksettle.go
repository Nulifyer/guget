package pypi

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// The solvers here find the versions a lockfile ends with when its old
// entries conflict with an edit: they keep each old version they can, and
// go back on a choice as the tools do. uv and Poetry search with PubGrub
// (pubSolver), PDM and pip-compile with resolvelib (libSolver). The writers
// use them only after their plain pass fails, and refuse what they cannot
// follow.

// settleLimit bounds a search: past it the lockfile is left to the tool.
const settleLimit = 2000

// lockDep is a requirement as a solver weighs it.
type lockDep struct {
	name   string
	spec   string
	c      constraint
	extras []string
	from   string // the package that requires it, "" for the project
	// partly is set when only some Pythons of the project need it.
	partly bool
	// direct is set for what a package with extras requires of itself: the
	// very version, which counts before every other requirement.
	direct bool
	// split names, in place of from, who asks when pip split the
	// requirement from one with extras: askedByItself, or askedByNone.
	split string
	// pdm is the requirement as PDM weighs it, for pdm.lock.
	pdm *pdmReq
	// id tells one requirement of a search from another like it.
	id int
}

const (
	askedByItself = "<itself>"
	askedByNone   = "<none>"
)

// asker is who pip says asks for d first.
func (d lockDep) asker() string {
	if d.split != "" {
		return d.split
	}
	return d.from
}

// splitAsker is lockDep.split for the plain part of name[extra]>=1: pip then
// takes the requirement itself for the asker, and names it when it spells the
// name in another way.
func splitAsker(name string) string {
	if normalize(name) == name {
		return askedByNone
	}
	return askedByItself
}

// withExtras is the name a libSolver gives a package asked for with extras,
// as resolvelib's users do: a package of its own, which requires the plain
// one at its version.
func withExtras(name string, extras []string) string {
	if len(extras) == 0 {
		return name
	}
	set := map[string]bool{}
	for _, x := range extras {
		set[normalize(x)] = true
	}
	return name + "[" + strings.Join(sortedKeys(set), ",") + "]"
}

// splitExtraName is withExtras undone.
func splitExtraName(name string) (string, []string) {
	base, rest, ok := strings.Cut(name, "[")
	if !ok {
		return name, nil
	}
	return base, strings.Split(strings.TrimSuffix(rest, "]"), ",")
}

// newLockDep reads spec. why is set for one guget does not read, or that
// asks for a pre-release: it names one other than to stay below it or to
// leave it out.
func newLockDep(name, spec string) (d lockDep, why string) {
	c, err := parseConstraint(spec)
	if err != nil {
		return lockDep{}, "guget does not read " + name + " " + spec
	}
	asks := slices.ContainsFunc(slices.Concat(c.alts...), func(cl clause) bool {
		return !cl.any && cl.op != "<" && cl.op != "!=" && cl.v.IsPrerelease()
	})
	if asks {
		return lockDep{}, name + " " + spec + " asks for a pre-release"
	}
	return lockDep{name: name, spec: spec, c: c}, ""
}

// because adds what stopped the search to a why that names only a version
// with other requirements.
func because(why, stopped string) string {
	if !strings.Contains(why, " requires other packages") {
		return why
	}
	return why + ": " + strings.TrimPrefix(stopped, uvUnresolved)
}

// unlike says how the packages found differ from the ones locked.
func unlike(found map[string]Version, locked []string) string {
	for _, name := range locked {
		if _, in := found[name]; !in {
			return name + " is no longer required"
		}
	}
	return "the packages differ"
}

func allowedBy(deps []lockDep, v Version) bool {
	return !slices.ContainsFunc(deps, func(d lockDep) bool { return !d.c.allows(v) })
}

// pickable are page's versions the tools try for name under deps, newest
// first, and unfit those of them their Python rule passes over. why is set
// when they might take a pre-release or a yanked version, or guget cannot
// read which Pythons one runs on.
func pickable(name string, page *projectPage, deps []lockDep, takes func(Version) (fits, ok bool)) (out, unfit []Version, why string) {
	pre := false
	for _, v := range slices.Backward(page.versions) {
		if !allowedBy(deps, v) {
			continue
		}
		if _, yanked := page.yanked[v.String()]; yanked {
			if slices.ContainsFunc(deps, func(d lockDep) bool { return d.c.exactPin() }) {
				return nil, nil, name + " is pinned to a yanked version"
			}
			continue
		}
		if v.IsPrerelease() {
			pre = true
			continue
		}
		fits, ok := takes(v)
		if !ok {
			return nil, nil, name + " " + v.String() + " has a Python requirement guget does not read"
		}
		if fits {
			out = append(out, v)
		} else {
			unfit = append(unfit, v)
		}
	}
	if pre && (len(out) == 0 || slices.ContainsFunc(deps, func(d lockDep) bool { return d.c.explicitPrerelease() })) {
		return nil, nil, name + " has a pre-release its range allows"
	}
	if len(unfit) > 0 && slices.ContainsFunc(deps, func(d lockDep) bool { return d.partly }) {
		return nil, nil, name + " is for some Pythons only"
	}
	return out, unfit, ""
}

// pubSolver decides one package at a time. A version whose requirements
// rule out a package already decided is passed over, and a package left
// without a version sends the search back to the latest choice that caused
// it.
type pubSolver struct {
	root []lockDep
	// pick is the version to try next for name under deps, none of tried.
	pick func(name string, deps []lockDep, tried map[string]bool) (v Version, ok bool, why string, err error)
	// requires are the requirements of name at v with extras.
	requires func(name string, v Version, extras []string) ([]lockDep, string, error)
	// next picks the package to decide among open, in the order required.
	next func(open []string, deps map[string][]lockDep) (string, string, error)
}

// pubChoice is one decided package: the versions passed over, and the
// packages to blame for them.
type pubChoice struct {
	name  string
	v     Version
	tried map[string]bool
	blame map[string]bool
}

// solve is the version of every package the project reaches, or nil when no
// set of versions fits.
func (s *pubSolver) solve() (map[string]Version, string, error) {
	var stack []*pubChoice
	var at *pubChoice // the package being decided
	for range settleLimit {
		deps, open, why, err := s.state(stack)
		if err != nil || why != "" {
			return nil, why, err
		}
		if at == nil {
			if len(open) == 0 {
				out := map[string]Version{}
				for _, c := range stack {
					out[c.name] = c.v
				}
				return out, "", nil
			}
			name, why, err := s.next(open, deps)
			if err != nil || why != "" {
				return nil, why, err
			}
			at = &pubChoice{name: name, tried: map[string]bool{}, blame: map[string]bool{}}
		}
		v, ok, why, err := s.pick(at.name, deps[at.name], at.tried)
		if err != nil || why != "" {
			return nil, why, err
		}
		if !ok {
			blameDeps(at.blame, deps[at.name])
			i := len(stack) - 1
			for i >= 0 && !at.blame[stack[i].name] {
				i--
			}
			if i < 0 {
				return nil, "", nil
			}
			back := stack[i]
			stack = stack[:i]
			delete(at.blame, back.name)
			maps.Copy(back.blame, at.blame)
			back.tried[back.v.String()] = true
			at = back
			continue
		}
		at.v = v
		after, _, why, err := s.state(append(slices.Clip(stack), at))
		if err != nil || why != "" {
			return nil, why, err
		}
		clash := false
		for _, c := range stack {
			if !allowedBy(after[c.name], c.v) {
				clash = true
				at.blame[c.name] = true
				blameDeps(at.blame, after[c.name])
			}
		}
		delete(at.blame, at.name)
		if clash || !allowedBy(after[at.name], v) {
			at.tried[v.String()] = true
			continue
		}
		stack, at = append(stack, at), nil
	}
	return nil, "needs a full resolution: too many versions conflict", nil
}

func blameDeps(blame map[string]bool, deps []lockDep) {
	for _, d := range deps {
		if d.from != "" {
			blame[d.from] = true
		}
	}
}

// state is every requirement on each package once stack is decided, and
// the packages still open.
func (s *pubSolver) state(stack []*pubChoice) (map[string][]lockDep, []string, string, error) {
	deps := map[string][]lockDep{}
	var order []string
	extras := map[string]map[string]bool{}
	grew := false
	add := func(from string, list []lockDep) {
		for _, d := range list {
			d.from = from
			if deps[d.name] == nil {
				order = append(order, d.name)
				extras[d.name] = map[string]bool{}
			}
			deps[d.name] = append(deps[d.name], d)
			for _, x := range d.extras {
				grew = grew || !extras[d.name][x]
				extras[d.name][x] = true
			}
		}
	}
	add("", s.root)
	applied := map[string]int{}
	for first := true; first || grew; first = false {
		grew = false
		for _, c := range stack {
			if n, done := applied[c.name]; done && n == len(extras[c.name]) {
				continue
			}
			list, why, err := s.requires(c.name, c.v, sortedKeys(extras[c.name]))
			if err != nil || why != "" {
				return nil, nil, why, err
			}
			applied[c.name] = len(extras[c.name])
			add(c.name, list)
		}
	}
	decided := map[string]bool{}
	for _, c := range stack {
		decided[c.name] = true
	}
	open := slices.DeleteFunc(order, func(n string) bool { return decided[n] })
	return deps, open, "", nil
}

// libSolver is resolvelib's search: a requirement that rules out a pinned
// version pins the package again, and only a package left without a version
// sends the search back.
type libSolver struct {
	root []lockDep
	// candidates are name's versions that deps allow, the preferred first,
	// none of bad. The reason is why guget cannot weigh what follows them.
	candidates func(name string, deps []lockDep, bad map[string]bool) ([]libCand, string, error)
	requires   func(name string, c libCand) ([]lockDep, string, error)
	// more are the versions to try after candidates gave an old lockfile's
	// own alone. It saves reading an index for what stays.
	more func(name string, deps []lockDep, bad map[string]bool) ([]libCand, string, error)
	// python reports whether the Python requirements fit together. Nil is
	// yes.
	python func(deps []lockDep) bool
	// late is set for PDM, which reads what is required of a package when
	// it tries its versions, not when a requirement on it is added.
	late bool
	// less orders the packages to pin next; causes are the packages of
	// the last conflict.
	less func(a, b libOpen) bool
	// saved are the states before the first jump back past a pin that has
	// nothing to do with the conflict. When such jumps find nothing, the
	// search goes on from there without them.
	saved []libState
	safe  bool
	// asked is the package that first asked for a version, "" for the
	// project, by name and version. It outlives the search, as pip keeps
	// what it built for a version that lost.
	asked map[[2]string]string
	// parents are what requires each package of the solution, "" for the
	// project, in the order they came to.
	parents map[string][]lockDep
	// order are the packages of the solution as they were pinned.
	order []string
	// chosen are the candidates of the solution.
	chosen map[string]libCand
	ids    int
}

// libCand is a version to try, and for PDM the requirement it was found for.
type libCand struct {
	Version
	req    *pdmReq
	locked bool // the old lockfile's own entry
}

func libCands(list []Version) []libCand {
	out := make([]libCand, len(list))
	for i, v := range list {
		out[i].Version = v
	}
	return out
}

// libReqs is what is required of each package. A search holds on to one after
// it has moved past it.
type libReqs struct{ deps map[string][]lockDep }

// libLook is the last look for versions of a package. The tools try what it
// found until they look again, even when a requirement in it is gone.
type libLook struct {
	at    *libReqs // for PDM
	extra []lockDep
	deps  []lockDep // for pip
	bad   map[string]bool
}

// ask records who asks for name at v when nobody did before.
func (s *libSolver) ask(name string, v Version, from string) {
	base, _ := splitExtraName(name)
	key := [2]string{base, v.String()}
	if _, known := s.asked[key]; !known && s.asked != nil {
		s.asked[key] = from
	}
}

// needPython is what a Requires-Python requires. pip pins it like a package,
// before all others, and it counts when pip goes back.
var needPython, _ = newLockDep("<Python>", "")

var anyPython = Version{release: []int{1}}

// needs are the requirements of name at v.
func (s *libSolver) needs(name string, c libCand) ([]lockDep, string, error) {
	if name == needPython.name {
		return nil, "", nil
	}
	return s.requires(name, c)
}

// look is a look for versions of name under reqs and extra.
func (s *libSolver) look(name string, reqs *libReqs, extra []lockDep, bad map[string]bool) libLook {
	if s.late {
		return libLook{at: reqs, extra: extra, bad: bad}
	}
	return libLook{deps: requiredOf(name, reqs, extra), bad: bad}
}

// requiredOf is what counts for the versions of name: what is required of it
// and, for one with extras, of the plain package.
func requiredOf(name string, reqs *libReqs, extra []lockDep) []lockDep {
	deps := append(slices.Clip(reqs.deps[name]), extra...)
	if base, extras := splitExtraName(name); extras != nil {
		deps = append(deps, reqs.deps[base]...)
	}
	return deps
}

func (s *libSolver) deps(name string, l libLook) []lockDep {
	if s.late {
		return requiredOf(name, l.at, l.extra)
	}
	return l.deps
}

// found are the versions l gives for name.
func (s *libSolver) found(name string, l libLook) ([]libCand, string, error) {
	deps := s.deps(name, l)
	if name == needPython.name {
		if l.bad[anyPython.String()] || s.python != nil && !s.python(deps) {
			return nil, "", nil
		}
		return []libCand{{Version: anyPython}}, "", nil
	}
	return s.candidates(name, deps, l.bad)
}

// libOpen is a package to pin, with what requires it.
type libOpen struct {
	name string
	deps []lockDep
	// cause is set when its first candidate requires a package of the last
	// conflict.
	cause bool
	// promoted is set for a package that keeps turning up in conflicts.
	promoted bool
}

type libState struct {
	pinned []string // in the order pinned
	at     map[string]libCand
	reqs   *libReqs
	looks  map[string]libLook
	// bad are the versions a conflict ruled out.
	bad map[string]map[string]bool
	// causes are the packages of the last conflict, and how often each is
	// named in it.
	causes map[string]int
	// first is the package whose requirement led the last look for
	// versions of a name.
	first map[string]string
}

func (s libState) clone() libState {
	s.pinned = slices.Clone(s.pinned)
	s.reqs = &libReqs{maps.Clone(s.reqs.deps)}
	s.at, s.looks, s.bad, s.causes = maps.Clone(s.at), maps.Clone(s.looks), maps.Clone(s.bad), maps.Clone(s.causes)
	s.first = maps.Clone(s.first)
	return s
}

// solve is the version of every package the project reaches. When none
// fits, it is nil and conflict names the packages whose requirements
// conflicted last.
func (s *libSolver) solve() (out map[string]Version, conflict []string, why string, err error) {
	// extend adds list to what st requires, or returns the requirements of a
	// package it leaves without a version.
	extend := func(st *libState, from string, list []lockDep) ([]lockDep, error) {
		reqs := &libReqs{maps.Clone(st.reqs.deps)}
		looks := map[string]libLook{}
		for _, d := range list {
			s.ids++
			d.from, d.id = from, s.ids
			l := s.look(d.name, reqs, []lockDep{d}, st.bad[d.name])
			fit, w, err := s.found(d.name, l)
			if err != nil || len(fit) == 0 && w != "" {
				why = w
				return nil, err
			}
			looks[d.name] = l
			reqs.deps[d.name] = append(slices.Clip(reqs.deps[d.name]), d)
			if len(fit) == 0 {
				return reqs.deps[d.name], nil
			}
			s.ask(d.name, fit[0].Version, reqs.deps[d.name][0].asker())
		}
		for _, d := range list {
			st.first[d.name] = reqs.deps[d.name][0].asker()
		}
		maps.Copy(st.reqs.deps, reqs.deps)
		maps.Copy(st.looks, looks)
		return nil, nil
	}
	first := libState{at: map[string]libCand{}, reqs: &libReqs{map[string][]lockDep{}}, looks: map[string]libLook{}, bad: map[string]map[string]bool{}, causes: map[string]int{}, first: map[string]string{}}
	clash, err := extend(&first, "", s.root)
	if err != nil || why != "" {
		return nil, nil, why, err
	}
	if clash != nil {
		return nil, []string{clash[0].name}, "", nil
	}
	states := []libState{first, first.clone()}
	counts := map[string]int{}
	promoted := map[string]bool{}
	for range settleLimit / 2 { // the tools jump back that way for 1000 rounds or more
		st := &states[len(states)-1]
		held := func(name string) bool {
			c, ok := st.at[name]
			return ok && allowedBy(st.reqs.deps[name], c.Version)
		}
		var open []string
		satisfied := map[string]bool{}
		for _, name := range sortedKeys(st.reqs.deps) {
			if satisfied[name] = held(name); !satisfied[name] {
				open = append(open, name)
			}
		}
		if len(open) == 0 {
			return s.reached(st), nil, "", nil
		}
		if len(open) > 1 {
			var caused, often []string
			for name, n := range st.causes {
				if _, ok := st.at[name]; !ok {
					// The tools order packages of repeated conflicts first.
					if counts[name] += n; counts[name] >= 5 {
						promoted[name] = true
					}
				}
			}
			for _, name := range open {
				if st.causes[name] > 0 {
					caused = append(caused, name)
				} else if promoted[name] {
					often = append(often, name)
				}
			}
			if slices.Contains(open, needPython.name) {
				open = []string{needPython.name}
			} else if len(caused) > 0 {
				open = caused
			} else if len(often) > 0 {
				open = often
			}
		}
		var next []libOpen
		for _, name := range open {
			o := libOpen{name: name, deps: st.reqs.deps[name], promoted: promoted[name]}
			if len(st.causes) > 0 && len(open) > 1 {
				fit, w, err := s.found(name, st.looks[name])
				if err != nil || len(fit) == 0 && w != "" {
					return nil, nil, w, err
				}
				if len(fit) > 0 {
					list, w, err := s.needs(name, fit[0])
					if err != nil || w != "" {
						return nil, nil, w, err
					}
					o.cause = slices.ContainsFunc(list, func(d lockDep) bool { return st.causes[d.name] > 0 })
				}
			}
			next = append(next, o)
		}
		slices.SortStableFunc(next, func(a, b libOpen) int {
			switch {
			case s.less(a, b):
				return -1
			case s.less(b, a):
				return 1
			}
			return 0
		})
		name := next[0].name
		fit, after, err := s.found(name, st.looks[name])
		if err != nil || len(fit) == 0 && after != "" {
			return nil, nil, after, err
		}
		var causes []lockDep
		done := false
		for i := 0; ; i++ {
			if i == len(fit) && i == 1 && fit[0].locked && s.more != nil {
				var more []libCand
				if more, after, err = s.more(name, s.deps(name, st.looks[name]), st.looks[name].bad); err != nil {
					return nil, nil, "", err
				}
				fit = append(slices.Clip(fit), more...)
			}
			if i == len(fit) {
				break
			}
			c := fit[i]
			s.ask(name, c.Version, st.first[name])
			list, w, err := s.needs(name, c)
			if err != nil || w != "" {
				return nil, nil, w, err
			}
			clash, err := extend(st, name, list)
			if err != nil || why != "" {
				return nil, nil, why, err
			}
			if clash != nil {
				causes = append(causes, clash...)
				continue
			}
			st.at[name], done = c, true
			st.pinned = append(slices.DeleteFunc(st.pinned, func(n string) bool { return n == name }), name)
			break
		}
		if done {
			// What a package now without its pin required no longer counts.
			gone := map[string]bool{}
			for n := range st.reqs.deps {
				gone[n] = satisfied[n] && !held(n)
			}
			for n, list := range st.reqs.deps {
				st.reqs.deps[n] = slices.DeleteFunc(slices.Clone(list), func(d lockDep) bool { return gone[d.from] })
			}
			states = append(states, st.clone())
			continue
		}
		if after != "" {
			return nil, nil, after, nil
		}
		if len(causes) == 0 {
			causes = st.reqs.deps[name]
		}
		if states, why, err = s.back(states, causes); err != nil || why != "" {
			return nil, nil, why, err
		}
		if states == nil && s.saved != nil {
			states, s.saved, s.safe = s.saved, nil, true
			continue
		}
		if states == nil {
			set := map[string]bool{}
			for _, d := range causes {
				set[d.name] = true
			}
			return nil, sortedKeys(set), "", nil
		}
	}
	return nil, nil, "needs a full resolution: too many versions conflict", nil
}

// back goes back to the latest pin that has to do with causes and rules its
// version out, or returns nil when there is none.
func (s *libSolver) back(states []libState, causes []lockDep) (left []libState, why string, err error) {
	names := map[string]int{}
	counted := map[int]bool{}
	for _, d := range causes {
		if counted[d.id] {
			continue
		}
		counted[d.id] = true
		names[d.name]++
		if d.from != "" {
			names[d.from]++
		}
	}
	for len(states) >= 3 {
		states = states[:len(states)-1]
		var broken libState
		var name string
		var c libCand
		for {
			if len(states) == 0 {
				return nil, "", nil
			}
			broken = states[len(states)-1]
			states = states[:len(states)-1]
			if len(broken.pinned) == 0 {
				return nil, "", nil
			}
			name = broken.pinned[len(broken.pinned)-1]
			c = broken.at[name]
			broken.pinned = broken.pinned[:len(broken.pinned)-1]
			if names[name] == 0 {
				if s.safe {
					break
				}
				if s.saved == nil {
					for _, st := range states {
						s.saved = append(s.saved, st.clone())
					}
				}
			}
			list, w, err := s.needs(name, c)
			if err != nil || w != "" {
				return nil, w, err
			}
			if slices.ContainsFunc(list, func(d lockDep) bool { return names[d.name] > 0 }) || len(broken.pinned) == 0 {
				break
			}
			if len(states) <= 1 {
				return nil, "", nil
			}
		}
		if len(states) == 0 {
			return nil, "", nil
		}
		st := states[len(states)-1].clone()
		works := true
		for n := range st.reqs.deps {
			bad := maps.Clone(st.bad[n])
			if bad == nil {
				bad = map[string]bool{}
			}
			maps.Copy(bad, broken.bad[n])
			if n == name {
				bad[c.String()] = true
			}
			if len(bad) == 0 {
				continue
			}
			st.bad[n] = bad
			st.looks[n] = s.look(n, st.reqs, nil, bad)
			fit, w, err := s.found(n, st.looks[n])
			if err != nil || len(fit) == 0 && w != "" {
				return nil, w, err
			}
			works = works && len(fit) > 0
			if works && len(st.reqs.deps[n]) > 0 {
				st.first[n] = st.reqs.deps[n][0].asker()
				s.ask(n, fit[0].Version, st.first[n])
			}
		}
		states = append(states, st)
		if works {
			st.causes = names
			states[len(states)-1] = st
			return states, "", nil
		}
	}
	return nil, "", nil
}

// reached are the versions of the packages the project reaches in st.
func (s *libSolver) reached(st *libState) map[string]Version {
	out := map[string]Version{}
	for grew := true; grew; {
		grew = false
		for name, deps := range st.reqs.deps {
			if _, in := out[name]; in {
				continue
			}
			for _, d := range deps {
				if _, in := out[d.from]; in || d.from == "" {
					out[name], grew = st.at[name].Version, true
					break
				}
			}
		}
	}
	delete(out, needPython.name)
	s.parents, s.chosen, s.order = map[string][]lockDep{}, st.at, nil
	for _, name := range st.pinned {
		if _, in := out[name]; !in {
			continue
		}
		s.order = append(s.order, name)
		for _, d := range st.reqs.deps[name] {
			if _, in := out[d.from]; in || d.from == "" {
				s.parents[name] = append(s.parents[name], d)
			}
		}
	}
	return out
}

// noteRebuilt names the old entries of lockfile that gave way to moves. The
// writers call it only when a search gave the answer: the plain pass moves
// packages along with an edit without an old entry in the way.
func noteRebuilt(ctx context.Context, lockfile string, before, after []byte, moves []ecosystem.LockMove) {
	ecosystem.NoteRebuilt(ctx, lockfile, rebuiltEntries(string(before), string(after), moves))
}

// rebuiltEntries are the packages the lockfile texts before and after pin at
// different versions, other than those moves name.
func rebuiltEntries(before, after string, moves []ecosystem.LockMove) []string {
	asked := map[string]bool{}
	for _, m := range moves {
		asked[normalize(m.Name)] = true
	}
	old, now := lockEntries(before), lockEntries(after)
	return slices.DeleteFunc(sortedKeys(old), func(name string) bool {
		return asked[name] || now[name] == "" || now[name] == old[name]
	})
}

// lockEntries are the versions a lockfile's text pins, by name; several of
// one package are joined.
func lockEntries(text string) map[string]string {
	out := map[string]string{}
	add := func(name, version string) {
		if out[name] != "" {
			version = out[name] + ", " + version
		}
		out[name] = version
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if m := pipPin.FindStringSubmatch(line); m != nil {
			add(m[1], m[3])
		} else if line == "[[package]]" && i+2 < len(lines) {
			name, isName := strings.CutPrefix(lines[i+1], "name = ")
			version, isVersion := strings.CutPrefix(lines[i+2], "version = ")
			if isName && isVersion {
				add(normalize(strings.Trim(name, `"`)), strings.Trim(version, `"`))
			}
		}
	}
	return out
}

// exactSpec reports whether spec holds one version, as ==1.2 does and
// ==1.* does not.
func exactSpec(spec string) bool {
	return strings.Contains(spec, "==") && !strings.Contains(spec, "*")
}
