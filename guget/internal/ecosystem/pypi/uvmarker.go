package pypi

import (
	"math"
	"sort"
	"strconv"
	"strings"
)

// uvMarkerVars are the marker variables guget writes as uv does, in the
// order uv writes the terms of an "and". Variables uv rewrites in terms of
// another (platform_system as sys_platform) and the ones whose values imply
// each other's are left out, or kept apart in uvMarker.
var uvMarkerVars = map[string]int{
	"python_full_version":            0,
	"implementation_name":            1,
	"os_name":                        2,
	"platform_machine":               3,
	"platform_python_implementation": 4,
	"sys_platform":                   5,
	"extra":                          6,
}

// platformSystems is the sys_platform uv writes for a platform_system.
var platformSystems = map[string]string{"Windows": "win32", "Linux": "linux", "Darwin": "darwin"}

// uvTerm is one comparison of a marker, as uv writes it.
type uvTerm struct {
	variable string
	op       string
	value    string
	// version is the value of a python_full_version term.
	version Version
}

func (t uvTerm) String() string {
	if t.variable == "extra" {
		return "extra == '" + t.value + "'"
	}
	return t.variable + " " + t.op + " '" + t.value + "'"
}

// uvMarker is marker as uv writes it in uv.lock. With python, the lowest
// Python the project supports, the marker is simplified for the lock's
// dependency lists as uv simplifies it: terms every supported Python meets
// go, and a marker no supported Python meets gives applies false. Without
// it, as in [package.metadata], terms are only rewritten. ok is false for a
// marker guget cannot write as uv does: an "or", parentheses, variables
// whose values uv relates (os_name with sys_platform), and a Python bound
// above python, for which uv splits the resolution.
func uvMarker(marker string, python *Version) (out string, applies, ok bool) {
	marker = strings.TrimSpace(marker)
	if marker == "" {
		return "", true, true
	}
	p := &markerParser{s: marker}
	node, parsed := p.or()
	if p.skip(); !parsed || p.i != len(p.s) {
		return "", false, false
	}
	// An "and" of comparisons, however parenthesized.
	var atoms []*markerNode
	var flatten func(n *markerNode) bool
	flatten = func(n *markerNode) bool {
		switch n.op {
		case "":
			atoms = append(atoms, n)
			return true
		case "and":
			for _, c := range n.children {
				if !flatten(c) {
					return false
				}
			}
			return true
		}
		return false
	}
	if !flatten(node) {
		return "", false, false
	}
	var terms []uvTerm
	seen := map[string]bool{}
	for _, a := range atoms {
		t, keep, holds, ok := uvTermOf(a, python)
		if !ok {
			return "", false, false
		}
		if !holds {
			return "", false, true
		}
		if !keep {
			continue
		}
		// Several != of one string variable are kept, ordered by value;
		// any other repeat is not.
		if seen[t.variable] && (t.op != "!=" || t.variable == "python_full_version") {
			return "", false, false
		}
		seen[t.variable] = true
		terms = append(terms, t)
	}
	for i, t := range terms {
		for _, u := range terms[i+1:] {
			if t.variable == u.variable && (t.op != "!=" || u.op != "!=" || t.value == u.value) {
				return "", false, false
			}
		}
	}
	if seen["os_name"] && seen["sys_platform"] || seen["implementation_name"] && seen["platform_python_implementation"] {
		return "", false, false
	}
	sort.SliceStable(terms, func(i, j int) bool {
		if a, b := uvMarkerVars[terms[i].variable], uvMarkerVars[terms[j].variable]; a != b {
			return a < b
		}
		return terms[i].value < terms[j].value
	})
	parts := make([]string, len(terms))
	for i, t := range terms {
		parts[i] = t.String()
	}
	return strings.Join(parts, " and "), true, true
}

// uvTermOf rewrites one comparison. keep is false for a term every
// supported Python meets, holds false for one none meets (with python set).
func uvTermOf(n *markerNode, python *Version) (t uvTerm, keep, holds, ok bool) {
	variable, value, op := n.lhs, n.rhs, n.cmp
	if _, known := uvMarkerVars[variable]; !known && variable != "python_version" && variable != "platform_system" {
		return t, false, false, false
	}
	if strings.ContainsAny(value, "'\"\\") {
		return t, false, false, false
	}
	switch variable {
	case "extra":
		if op != "==" {
			return t, false, false, false
		}
		return uvTerm{variable: "extra", op: "==", value: normalize(value)}, true, true, true
	case "platform_system":
		v, known := platformSystems[value]
		if !known || op != "==" && op != "!=" {
			return t, false, false, false
		}
		return uvTerm{variable: "sys_platform", op: op, value: v}, true, true, true
	case "python_version", "python_full_version":
		return uvPythonTerm(variable, op, value, python)
	}
	if op != "==" && op != "!=" {
		return t, false, false, false
	}
	return uvTerm{variable: variable, op: op, value: value}, true, true, true
}

