package pypi

import (
	"maps"
	"slices"
	"strconv"
	"strings"
)

// uvSearch is uv's search for versions that fit in one fork (PubGrub). uv
// copies it when it splits the fork, so both halves keep what was decided
// before.
type uvSearch struct {
	r    *uvResolver
	root []uvAsk

	clashes map[string][]*uvClash
	// over are the clashes a term rules out, and the level since when.
	over     map[*uvClash]int
	assigned []*uvFact
	known    map[string]uvClaim // what they say of each package together
	decided  map[string]*uvNode // by id
	level    int
	ids      []string // in the order first required
	// ranks are the packages in the order they were first required, by name,
	// and firm those that were held to one version.
	ranks map[string]int
	firm  map[string]bool
	// tie orders the packages of one name.
	tie map[string]int
	// places are where the packages stand, by id, until they change.
	places map[string][3]int
	// next is the package to go on with, and at the version it was at when
	// the fork was split over its requirements.
	next string
	at   *uvNode
	// again is set when next was picked before the fork was split.
	again bool
	// went is set once a decision was taken back.
	went bool
	// added are the versions whose requirements are in, by id and version.
	added map[string]bool
	// nodes are the versions read, by key.
	nodes map[string]*uvNode
	steps int
	// last is the last package no version was left of.
	last string
	// affected and culprits count the conflicts of each package, early and
	// late are the names uv decides before the others since.
	affected, culprits map[string]int
	early, late        map[string]bool
}

// uvAsk is a requirement on a package, or on one of its extras.
type uvAsk struct {
	id string
	in uvRange
}

// uvClash are terms that do not all hold.
type uvClash struct {
	ids   []string
	terms map[string]uvClaim
	// from and to are set for a requirement.
	from, to string
}

// uvFact is a term that holds, since a decision or as cause has it.
type uvFact struct {
	id    string
	term  uvClaim
	level int
	cause *uvClash
}

// splitUVID are the parts of an id: name, name[extra], name{marker} or
// name[extra]{marker}. uv decides what is asked for with an extra or under a
// marker as a package of its own, which requires the plain one at its version.
func splitUVID(id string) (name, extra string, marked bool) {
	id, _, marked = strings.Cut(id, "{")
	name, extra, _ = strings.Cut(strings.TrimSuffix(id, uvApart), "[")
	return name, strings.TrimSuffix(extra, "]"), marked
}

// uvApart ends the id of what an extra requires, when that is apart.
const uvApart = "!"

const (
	// uvSearchLimit bounds the steps of a search.
	uvSearchLimit = 10000
	// uvConflicts is how many conflicts of a package make uv decide it at
	// another time.
	uvConflicts = 5
)

// uvProjectID is the project's id, and uvPythonID that of the Python a version
// needs that the fork does not have.
const (
	uvProjectID = "<project>"
	uvPythonID  = "<python>"
)

func newUVSearch(root []uvAsk) *uvSearch {
	return &uvSearch{root: root, clashes: map[string][]*uvClash{}, over: map[*uvClash]int{}, decided: map[string]*uvNode{}, known: map[string]uvClaim{},
		ranks: map[string]int{}, firm: map[string]bool{}, nodes: map[string]*uvNode{}, next: uvProjectID,
		tie: map[string]int{}, places: map[string][3]int{}, added: map[string]bool{},
		affected: map[string]int{}, culprits: map[string]int{}, early: map[string]bool{}, late: map[string]bool{}}
}

func (s *uvSearch) clone() *uvSearch {
	if s == nil {
		return nil
	}
	c := *s
	c.clashes = map[string][]*uvClash{}
	for id, list := range s.clashes {
		c.clashes[id] = slices.Clone(list)
	}
	c.known = maps.Clone(s.known)
	c.over, c.decided, c.ranks, c.firm, c.nodes = maps.Clone(s.over), maps.Clone(s.decided), maps.Clone(s.ranks), maps.Clone(s.firm), maps.Clone(s.nodes)
	c.tie, c.places, c.added = maps.Clone(s.tie), maps.Clone(s.places), maps.Clone(s.added)
	c.affected, c.culprits, c.early, c.late = maps.Clone(s.affected), maps.Clone(s.culprits), maps.Clone(s.early), maps.Clone(s.late)
	c.assigned, c.ids = slices.Clone(s.assigned), slices.Clone(s.ids)
	return &c
}

