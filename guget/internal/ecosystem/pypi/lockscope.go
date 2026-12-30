package pypi

import (
	"maps"
	"regexp"
	"slices"
	"strings"
)

// lockScope is the Pythons a lockfile covers. A nil one judges no marker.
type lockScope struct {
	alg *markerAlg
	py  mref
	// openEnded is set for PDM, which reads an upper bound of 4.0 as none.
	openEnded bool
}

// newLockScope reads a requires-python, or a Poetry python constraint.
func newLockScope(python string) *lockScope {
	python = strings.TrimSpace(python)
	if v, err := ParseVersion(strings.TrimLeft(python, "^~")); err == nil && strings.IndexAny(python, "^~") == 0 {
		up := []int{v.release[0] + 1}
		if python[0] == '~' && len(v.release) > 1 {
			up = []int{v.release[0], v.release[1] + 1}
		}
		python = ">=" + v.String() + ",<" + releaseString(up)
	}
	py, ok := parseUVPython(python)
	if !ok {
		return nil
	}
	c := newUVCtx(py)
	return &lockScope{alg: c.alg, py: c.pyNode}
}

// holds reports whether marker holds on every Python of the scope, on none,
// or depends on more than that.
func (s *lockScope) holds(marker string) truth {
	if strings.TrimSpace(marker) == "" {
		return yes
	}
	if s == nil {
		return maybe
	}
	m, ok := s.alg.parse(marker)
	switch {
	case !ok:
		return maybe
	case s.alg.disjoint(m, s.py):
		return no
	case s.alg.disjoint(s.alg.not(m), s.py):
		return yes
	}
	return maybe
}

// partly reports whether marker holds on some Pythons of the scope only.
func (s *lockScope) partly(marker string) bool {
	return s != nil && strings.Contains(marker, "python") && s.holds(marker) == maybe
}

// applying are the requirements in requires that no extra brings in and
// whose marker can hold. ok is false when guget cannot read one.
func (s *lockScope) applying(requires []string) (out []requirement, ok bool) {
	for _, line := range requires {
		if extraOnly(line) {
			continue
		}
		q, err := parseRequirement(line)
		if err != nil || q.url != "" {
			return nil, false
		}
		q.marker = strings.ReplaceAll(strings.Join(strings.Fields(q.marker), " "), "'", `"`)
		if s.holds(q.marker) != no {
			out = append(out, q)
		}
	}
	return out, true
}

// pythonBound is one bound of a Requires-Python.
var pythonBound = regexp.MustCompile(`^(>=|<=|<|>|!=|==|~=) *([0-9]+(?:\.[0-9]+)*(?:\.\*)?)$`)

// takes reports whether a version with this Requires-Python runs on every
// Python of the scope. ok is false when guget cannot tell.
func (s *lockScope) takes(requires string) (fits, ok bool) {
	if strings.TrimSpace(requires) == "" {
		return true, true
	}
	if s == nil {
		return false, false
	}
	var terms []string
	for c := range strings.SplitSeq(strings.Trim(requires, ", "), ",") {
		m := pythonBound.FindStringSubmatch(strings.TrimSpace(c))
		if m == nil {
			return false, false
		}
		if s.openEnded && m[1] == "<" && (m[2] == "4" || m[2] == "4.0") {
			continue
		}
		terms = append(terms, "python_full_version "+m[1]+` "`+m[2]+`"`)
	}
	if len(terms) == 0 {
		return true, true
	}
	all, ok := s.alg.parse(strings.Join(terms, " and "))
	return ok && s.alg.disjoint(s.alg.not(all), s.py), ok
}

// plainMarker is a marker of one comparison, which the tools write as it is.
var plainMarker = regexp.MustCompile(`^[a-z_]+ (==|!=|<=?|>=?) "[A-Za-z0-9_.]+"$`)

// needEdge says that parent, or the project when "", requires child under
// marker. unread is set for a marker guget would not merge as the tool does.
type needEdge struct {
	child, parent, marker, group string
	unread                       bool
}

// lockMarks are the markers of the locked packages once their edges are now
// instead of old. A package keeps its marker while what requires it stays.
// ok is false when one gets a marker guget does not write, or when a group
// starts or stops needing a package.
func lockMarks(old, now []needEdge, marks map[string]string) (map[string]string, bool) {
	into := func(edges []needEdge) map[string][]needEdge {
		out := map[string][]needEdge{}
		for _, e := range edges {
			out[e.child] = append(out[e.child], e)
		}
		for _, list := range out {
			slices.SortFunc(list, func(a, b needEdge) int {
				return strings.Compare(a.parent+"\n"+a.group+"\n"+a.marker, b.parent+"\n"+b.group+"\n"+b.marker)
			})
		}
		return out
	}
	groups := func(edges []needEdge) map[string]string {
		in := map[string]map[string]bool{}
		for grew := true; grew; {
			grew = false
			for _, e := range edges {
				from := in[e.parent]
				if e.parent == "" {
					from = map[string]bool{e.group: true}
				}
				if in[e.child] == nil {
					in[e.child] = map[string]bool{}
				}
				for g := range from {
					grew = grew || !in[e.child][g]
					in[e.child][g] = true
				}
			}
		}
		out := map[string]string{}
		for name, set := range in {
			out[name] = strings.Join(sortedKeys(set), "\n")
		}
		return out
	}
	was, is := into(old), into(now)
	wasIn, isIn := groups(old), groups(now)
	marks = maps.Clone(marks)
	stale := map[string]bool{}
	for name := range is {
		if g, locked := wasIn[name]; locked && g != isIn[name] {
			return nil, false
		}
		stale[name] = !slices.Equal(was[name], is[name])
	}
	for range len(is) + 1 {
		again := false
		for _, name := range sortedKeys(is) {
			if !stale[name] {
				continue
			}
			stale[name] = false
			mark, sure, first := "", true, true
			for _, e := range is[name] {
				m, from := e.marker, marks[e.parent]
				if m == "" && from == "" {
					mark, sure = "", true
					break
				}
				if m == "" {
					m = from
				} else if from != "" && from != m {
					sure = false
				}
				sure = sure && !e.unread && (first || m == mark)
				mark, first = m, false
			}
			if !sure {
				return nil, false
			}
			if mark == marks[name] {
				continue
			}
			marks[name] = mark
			for _, e := range now {
				if e.parent == name {
					stale[e.child], again = true, true
				}
			}
		}
		if !again {
			return marks, true
		}
	}
	return nil, false
}

// setMark changes a block's marker line, which follows its groups.
func setMark(text, key, from, to string) (string, bool) {
	if from == to {
		return text, true
	}
	if from != "" {
		line := "\n" + key + " = " + markerTOML(from) + "\n"
		if !strings.Contains(text, line) {
			return text, false
		}
		text = strings.Replace(text, line, "\n", 1)
	}
	if to == "" {
		return text, true
	}
	at := strings.Index(text, "\ngroups = [")
	if at < 0 {
		return text, false
	}
	at += 1 + strings.Index(text[at+1:], "\n")
	return text[:at] + "\n" + key + " = " + markerTOML(to) + text[at:], true
}

func markerTOML(marker string) string { return `"` + strings.ReplaceAll(marker, `"`, `\"`) + `"` }