// uvPythonTerm is a python_version or python_full_version comparison as uv
// writes it: python_full_version, with python_version's two-part bounds
// turned into full-version ones.
func uvPythonTerm(variable, op, value string, python *Version) (t uvTerm, keep, holds, ok bool) {
	v, err := ParseVersion(value)
	if err != nil || v.epoch != 0 {
		return t, false, false, false
	}
	if variable == "python_full_version" {
		// uv compares Python versions in markers by their release alone,
		// trailing zeros trimmed: <= "3.11.0a6" is written <= '3.11'.
		v = Version{release: trimRelease(v.release)}
	} else if v.IsPrerelease() || v.hasPost || len(v.local) > 0 {
		return t, false, false, false
	}
	if variable == "python_version" {
		if len(v.release) != 2 {
			return t, false, false, false
		}
		next := Version{release: []int{v.release[0], v.release[1] + 1}}
		switch op {
		case "<", ">=":
		case "<=":
			op, v = "<", next
		case ">":
			op, v = ">=", next
		case "==", "!=":
			if python != nil {
				// A Python version below the lowest supported one.
				if lessRelease(v, *python) && !sameMinor(v, *python) {
					return t, false, op == "!=", true
				}
				return t, false, false, false
			}
			return uvTerm{variable: "python_full_version", op: op, value: releaseText(v) + ".*", version: v}, true, true, true
		default:
			return t, false, false, false
		}
	} else if op != "<" && op != ">=" && op != "<=" && op != ">" {
		return t, false, false, false
	}
	t = uvTerm{variable: "python_full_version", op: op, value: releaseText(v), version: v}
	if python == nil {
		return t, true, true, true
	}
	switch op {
	case "<":
		if !lessRelease(*python, v) {
			return t, false, false, true // no supported Python is below v
		}
		return t, true, true, true
	case "<=":
		if lessRelease(v, *python) {
			return t, false, false, true // every supported Python is above v
		}
		return t, true, true, true
	case ">":
		if lessRelease(v, *python) {
			return t, false, true, true // every supported Python is above v
		}
		// uv splits the resolution at v.
		return t, false, false, false
	default: // >=
		if !lessRelease(*python, v) {
			return t, false, true, true // every supported Python is at least v
		}
		// uv splits the resolution at v.
		return t, false, false, false
	}
}

// trimRelease is release without trailing zeros, keeping one part.
func trimRelease(release []int) []int {
	n := len(release)
	for n > 1 && release[n-1] == 0 {
		n--
	}
	return append([]int(nil), release[:n]...)
}

// lessRelease compares release numbers alone, zero-padded.
func lessRelease(a, b Version) bool {
	n := max(len(a.release), len(b.release))
	for i := 0; i < n; i++ {
		x, y := 0, 0
		if i < len(a.release) {
			x = a.release[i]
		}
		if i < len(b.release) {
			y = b.release[i]
		}
		if x != y {
			return x < y
		}
	}
	return false
}

func sameMinor(a, b Version) bool {
	at := func(v Version, i int) int {
		if i < len(v.release) {
			return v.release[i]
		}
		return 0
	}
	return at(a, 0) == at(b, 0) && at(a, 1) == at(b, 1)
}

func releaseText(v Version) string {
	parts := make([]string, len(v.release))
	for i, n := range v.release {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, ".")
}

// uvSpecifier is a PEP 440 specifier set as uv writes it: each version
// normalized, the clauses ordered by version. ok is false for one it
// cannot write so: Poetry operators, or two clauses on one version.
func uvSpecifier(spec string) (string, bool) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return "", true
	}
	type part struct {
		text string
		v    Version
	}
	var parts []part
	for _, raw := range strings.Split(spec, ",") {
		raw = strings.TrimSpace(raw)
		op := ""
		for _, o := range []string{"===", "~=", "==", "!=", "<=", ">=", "<", ">"} {
			if strings.HasPrefix(raw, o) {
				op = o
				break
			}
		}
		if op == "" {
			return "", false
		}
		text := strings.TrimSpace(raw[len(op):])
		if op == "===" {
			if !plainTOML(text) || text == "" {
				return "", false
			}
			v, err := ParseVersion(text)
			if err != nil {
				return "", false
			}
			parts = append(parts, part{op + text, v})
			continue
		}
		wild := strings.HasSuffix(text, ".*")
		if wild && op != "==" && op != "!=" {
			return "", false
		}
		v, err := ParseVersion(strings.TrimSuffix(text, ".*"))
		if err != nil {
			return "", false
		}
		s := op + v.String()
		if wild {
			s += ".*"
		}
		parts = append(parts, part{s, v})
	}
	sort.SliceStable(parts, func(i, j int) bool { return CompareVersions(parts[i].v, parts[j].v) < 0 })
	out := make([]string, len(parts))
	for i, p := range parts {
		if i > 0 && CompareVersions(parts[i-1].v, p.v) == 0 {
			return "", false
		}
		out[i] = p.text
	}
	return strings.Join(out, ","), true
}