// solve decides every package. ok is false when no versions fit. why is set
// for what guget cannot follow, or with r.split for a fork uv splits here.
func (s *uvSearch) solve() (found map[string]Version, ok bool, why string, err error) {
	for {
		if s.steps++; s.steps > uvSearchLimit {
			return nil, false, uvUnresolved + "too many versions conflict", nil
		}
		if s.at == nil && s.level > 0 && !s.again {
			if !s.propagate(s.next) {
				if s.last == "" {
					s.last, _, _ = splitUVID(s.next)
				}
				return nil, false, "", nil
			}
			s.reorder()
			if s.next = s.pick(); s.next == "" {
				break
			}
		}
		s.again = false
		if why, err = s.decide(); err != nil || why != "" {
			return nil, false, why, err
		}
	}
	found = map[string]Version{}
	for id, n := range s.decided {
		if n != nil {
			name, _, _ := splitUVID(id)
			found[name] = n.version
		}
	}
	return found, true, "", nil
}

// pick is the package to decide next: one held to one version, then those that
// kept conflicting, then the one required first. uv looks at a package's place
// again only when what is known of it changed.
func (s *uvSearch) pick() string {
	best, first := "", [3]int{}
	for _, id := range s.ids {
		if _, done := s.decided[id]; done {
			continue
		}
		if t, has := s.known[id]; !has || !t.positive {
			continue
		}
		at, has := s.places[id]
		if !has {
			name, _, _ := splitUVID(id)
			at = [3]int{4, s.ranks[name], s.tie[id]}
			switch {
			case id == uvPythonID:
				at[0] = 0
			case s.firm[name]:
				at[0] = 1
			case s.early[name]:
				at[0] = 2
			case s.late[name]:
				at[0] = 3
			}
			s.places[id] = at
		}
		if best == "" || slices.Compare(at[:], first[:]) < 0 {
			best, first = id, at
		}
	}
	return best
}

func (s *uvSearch) decide() (string, error) {
	id := s.next
	if id == uvProjectID {
		s.require(id, uvAny, s.root)
		s.settleOn(id, uvClaim{true, uvAny}, nil)
		return "", nil
	}
	if id == uvPythonID {
		// Only what no Python of the fork meets asks for it.
		s.add(newUVClash(map[string]uvClaim{id: {true, s.known[id].in}}, []string{id}))
		return "", nil
	}
	name, _, _ := splitUVID(id)
	n := s.at
	if s.at = nil; n == nil {
		pages, err := s.r.pages([]string{name})
		if err != nil {
			return "", err
		}
		term := s.known[id]
		s.r.open = term.in.allows
		var why string
		n, why = s.r.choose(name, pages[0])
		s.r.open = nil
		if strings.HasPrefix(why, uvNoVersion) {
			s.last = name
			s.add(newUVClash(map[string]uvClaim{id: {true, term.in}}, []string{id}))
			return "", nil
		}
		if why != "" {
			s.again = true
			return why, nil
		}
		if old := s.nodes[n.key()]; old != nil {
			n = old
		}
	}
	return s.take(id, n)
}

