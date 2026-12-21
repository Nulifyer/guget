package arbor

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// overrideSet is Arborist's OverrideSet: the root's overrides, or one rule
// of them with the rules nested under it. A node carries the set of the
// edges that reach it, the most specific one, and its own edges take their
// rules from that set.
type overrideSet struct {
	parent   *overrideSet
	children []*overrideSet
	// name and keySpec are the key's package name and range ("*" when
	// the key names no range); value is what the rule sets the spec to,
	// "*" for no change.
	name, key, keySpec, value string
	keyRange                  npmsemver.Range
	rules                     []*overrideSet
	state                     *overrideState
}

// overrideState is shared by every set of one root: the first case found
// where npm's result depends on the order it walks the tree in.
type overrideState struct {
	trouble string
}

func (s *overrideSet) isRoot() bool { return s.parent == nil }

func (s *overrideSet) troubled(format string, args ...any) {
	if s.state.trouble == "" {
		s.state.trouble = fmt.Sprintf(format, args...)
	}
}

// parseOverrides reads package.json "overrides" as Arborist builds its
// OverrideSet, refusing the forms it would not compare.
func parseOverrides(ov *Object) (*overrideSet, error) {
	root := &overrideSet{state: &overrideState{}}
	if err := root.addChildren(ov); err != nil {
		return nil, err
	}
	return root, nil
}

func (s *overrideSet) addChildren(ov *Object) error {
	for _, key := range ov.Keys() {
		if key == "." {
			continue
		}
		child, err := newOverrideRule(s, key, ov.Get(key))
		if err != nil {
			return err
		}
		s.children = append(s.children, child)
	}
	return nil
}

