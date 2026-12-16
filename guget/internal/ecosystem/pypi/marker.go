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

// holds reports whether marker holds in every environment of a project
// whose lowest supported Python is python (nil when it states none). Only
// comparisons of the Python version are judged; any other may go either
// way. An empty marker always holds.
func holds(marker string, python *Version) truth {
	marker = strings.TrimSpace(marker)
	if marker == "" {
		return yes
	}
	p := &markerParser{s: marker}
	node, ok := p.or()
	if p.skip(); !ok || p.i != len(p.s) {
		return maybe
	}
	return node.holds(python)
}

func (n *markerNode) holds(python *Version) truth {
	switch n.op {
	case "and", "or":
		// One no settles an "and", one yes an "or".
		settles, result := no, yes
		if n.op == "or" {
			settles, result = yes, no
		}
		for _, c := range n.children {
			switch t := c.holds(python); t {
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
		op = map[string]string{"<": ">", "<=": ">=", ">": "<", ">=": "<="}[op]
	default:
		return maybe
	}
	bound, err := ParseVersion(value)
	if python == nil || err != nil {
		return maybe
	}
	lowest := *python
	if short {
		// python_version is the major and minor version alone.
		release := append(append([]int{}, lowest.release...), 0)[:2]
		lowest, _ = ParseVersion(strconv.Itoa(release[0]) + "." + strconv.Itoa(release[1]))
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
