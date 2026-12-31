package pypi

import (
	"strconv"
	"strings"
)

// markerNode is one node of a PEP 508 environment marker: a comparison, or
// an "and" or "or" of children. start and end locate its text, parentheses
// included, in the marker it was parsed from.
type markerNode struct {
	op         string // "and", "or", or "" for a comparison
	children   []*markerNode
	lhs, rhs   string // a comparison's operands, quotes removed
	cmp        string
	start, end int
}

// splitExtras separates a Requires-Dist marker into the extras that bring
// the requirement in and the rest of the condition. "python_version < '3.8'
// and extra == 'socks'" gives ["socks"] and "python_version < '3.8'"; a
// marker naming no extra comes back whole. A marker this parser does not
// understand also comes back whole, with no extras.
func splitExtras(marker string) ([]string, string) {
	marker = strings.TrimSpace(marker)
	if marker == "" {
		return nil, ""
	}
	p := &markerParser{s: marker}
	node, ok := p.or()
	if p.skip(); !ok || p.i != len(p.s) {
		return nil, marker
	}
	extras, rest := extrasOf(node)
	if len(extras) == 0 {
		return nil, marker
	}
	return extras, render(marker, rest)
}

// extrasOf finds the extras a node requires and what remains of it: an
// "extra == X" comparison, an "or" of such comparisons, or an "and" with
// one of those among its terms.
func extrasOf(n *markerNode) ([]string, []*markerNode) {
	if e, ok := onlyExtras(n); ok {
		return e, nil
	}
	if n.op != "and" {
		return nil, []*markerNode{n}
	}
	var extras []string
	var rest []*markerNode
	for _, c := range n.children {
		if e, ok := onlyExtras(c); ok && extras == nil {
			extras = e
			continue
		}
		rest = append(rest, c)
	}
	return extras, rest
}

// onlyExtras reports the extras of a node made of extra comparisons alone.
func onlyExtras(n *markerNode) ([]string, bool) {
	switch n.op {
	case "":
		if n.cmp == "==" && n.lhs == "extra" {
			return []string{n.rhs}, true
		}
		if n.cmp == "==" && n.rhs == "extra" {
			return []string{n.lhs}, true
		}
		return nil, false
	case "or":
		var out []string
		for _, c := range n.children {
			e, ok := onlyExtras(c)
			if !ok {
				return nil, false
			}
			out = append(out, e...)
		}
		return out, true
	}
	return nil, false
}

// render joins the remaining terms of an "and" as written.
func render(marker string, terms []*markerNode) string {
	var parts []string
	for _, t := range terms {
		text := marker[t.start:t.end]
		if t.op == "or" && len(terms) > 1 && !strings.HasPrefix(text, "(") {
			text = "(" + text + ")"
		}
		parts = append(parts, text)
	}
	return strings.Join(parts, " and ")
}

type markerParser struct {
	s string
	i int
}

func (p *markerParser) skip() {
	for p.i < len(p.s) && (p.s[p.i] == ' ' || p.s[p.i] == '\t') {
		p.i++
	}
}

// keyword consumes word when it is next and stands alone.
func (p *markerParser) keyword(word string) bool {
	p.skip()
	end := p.i + len(word)
	if end > len(p.s) || p.s[p.i:end] != word {
		return false
	}
	if end < len(p.s) && (isAlnum(p.s[end]) || p.s[end] == '_') {
		return false
	}
	p.i = end
	return true
}

func (p *markerParser) or() (*markerNode, bool) {
	return p.chain("or", p.and)
}

func (p *markerParser) and() (*markerNode, bool) {
	return p.chain("and", p.atom)
}

func (p *markerParser) chain(op string, next func() (*markerNode, bool)) (*markerNode, bool) {
	first, ok := next()
	if !ok {
		return nil, false
	}
	n := &markerNode{op: op, children: []*markerNode{first}, start: first.start, end: first.end}
	for p.keyword(op) {
		c, ok := next()
		if !ok {
			return nil, false
		}
		n.children = append(n.children, c)
		n.end = c.end
	}
	if len(n.children) == 1 {
		return first, true
	}
	return n, true
}

func (p *markerParser) atom() (*markerNode, bool) {
	p.skip()
	start := p.i
	if p.i < len(p.s) && p.s[p.i] == '(' {
		p.i++
		n, ok := p.or()
		p.skip()
		if !ok || p.i >= len(p.s) || p.s[p.i] != ')' {
			return nil, false
		}
		p.i++
		n.start, n.end = start, p.i
		return n, true
	}
	lhs, ok := p.value()
	if !ok {
		return nil, false
	}
	cmp, ok := p.comparison()
	if !ok {
		return nil, false
	}
	rhs, ok := p.value()
	if !ok {
		return nil, false
	}
	return &markerNode{lhs: lhs, cmp: cmp, rhs: rhs, start: start, end: p.i}, true
}