func (s *uvSearch) take(id string, n *uvNode) (string, error) {
	s.nodes[n.key()] = n
	at := uvClaim{true, uvOne(n.version)}
	key := id + "@" + n.version.String()
	if s.added[key] {
		s.settleOn(id, at, n)
		return "", nil
	}
	var asks []uvAsk
	if n.above {
		asks = append(asks, uvAsk{uvPythonID, uvAny})
	} else if parts := uvParts(id); parts != nil {
		for _, p := range parts {
			asks = append(asks, uvAsk{p, at.in})
		}
	} else {
		if !n.read {
			if err := s.r.readRequires([]*uvNode{n}); err != nil {
				return "", err
			}
		}
		_, extra, _ := splitUVID(id)
		reqs, why := s.r.requirementsOf(n, extra)
		if why == "" {
			reqs, why = s.r.within(reqs, n.name)
		}
		if why != "" {
			s.at = n
			return why, nil
		}
		if asks, why = uvAsks(reqs); why != "" {
			return why, nil
		}
	}
	s.added[key] = true
	// uv looks at the requirements before it decides once it went back.
	if clash := s.require(id, n.around(), asks); clash != nil && s.went {
		s.blame(id, clash)
		return "", nil
	}
	s.settleOn(id, at, n)
	return "", nil
}

// around are the versions between n's neighbours on the index, for which uv
// takes n's requirements to hold too.
func (n *uvNode) around() uvRange {
	in := uvRange{{uvLowest, uvHighest}}
	for _, v := range n.page.versions {
		switch c := CompareVersions(v, n.version); {
		case c < 0:
			in[0][0] = uvCut{v: v, side: 1}
		case c > 0:
			in[0][1] = uvCut{v: v}
			return in
		}
	}
	return in
}

// uvParts are what an id asked for with an extra or under a marker stands for,
// each at its version: the plain package and what each of the two brings in.
func uvParts(id string) []string {
	name, extra, marked := splitUVID(id)
	if extra == "" && !marked || strings.HasSuffix(id, uvApart) {
		return nil
	}
	parts := []string{name}
	if extra != "" {
		parts = append(parts, withExtras(name, []string{extra})+uvApart)
	}
	if marked {
		_, mark, _ := strings.Cut(id, "{")
		parts = append(parts, name+"{"+mark+uvApart)
		if extra != "" {
			parts = append(parts, id+uvApart)
		}
	}
	return parts
}

// uvAsks are reqs as the search weighs them, by name.
func uvAsks(reqs []uvReq) ([]uvAsk, string) {
	var out []uvAsk
	for _, q := range reqs {
		in, ok := uvRangeOf(q.c)
		if !ok {
			return nil, "guget does not weigh " + q.name + " " + q.spec
		}
		mark := ""
		if q.m != mTrue {
			mark = "{" + strconv.Itoa(int(q.m)) + "}"
		}
		if len(q.extras) == 0 && mark != "" {
			out = append(out, uvAsk{q.name + mark, in})
		}
		for _, x := range q.extras {
			out = append(out, uvAsk{withExtras(q.name, []string{x}) + mark, in})
		}
		if len(q.extras) == 0 && mark == "" {
			out = append(out, uvAsk{q.name, in})
		}
	}
	slices.SortStableFunc(out, func(a, b uvAsk) int {
		x, _, _ := splitUVID(a.id)
		y, _, _ := splitUVID(b.id)
		return strings.Compare(x, y)
	})
	return out, ""
}

func (s *uvSearch) settleOn(id string, t uvClaim, n *uvNode) {
	s.level++
	s.decided[id] = n
	s.assign(&uvFact{id: id, term: t, level: s.level})
}

// require adds what id asks for in the versions of in, and returns the
// requirement that does not fit what holds, if any.
func (s *uvSearch) require(id string, in uvRange, asks []uvAsk) (clash *uvClash) {
	holds := func(c *uvClash, id string) bool {
		t, has := s.known[id]
		return has && t.relation(c.terms[id]) == subset
	}
	add := func(from string, in uvRange, a uvAsk) {
		c := newUVClash(map[string]uvClaim{from: {true, in}, a.id: {false, a.in}}, []string{from, a.id})
		c.from, c.to = from, a.id
		c = s.add(c)
		if clash == nil && holds(c, a.id) && (from == id || holds(c, from)) {
			clash = c
		}
	}
	for _, a := range asks {
		s.meet(a)
		add(id, in, a)
		if uvParts(a.id) != nil {
			// The plain package is in the same versions.
			name, _, _ := splitUVID(a.id)
			s.meet(uvAsk{name, a.in})
			add(a.id, a.in, uvAsk{name, a.in})
		}
	}
	return clash
}