func newOverrideRule(parent *overrideSet, key string, raw any) (*overrideSet, error) {
	name, spec := key, ""
	if i := strings.LastIndex(key, "@"); i > 0 {
		name, spec = key[:i], strings.TrimSpace(key[i+1:])
	}
	if name == "" || strings.ContainsAny(name, " :") {
		return nil, unsupported("overrides key %s is a form guget does not read", key)
	}
	s := &overrideSet{parent: parent, name: name, key: key, keySpec: "*", state: parent.state}
	if spec != "" && spec != "*" {
		r, err := npmsemver.ParseRange(spec)
		if err != nil {
			return nil, unsupported("overrides key %s is not a version range", key)
		}
		s.keySpec, s.keyRange = spec, r
	}
	// A string is the rule's "." value; an empty one changes nothing.
	var children *Object
	value, given := "", false
	switch v := raw.(type) {
	case string:
		value, given = v, true
	case *Object:
		if v.Has(".") {
			dot, ok := v.Get(".").(string)
			if !ok {
				return nil, unsupported("overrides %s . is not a string", key)
			}
			value, given = dot, true
		}
		children = v
	default:
		return nil, unsupported("overrides %s is not a string or an object", key)
	}
	switch {
	case given && value == "":
		s.value = "*"
	case value != "":
		s.value = value
	default:
		s.value = s.keySpec
	}
	if children != nil {
		if err := s.addChildren(children); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// ruleset is every rule s applies: the children of s and of each set
// above it, nearest first, and each set above the root itself.
func (s *overrideSet) ruleset() []*overrideSet {
	if s.rules != nil {
		return s.rules
	}
	seen := map[string]bool{}
	var out []*overrideSet
	for a := s; a != nil; a = a.parent {
		for _, kid := range a.children {
			if !seen[kid.key] {
				seen[kid.key] = true
				out = append(out, kid)
			}
		}
		if !a.isRoot() && !seen[a.key] {
			seen[a.key] = true
			out = append(out, a)
		}
	}
	s.rules = out
	return out
}

// edgeRule is OverrideSet.getEdgeRule: the first rule for e's name whose
// range meets what e asks for, else s.
func (s *overrideSet) edgeRule(e *Edge) *overrideSet {
	for _, rule := range s.ruleset() {
		if rule.name != e.Name {
			continue
		}
		if rule.keySpec == "*" {
			return rule
		}
		p := parseSpec(e.Name, e.rawSpec)
		switch p.kind {
		case specRange:
			r, err := strictRange(p.fetch)
			if err != nil {
				s.troubled("npm cannot compare %s@%s with overrides key %s", e.Name, e.rawSpec, rule.key)
				continue
			}
			if r.Intersects(rule.keyRange) {
				return rule
			}
			continue
		case specGit:
			if strings.Contains(p.fetch, "semver:") {
				s.troubled("npm compares the git range of %s@%s with overrides key %s", e.Name, e.rawSpec, rule.key)
			}
			continue
		}
		return rule
	}
	return s
}

// contains reports whether s is other or below it.
func (s *overrideSet) contains(other *overrideSet) bool {
	for a := s; a != nil; a = a.parent {
		if a == other {
			return true
		}
	}
	return false
}

// conflicting is OverrideSet.haveConflictingRules: a rule both sets apply
// to the same key with ranges no version meets.
func conflicting(a, b *overrideSet) bool {
	other := map[string]*overrideSet{}
	for _, r := range b.ruleset() {
		other[r.key] = r
	}
	for _, r := range a.ruleset() {
		o := other[r.key]
		if o == nil || o == r || strings.HasPrefix(r.value, "$") || strings.HasPrefix(o.value, "$") {
			continue
		}
		p, q := parseSpec(r.name, r.value), parseSpec(o.name, o.value)
		if p.kind != specRange || q.kind != specRange {
			continue
		}
		x, err1 := strictRange(p.fetch)
		y, err2 := strictRange(q.fetch)
		if err1 != nil || err2 != nil {
			continue
		}
		if !x.Intersects(y) {
			return true
		}
	}
	return false
}

func commonAncestor(a, b *overrideSet) *overrideSet {
	for y := b; y != nil; y = y.parent {
		if a.contains(y) {
			return y
		}
	}
	return nil
}

// differingNames are the names some of sets apply other rules to, or
// the same rules in another order: an edge of such a name may take another
// rule from each.
func differingNames(sets []*overrideSet) map[string]bool {
	byName := func(s *overrideSet) map[string][]*overrideSet {
		m := map[string][]*overrideSet{}
		for _, r := range s.ruleset() {
			m[r.name] = append(m[r.name], r)
		}
		return m
	}
	out := map[string]bool{}
	first := byName(sets[0])
	for _, s := range sets[1:] {
		other := byName(s)
		for name, xs := range first {
			if !slices.Equal(xs, other[name]) {
				out[name] = true
			}
		}
		for name, xs := range other {
			if !slices.Equal(xs, first[name]) {
				out[name] = true
			}
		}
	}
	return out
}

// foldOverrides is the set a node takes from the sets of the edges that
// reach it. Arborist keeps the most specific one; when two are not one
// above the other, what it keeps depends on the order the edges arrive
// in, so every set it could keep is returned.
func foldOverrides(in []*overrideSet) (sets []*overrideSet, conflict bool) {
	var distinct []*overrideSet
	for _, s := range in {
		if s != nil && !slices.Contains(distinct, s) {
			distinct = append(distinct, s)
		}
	}
	if len(distinct) == 0 {
		return nil, false
	}
	deepest := distinct[0]
	chain := true
	for _, s := range distinct[1:] {
		switch {
		case s.contains(deepest):
			deepest = s
		case deepest.contains(s):
		default:
			chain = false
		}
	}
	if chain {
		return []*overrideSet{deepest}, false
	}
	cands := slices.Clone(distinct)
	for i, a := range distinct {
		for _, b := range distinct[i+1:] {
			if a.contains(b) || b.contains(a) {
				continue
			}
			if conflicting(a, b) {
				conflict = true
				continue
			}
			if c := commonAncestor(a, b); c != nil && !slices.Contains(cands, c) {
				cands = append(cands, c)
			}
		}
	}
	slices.SortFunc(cands, func(x, y *overrideSet) int { return strings.Compare(x.path(), y.path()) })
	return cands, conflict
}

// path names a set by the keys down to it.
func (s *overrideSet) path() string {
	if s.isRoot() {
		return ""
	}
	return s.parent.path() + "\x00" + s.key
}

func (s *overrideSet) describe() string {
	if s == nil || s.isRoot() {
		return "the root"
	}
	var keys []string
	for a := s; !a.isRoot(); a = a.parent {
		keys = append(keys, a.key)
	}
	slices.Reverse(keys)
	return strings.Join(keys, " > ")
}

// computeOverrides gives every node under root the override set npm gives
// it, and every edge its rule and spec, after the tree changed. A top
// node's set is fixed: the root's own, or a virtual root's copy of its
// source's.
func computeOverrides(root *Node, nodes []*Node) {
	if len(root.ov) == 0 {
		for _, n := range nodes {
			n.ov = nil
			for _, e := range n.EdgesOut {
				e.ov = nil
				e.Spec = e.rawSpec
			}
		}
		return
	}
	state := root.ov[0]
	linksTo := map[*Node][]*Node{}
	for _, n := range nodes {
		if n.Link && n.Target != nil {
			linksTo[n.Target] = append(linksTo[n.Target], n)
		}
	}
	fixed := func(n *Node) bool { return n == root || n.isRoot }
	for _, n := range nodes {
		if !fixed(n) {
			n.ov = nil
		}
	}
	edgeSets := func(e *Edge) []*overrideSet {
		var out []*overrideSet
		for _, s := range e.From.ov {
			if r := s.edgeRule(e); !slices.Contains(out, r) {
				out = append(out, r)
			}
		}
		return out
	}
	queue := slices.Clone(nodes)
	queued := map[*Node]bool{}
	for _, n := range queue {
		queued[n] = true
	}
	steps := 0
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		queued[n] = false
		if steps++; steps > 50*len(nodes)+100 {
			state.troubled("npm's overrides do not settle below %s", n.Location())
			break
		}
		for _, e := range n.EdgesOut {
			e.ov = edgeSets(e)
		}
		if fixed(n) {
			for _, e := range n.EdgesOut {
				if e.To != nil && !queued[e.To] {
					queued[e.To] = true
					queue = append(queue, e.To)
				}
			}
			continue
		}
		var in []*overrideSet
		for e := range n.EdgesIn {
			in = append(in, edgeSets(e)...)
		}
		for _, l := range linksTo[n] {
			for _, s := range l.ov {
				if overrideMatchesSubtree(s, n) {
					in = append(in, s)
				}
			}
		}
		sets, _ := foldOverrides(in)
		if slices.Equal(sets, n.ov) {
			continue
		}
		n.ov = sets
		next := []*Node{}
		for _, e := range n.EdgesOut {
			if e.To != nil {
				next = append(next, e.To)
			}
		}
		if n.Link && n.Target != nil {
			next = append(next, n.Target)
		}
		for _, m := range next {
			if !queued[m] {
				queued[m] = true
				queue = append(queue, m)
			}
		}
	}
	for _, n := range nodes {
		for _, e := range n.EdgesOut {
			e.ov = edgeSets(e)
			e.Spec = e.overriddenSpec()
		}
	}
	for _, n := range nodes {
		if len(n.ov) < 2 {
			continue
		}
		// Sets that apply other rules to a name matter where n or one of
		// its edges has that name; below that, each node is checked
		// itself.
		apart := differingNames(n.ov)
		matters := apart[n.Name] || !n.overriddenCertain()
		for name := range n.EdgesOut {
			matters = matters || apart[name]
		}
		if matters {
			state.troubled("%s", n.ambiguousWhy())
		}
	}
}

// overrideMatchesSubtree is Link's check before it hands its set to its
// target: some rule of s applies to an edge somewhere below target.
func overrideMatchesSubtree(s *overrideSet, target *Node) bool {
	seen := map[*Node]bool{}
	stack := []*Node{target}
	for len(stack) > 0 {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if n.Link && n.Target != nil {
			n = n.Target
		}
		if seen[n] {
			continue
		}
		seen[n] = true
		for _, e := range n.EdgesOut {
			if s.edgeRule(e).name == e.Name {
				return true
			}
			if e.To != nil {
				stack = append(stack, e.To)
			}
		}
	}
	return false
}

// overriddenSpec is Edge.spec: the value of the rule for e's name, a
// $reference resolved, else what the manifest asks for.
func (e *Edge) overriddenSpec() string {
	var out string
	for i, s := range e.ov {
		spec := e.specUnder(s)
		if i == 0 {
			out = spec
		} else if spec != out {
			s.troubled("npm's order decides what %s asks for %s", e.From.Location(), e.Name)
		}
	}
	if len(e.ov) == 0 {
		return e.rawSpec
	}
	return out
}

func (e *Edge) specUnder(s *overrideSet) string {
	if s == nil || s.value == "" || s.value == "*" || s.name != e.Name {
		return e.rawSpec
	}
	ref, ok := strings.CutPrefix(s.value, "$")
	if !ok {
		return s.value
	}
	// A virtual root's own edges look the reference up in the real root;
	// an edge below a virtual root, in its source's package, which the
	// virtual root carries.
	var pkg *Object
	if r := e.From.root(); e.From.virtual && e.From.sourceReference != nil {
		pkg = e.From.sourceReference.root().Pkg
	} else {
		pkg = r.Pkg
	}
	if spec := referencedSpec(pkg, ref); spec != "" {
		return spec
	}
	if spec := referencedSpec(e.From.Pkg, ref); spec != "" {
		return spec
	}
	s.troubled("override %s refers to $%s, which the root does not depend on", s.describe(), ref)
	return e.rawSpec
}

func referencedSpec(pkg *Object, ref string) string {
	for _, key := range []string{"devDependencies", "optionalDependencies", "dependencies", "peerDependencies"} {
		if _, specs := pkg.Strings(key); specs[ref] != "" {
			return specs[ref]
		}
	}
	return ""
}

// overridden is Node.overridden: n is the version a rule for its name set
// on an edge that reached it.
func (n *Node) overridden(s *overrideSet) bool {
	if s == nil || s.value == "" || s.name != n.Name {
		return false
	}
	for e := range n.EdgesIn {
		for _, es := range e.ov {
			if es.name == n.Name && es.value == n.Version() && !slices.Contains(e.From.ov, es) {
				return true
			}
		}
	}
	return false
}

// overriddenCertain reports whether n is overridden under every set npm
// could have given it.
func (n *Node) overriddenCertain() bool {
	if len(n.ov) < 2 {
		return true
	}
	first := n.overridden(n.ov[0])
	for _, s := range n.ov[1:] {
		if n.overridden(s) != first {
			return false
		}
	}
	return true
}

// isOverridden is overridden under n's set; a set npm's order decides is
// reported through the tree's override state.
func (n *Node) isOverridden() bool {
	if len(n.ov) == 0 {
		return false
	}
	if !n.overriddenCertain() {
		n.ov[0].troubled("%s", n.ambiguousWhy())
	}
	return n.overridden(n.ov[0])
}

// sameOverrides is the set comparison of Node.canReplaceWith.
func sameOverrides(a, b *Node) bool {
	if len(a.ov) == 0 || len(b.ov) == 0 {
		return len(a.ov) == len(b.ov)
	}
	got := a.ov[0] == b.ov[0]
	for _, x := range a.ov {
		for _, y := range b.ov {
			if (x == y) != got {
				n := a
				if len(b.ov) > 1 {
					n = b
				}
				x.troubled("%s", n.ambiguousWhy())
				return got
			}
		}
	}
	return got
}

// ambiguousWhy names a node whose override set depends on npm's order,
// and the sets it could have.
func (n *Node) ambiguousWhy() string {
	names := make([]string, len(n.ov))
	for i, s := range n.ov {
		names[i] = s.describe()
	}
	name := n.PackageName()
	if name == "" {
		name = n.Name
	}
	return fmt.Sprintf("npm's order decides which overrides apply to %s (%s)", name, strings.Join(names, " or "))
}

// overridesConflict is the override check of Edge.error: e's set and its
// target's are not one above the other and set the same key apart.
func (e *Edge) overridesConflict() bool {
	if len(e.ov) == 0 || e.To == nil || len(e.To.ov) == 0 || len(e.To.EdgesOut) == 0 {
		return false
	}
	result, first := false, true
	for _, a := range e.ov {
		for _, b := range e.To.ov {
			c := !a.contains(b) && !b.contains(a) && conflicting(a, b)
			if first {
				result, first = c, false
			} else if c != result {
				a.troubled("npm's order decides whether %s meets %s", e.To.Location(), e.From.Location())
			}
		}
	}
	return result
}

// overrideKeySpec is the keySpec satisfiedBy reads: the root set has none.
func overrideKeySpec(s *overrideSet) string {
	if s == nil || s.isRoot() {
		return ""
	}
	return s.keySpec
}