func (p *markerParser) value() (string, bool) {
	p.skip()
	if p.i >= len(p.s) {
		return "", false
	}
	if q := p.s[p.i]; q == '"' || q == '\'' {
		end := strings.IndexByte(p.s[p.i+1:], q)
		if end < 0 {
			return "", false
		}
		v := p.s[p.i+1 : p.i+1+end]
		p.i += end + 2
		return v, true
	}
	start := p.i
	for p.i < len(p.s) && (isAlnum(p.s[p.i]) || p.s[p.i] == '_' || p.s[p.i] == '.') {
		p.i++
	}
	return p.s[start:p.i], p.i > start
}

func (p *markerParser) comparison() (string, bool) {
	p.skip()
	for _, op := range []string{"===", "==", "!=", "<=", ">=", "~=", "<", ">"} {
		if strings.HasPrefix(p.s[p.i:], op) {
			p.i += len(op)
			return op, true
		}
	}
	if p.keyword("not") {
		if p.keyword("in") {
			return "not in", true
		}
		return "", false
	}
	if p.keyword("in") {
		return "in", true
	}
	return "", false
}

// truth is whether a marker holds in every environment of a project.
type truth int

const (
	maybe truth = iota // in some of them, or not known
	yes
	no
)

// markerText writes marker as Python's packaging library does. ok is unset
// for one guget does not read.
func markerText(marker string) (text string, ok bool) {
	p := &markerParser{s: marker}
	node, ok := p.or()
	if p.skip(); !ok || p.i != len(p.s) || strings.Contains(marker, `\`) {
		return "", false
	}
	return node.text(true)
}

func (n *markerNode) text(top bool) (string, bool) {
	if n.op == "" {
		// The variable is the operand without quotes, which this tree does
		// not tell apart but by its name.
		name := func(s string) bool { return markerNames[s] }
		if name(n.lhs) == name(n.rhs) || strings.Contains(n.lhs+n.rhs, `"`) {
			return "", false
		} else if name(n.lhs) {
			return n.lhs + " " + n.cmp + ` "` + n.rhs + `"`, true
		}
		return `"` + n.lhs + `" ` + n.cmp + " " + n.rhs, true
	}
	var parts []string
	for _, c := range n.children {
		s, ok := c.text(false)
		if !ok {
			return "", false
		}
		parts = append(parts, s)
	}
	s := strings.Join(parts, " "+n.op+" ")
	if n.start < n.children[0].start && !top {
		s = "(" + s + ")"
	}
	return s, true
}

// markerNames are the variables a marker compares.
var markerNames = map[string]bool{"python_version": true, "python_full_version": true, "os_name": true, "sys_platform": true, "platform_release": true,
	"platform_system": true, "platform_version": true, "platform_machine": true, "platform_python_implementation": true, "implementation_name": true,
	"implementation_version": true}

// environment is what is known of where a project runs.
type environment struct {
	// python is the lowest Python it supports, or the only one when exact;
	// nil when it states none.
	python *Version
	exact  bool
	// goos is the one platform it runs on, or "" for any.
	goos string
	// machine is what platform_machine is there, or "" when not known.
	machine string
	// extra is the extra a marker is judged for, "" for none. It counts
	// only with extras set; otherwise a marker about extras may go either way.
	extra  string
	extras bool
}

// holds reports whether marker holds in every environment of a project
// whose lowest supported Python is python (nil when it states none). Only
// comparisons of the Python version are judged; any other may go either
// way. An empty marker always holds.
func holds(marker string, python *Version) truth { return environment{python: python}.holds(marker) }

func (e environment) holds(marker string) truth {
	marker = strings.TrimSpace(marker)
	if marker == "" {
		return yes
	}
	p := &markerParser{s: marker}
	node, ok := p.or()
	if p.skip(); !ok || p.i != len(p.s) {
		return maybe
	}
	return node.holds(e)
}