// meet notes where a's package stands among the others.
func (s *uvSearch) meet(a uvAsk) {
	name, _, _ := splitUVID(a.id)
	if _, known := s.ranks[name]; !known {
		s.ranks[name] = len(s.ranks)
	}
	if a.in.one() && a.id == name {
		s.firm[name] = true
	}
	if _, known := s.tie[a.id]; !known {
		s.tie[a.id] = len(s.tie)
		s.ids = append(s.ids, a.id)
	}
}

func newUVClash(terms map[string]uvClaim, ids []string) *uvClash {
	return &uvClash{ids: ids, terms: terms}
}

// add files c, joined with the same requirement of other versions.
func (s *uvSearch) add(c *uvClash) *uvClash {
	if c.from != "" && c.from != c.to {
		for _, old := range s.clashes[c.from] {
			if old.from != c.from || old.to != c.to || !old.terms[c.to].equal(c.terms[c.to]) {
				continue
			}
			c.terms[c.from] = uvClaim{true, old.terms[c.from].or(c.terms[c.from]).in}
			for _, id := range old.ids {
				s.clashes[id] = slices.DeleteFunc(s.clashes[id], func(x *uvClash) bool { return x == old })
			}
			break
		}
	}
	for _, id := range c.ids {
		s.clashes[id] = append(s.clashes[id], c)
	}
	return c
}

func (s *uvSearch) assign(f *uvFact) {
	s.assigned = append(s.assigned, f)
	delete(s.places, f.id)
	if t, has := s.known[f.id]; has {
		s.known[f.id] = t.and(f.term)
	} else {
		s.known[f.id] = f.term
	}
}

// propagate adds what follows from what holds. It is false when nothing fits.
func (s *uvSearch) propagate(id string) bool {
	open := []string{id}
	for len(open) > 0 {
		id = open[len(open)-1]
		open = open[:len(open)-1]
		var conflict *uvClash
		for _, c := range slices.Backward(slices.Clone(s.clashes[id])) {
			if _, done := s.over[c]; done {
				continue
			}
			left, out := s.relate(c)
			if out {
				s.over[c] = s.level
				continue
			}
			if len(left) == 0 {
				conflict = c
				break
			}
			if len(left) == 1 {
				if !slices.Contains(open, left[0]) {
					open = append(open, left[0])
				}
				s.derive(left[0], c)
			}
		}
		if conflict != nil {
			at, root := s.resolve(conflict)
			if root == nil {
				return false
			}
			open = []string{at}
			s.derive(at, root)
		}
	}
	return true
}

func (s *uvSearch) derive(id string, c *uvClash) {
	s.assign(&uvFact{id: id, term: c.terms[id].not(), level: s.level, cause: c})
	s.over[c] = s.level
}

// relate are the packages whose term of c is open, two at most, and whether
// one is ruled out.
func (s *uvSearch) relate(c *uvClash) (left []string, out bool) {
	for _, id := range c.ids {
		t, has := s.known[id]
		if !has {
			left = append(left, id)
			continue
		}
		switch t.relation(c.terms[id]) {
		case disjoint:
			return nil, true
		case overlapping:
			left = append(left, id)
		}
	}
	return left, false
}