// uvRequiresPythonFloor is the lowest Python a requires-python of the
// form ">=X.Y" allows; other forms are not ones guget resolves for.
func uvRequiresPythonFloor(spec string) (Version, bool) {
	spec = strings.TrimSpace(spec)
	if !strings.HasPrefix(spec, ">=") || strings.ContainsAny(spec[2:], ",<>=!~*") {
		return Version{}, false
	}
	v, err := ParseVersion(strings.TrimSpace(spec[2:]))
	if err != nil || v.IsPrerelease() || v.hasPost || len(v.local) > 0 || v.epoch != 0 || len(v.release) < 2 {
		return Version{}, false
	}
	return v, true
}

// fileSupports reports whether a file's Requires-Python lets the lowest
// supported Python use it, as uv decides: the lower bound of its range is
// at most python. ok is false for a specifier guget does not read.
func fileSupports(requiresPython string, python Version) (supports, ok bool) {
	requiresPython = strings.TrimSpace(requiresPython)
	if requiresPython == "" {
		return true, true
	}
	c, err := parseConstraint(requiresPython)
	if err != nil || len(c.alts) != 1 {
		return false, false
	}
	// The bounding range's lower end: the highest >=, >, ~=, or == bound.
	var lower *Version
	strict := false
	for _, cl := range c.alts[0] {
		var b Version
		s := false
		switch cl.op {
		case ">=", "~=":
			b = cl.v
		case ">":
			b, s = cl.v, true
		case "==":
			b = cl.v
		case "!=", "<", "<=":
			continue
		default:
			return false, false
		}
		if lower == nil || lessRelease(*lower, b) || !lessRelease(b, *lower) && s {
			bb := b
			lower, strict = &bb, s
		}
	}
	if lower == nil {
		return true, true
	}
	if strict {
		if !lessRelease(*lower, python) && !lessRelease(python, *lower) {
			return false, false
		}
		return lessRelease(*lower, python), true
	}
	return !lessRelease(python, *lower), true
}

// uvKeepsWheel reports whether uv lists a wheel in uv.lock for a project
// whose lowest Python is python: wheels for older Pythons only are left
// out. ok is false for a tag guget does not know.
func uvKeepsWheel(filename string, python Version) (keep, ok bool) {
	return uvKeepsWheelIn(filename, python, math.MaxInt)
}

// uvKeepsWheelIn is uvKeepsWheel under a requires-python whose upper
// bound leaves maxMinor the newest 3.x: wheels for newer Pythons only are
// left out too.
func uvKeepsWheelIn(filename string, python Version, maxMinor int) (keep, ok bool) {
	stem := strings.TrimSuffix(filename, ".whl")
	parts := strings.Split(stem, "-")
	if len(parts) != 5 && len(parts) != 6 {
		return false, false
	}
	pyTags := strings.Split(parts[len(parts)-3], ".")
	abiTags := strings.Split(parts[len(parts)-2], ".")
	minor := 0
	if len(python.release) > 1 {
		minor = python.release[1]
	}
	if python.release[0] != 3 {
		return false, false
	}
	cpMinor := func(tag, prefix string) (int, bool) {
		if !strings.HasPrefix(tag, prefix+"3") || len(tag) < len(prefix)+2 {
			return 0, false
		}
		n, err := strconv.Atoi(tag[len(prefix)+1:])
		return n, err == nil
	}
	for _, abi := range abiTags {
		switch {
		case abi == "abi3":
			return true, true
		case abi == "none":
			for _, py := range pyTags {
				switch {
				case py == "py3":
					return true, true
				case strings.HasPrefix(py, "py2"):
					continue
				case strings.HasPrefix(py, "py3"):
					n, ok := cpMinor(py, "py")
					if !ok {
						return false, false
					}
					if n <= maxMinor {
						return true, true
					}
				case strings.HasPrefix(py, "cp3"), strings.HasPrefix(py, "pp3"):
					n, ok := cpMinor(py, py[:2])
					if !ok {
						return false, false
					}
					if n >= minor && n <= maxMinor {
						return true, true
					}
				case strings.HasPrefix(py, "cp2"), strings.HasPrefix(py, "pp2"):
					continue
				default:
					return false, false
				}
			}
		case strings.HasPrefix(abi, "cp3"):
			for _, py := range pyTags {
				n, ok := cpMinor(py, "cp")
				if !ok {
					return false, false
				}
				if n >= minor && n <= maxMinor {
					return true, true
				}
			}
		case strings.HasPrefix(abi, "cp2"):
			continue
		case strings.HasPrefix(abi, "pypy"):
			for _, py := range pyTags {
				n, ok := cpMinor(py, "pp")
				if !ok {
					return false, false
				}
				if n >= minor && n <= maxMinor {
					return true, true
				}
			}
		case strings.HasPrefix(abi, "graalpy"):
			// graalpy<impl>_<python>_native: uv reads the Python
			// version from the ABI tag, as for cp and pp.
			f := strings.Split(strings.TrimPrefix(abi, "graalpy"), "_")
			if len(f) != 3 || f[2] != "native" {
				return false, false
			}
			if _, err := strconv.Atoi(f[0]); err != nil {
				return false, false
			}
			n, ok := cpMinor("cp"+f[1], "cp")
			if !ok {
				return false, false
			}
			if n >= minor && n <= maxMinor {
				return true, true
			}
		default:
			return false, false
		}
	}
	return false, true
}