func (n *markerNode) holds(e environment) truth {
	switch n.op {
	case "and", "or":
		// One no settles an "and", one yes an "or".
		settles, result := no, yes
		if n.op == "or" {
			settles, result = yes, no
		}
		for _, c := range n.children {
			switch t := c.holds(e); t {
			case settles:
				return settles
			case maybe:
				result = maybe
			}
		}
		return result
	}
	op, value, short := n.cmp, n.rhs, n.lhs == "python_version"
	switch {
	case n.lhs == "python_version" || n.lhs == "python_full_version":
	case n.rhs == "python_version" || n.rhs == "python_full_version":
		value, short = n.lhs, n.rhs == "python_version"
		if turned := map[string]string{"<": ">", "<=": ">=", ">": "<", ">=": "<="}[op]; turned != "" {
			op = turned
		}
	case e.extras && (n.lhs == "extra" || n.rhs == "extra"):
		if n.lhs != "extra" {
			value = n.lhs
		}
		if op != "==" && op != "!=" {
			return maybe
		}
		if (normalize(value) == normalize(e.extra)) == (op == "==") {
			return yes
		}
		return no
	case e.machine != "" && (n.lhs == "platform_machine" || n.rhs == "platform_machine"):
		if n.lhs != "platform_machine" {
			value = n.lhs
		}
		if op != "==" && op != "!=" {
			return maybe
		}
		if (value == e.machine) == (op == "==") {
			return yes
		}
		return no
	default:
		return n.onPlatform(e.goos)
	}
	// "3.8.*" is every 3.8.
	bare, series := strings.CutSuffix(value, ".*")
	series = series && (op == "==" || op == "!=")
	if !series {
		bare = value
	}
	bound, err := ParseVersion(bare)
	if e.python == nil || err != nil {
		return maybe
	}
	lowest := *e.python
	if short {
		// python_version is the major and minor version alone.
		release := append(append([]int{}, lowest.release...), 0)[:2]
		lowest, _ = ParseVersion(strconv.Itoa(release[0]) + "." + strconv.Itoa(release[1]))
	}
	// Without a patch version, exact is any of 3.12's, and only a marker
	// about another one of those is left open.
	sure := short || len(lowest.release) > 2 || !sameMinor(lowest, bound) || series && len(bound.release) <= 2
	if c, err := parseConstraint(op + value); e.exact && sure && err == nil {
		if c.allows(lowest) {
			return yes
		}
		return no
	}
	if n := len(bound.release); series && len(lowest.release) > n {
		lowest = Version{epoch: lowest.epoch, release: lowest.release[:n]}
	}
	c := CompareVersions(lowest, bound)
	switch {
	case op == ">=" && c >= 0, op == ">" && c > 0, op == "!=" && c > 0:
		return yes
	case op == "<" && c >= 0, op == "<=" && c > 0, op == "==" && c > 0:
		return no
	}
	return maybe
}

// places are the environments e covers, one for each minor version of
// Python it can be and each kind of operating system.
func (e environment) places(pythons []string, allows func([]string, Version) bool) []environment {
	versions := []*Version{e.python}
	if !e.exact {
		first := 6
		versions = []*Version{{release: []int{2, 7}}}
		if e.python != nil && len(e.python.release) > 1 && e.python.release[0] == 3 {
			first, versions = e.python.release[1], nil
		}
		for minor := first; minor <= max(first, newestMinor); minor++ {
			if v := (Version{release: []int{3, minor}}); minor == first || allows(pythons, v) {
				versions = append(versions, &v)
			}
		}
	}
	systems := []string{e.goos}
	if e.goos == "" {
		systems = []string{"linux", "darwin", "windows", otherSystem}
	}
	var out []environment
	for _, v := range versions {
		for _, goos := range systems {
			out = append(out, environment{python: v, exact: v != nil, goos: goos})
		}
	}
	return out
}

const (
	// newestMinor is the last Python 3 version told apart from later ones.
	newestMinor = 16
	// otherSystem stands for every system not in platformMarkers.
	otherSystem = "other"
)

// platformMarkers are what markers read on each operating system.
var platformMarkers = map[string]map[string]string{
	"linux":   {"sys_platform": "linux", "platform_system": "Linux", "os_name": "posix", "platform_python_implementation": "CPython", "implementation_name": "cpython"},
	"darwin":  {"sys_platform": "darwin", "platform_system": "Darwin", "os_name": "posix", "platform_python_implementation": "CPython", "implementation_name": "cpython"},
	"windows": {"sys_platform": "win32", "platform_system": "Windows", "os_name": "nt", "platform_python_implementation": "CPython", "implementation_name": "cpython"},
}

// platforms are the values sys_platform can have.
var platforms = map[string]bool{"linux": true, "linux2": true, "darwin": true, "win32": true, "cygwin": true, "msys": true, "emscripten": true,
	"wasi": true, "android": true, "ios": true, "tvos": true, "watchos": true, "java": true, "aix": true, "sunos5": true,
	"freebsd": true, "openbsd": true, "netbsd": true, "dragonfly": true, "haiku": true}

// onPlatform judges a comparison with what goos and CPython say of
// themselves.
func (n *markerNode) onPlatform(goos string) truth {
	if goos == otherSystem {
		for _, values := range platformMarkers {
			if v := values["sys_platform"]; n.cmp == "==" && (n.lhs == "sys_platform" && n.rhs == v || n.rhs == "sys_platform" && n.lhs == v) {
				return no
			}
		}
		return maybe
	}
	is, ok := platformMarkers[goos][n.lhs]
	want := n.rhs
	if !ok {
		is, ok = platformMarkers[goos][n.rhs]
		want = n.lhs
	}
	if goos == "" && (n.lhs == "sys_platform" && !platforms[n.rhs] || n.rhs == "sys_platform" && !platforms[n.lhs]) {
		// "sys_platform == 'never'" is how a package is left out.
		is, want, ok = "", "never", true
	}
	if !ok || n.cmp != "==" && n.cmp != "!=" {
		return maybe
	}
	if (is == want) == (n.cmp == "==") {
		return yes
	}
	return no
}