// resolve goes back to where c can be avoided: the package it then rules
// something out for, and why.
func (s *uvSearch) resolve(c *uvClash) (string, *uvClash) {
	isNew := false
	for {
		if len(c.ids) == 0 || len(c.ids) == 1 && c.ids[0] == uvProjectID {
			return "", nil
		}
		if s.steps++; s.steps > uvSearchLimit {
			return "", nil
		}
		at, last, back := "", -1, 1
		for _, id := range c.ids {
			i := s.satisfier(id, c.terms[id])
			if i > last {
				if last >= 0 {
					back = max(back, s.assigned[last].level)
				}
				at, last = id, i
			} else {
				back = max(back, s.assigned[i].level)
			}
		}
		by := s.assigned[last]
		// uv counts the first fact about the package too when by alone rules it
		// out.
		rest := by.term.and(c.terms[at].not())
		back = max(back, s.assigned[s.satisfier(at, rest.not())].level)
		if back < by.level || by.cause == nil {
			s.blame(at, c)
			s.backtrack(back)
			s.went = true
			if isNew {
				s.add(c)
			}
			return at, c
		}
		terms, ids := map[string]uvClaim{}, []string{}
		for _, part := range []*uvClash{c, by.cause} {
			for _, id := range part.ids {
				old, has := terms[id]
				if !has {
					terms[id], ids = part.terms[id], append(ids, id)
				} else if id == at {
					terms[id] = old.or(part.terms[id])
				} else {
					terms[id] = old.and(part.terms[id])
				}
			}
		}
		if t := terms[at]; !t.positive && len(t.in) == 0 {
			delete(terms, at)
			ids = slices.DeleteFunc(ids, func(id string) bool { return id == at })
		}
		c, isNew = newUVClash(terms, ids), true
		s.blame(at, c)
	}
}

// satisfier is the first fact after which t holds for id.
func (s *uvSearch) satisfier(id string, t uvClaim) int {
	var have uvClaim
	has := false
	for i, f := range s.assigned {
		if f.id != id {
			continue
		}
		if !has {
			have, has = f.term, true
		} else {
			have = have.and(f.term)
		}
		if have.relation(t) == subset {
			return i
		}
	}
	return len(s.assigned) - 1
}

func (s *uvSearch) backtrack(level int) {
	n := len(s.assigned)
	gone := map[string]bool{}
	for ; n > 0 && s.assigned[n-1].level > level; n-- {
		f := s.assigned[n-1]
		gone[f.id] = true
		if f.cause == nil {
			delete(s.decided, f.id)
		}
	}
	all := s.assigned[:n]
	s.assigned = nil
	for id := range gone {
		delete(s.known, id)
		delete(s.places, id)
	}
	for _, f := range all {
		if gone[f.id] {
			s.assign(f)
		}
	}
	s.assigned = all
	s.level = level
	maps.DeleteFunc(s.over, func(_ *uvClash, at int) bool { return at > level })
}

// blame counts c, which is about id, for the others in it and for the package
// that was decided. What an extra or a marker brings in counts with its
// package.
func (s *uvSearch) blame(id string, c *uvClash) {
	name, _, _ := splitUVID(id)
	others := false
	for _, o := range c.ids {
		if other, _, _ := splitUVID(o); other != name {
			s.culprits[strings.TrimSuffix(o, uvApart)]++
			others = true
		}
	}
	if others {
		s.affected[strings.TrimSuffix(s.next, uvApart)]++
	}
}

// reorder decides packages that keep conflicting before the others from now on.
// For one that rules out others, uv also goes back to before it was decided.
func (s *uvSearch) reorder() {
	move := func(count map[string]int, set map[string]bool, back bool) {
		for _, id := range s.ids {
			if count[id] < uvConflicts {
				continue
			}
			count[id] = 0
			name, _, _ := splitUVID(id)
			if !s.firm[name] && (s.early[name] || s.late[name]) {
				continue
			}
			delete(s.firm, name)
			delete(s.early, name)
			delete(s.late, name)
			set[name] = true
			if !back {
				continue
			}
			for _, f := range s.assigned {
				if f.id == id && f.cause == nil {
					s.backtrack(f.level - 1)
					break
				}
			}
		}
	}
	move(s.affected, s.early, false)
	move(s.culprits, s.late, true)
}
