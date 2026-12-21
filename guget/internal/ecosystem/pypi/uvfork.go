package pypi

import (
	"maps"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// uv resolves a project once per fork: each environment the lock records
// in resolution-markers (or the whole Python range when it records none)
// is solved on its own, highest Python first, and the forks are merged
// into one graph. A package's dependency markers are the requirement's
// marker within the forks that took the dependency, simplified by what
// the package's own reach already says.

// uvPython is the project's requires-python as uv reads it: a release
// range, with the text uv.lock writes for it.
type uvPython struct {
	text   string
	lo, hi mbound
	floor  Version
	// maxMinor is the newest 3.x a wheel tag may name and stay in
	// uv.lock under the upper bound.
	maxMinor int
}

// parseUVPython reads ">=X.Y" with an optional "<V" or "<=V" after it.
func parseUVPython(spec string) (uvPython, bool) {
	parts := strings.Split(spec, ",")
	if len(parts) > 2 {
		return uvPython{}, false
	}
	floor, ok := uvRequiresPythonFloor(parts[0])
	if !ok {
		return uvPython{}, false
	}
	out := uvPython{floor: floor, maxMinor: math.MaxInt,
		lo: mbound{kind: mIncluded, v: mval{rel: trimRelease(floor.release)}}}
	texts := []string{strings.Join(strings.Fields(parts[0]), "")}
	if len(parts) == 2 {
		up := strings.Join(strings.Fields(parts[1]), "")
		kind, rest := mExcluded, ""
		switch {
		case strings.HasPrefix(up, "<="):
			kind, rest = mIncluded, up[2:]
		case strings.HasPrefix(up, "<") && !strings.ContainsAny(up[1:], "<>=!~*"):
			rest = up[1:]
		default:
			return uvPython{}, false
		}
		v, err := ParseVersion(rest)
		if err != nil || v.IsPrerelease() || v.hasPost || len(v.local) > 0 || v.epoch != 0 {
			return uvPython{}, false
		}
		rel := trimRelease(v.release)
		out.hi = mbound{kind: kind, v: mval{rel: rel}}
		switch {
		case rel[0] > 3:
		case rel[0] < 3 || len(rel) < 2:
			return uvPython{}, false
		default:
			out.maxMinor = rel[1]
			if kind == mExcluded && len(rel) == 2 {
				out.maxMinor--
			}
		}
		if lowerLess(mvVersion, out.lo, mbound{kind: mIncluded, v: out.hi.v}) >= 0 {
			return uvPython{}, false
		}
		texts = append(texts, up)
	}
	out.text = strings.Join(texts, ", ")
	return out, true
}

// uvCtx is what the forks of one write share.
type uvCtx struct {
	alg    *markerAlg
	py     uvPython
	pyNode mref
}

func newUVCtx(py uvPython) *uvCtx {
	c := &uvCtx{alg: newMarkerAlg(), py: py}
	c.pyNode = c.alg.rangeNode(mPython, pyRange(py.lo, py.hi))
	return c
}

func (c *uvCtx) simp(x mref) mref { return c.alg.simplifyPython(x, c.py.lo, c.py.hi) }
func (c *uvCtx) cplx(x mref) mref { return c.alg.complexifyPython(x, c.py.lo, c.py.hi) }

// show is a marker as uv.lock writes it under requires-python.
func (c *uvCtx) show(x mref) string { return c.alg.str(c.simp(x)) }

// pythonRange is the Pythons a marker can hold for, as uv bounds it:
// the span of the Python ranges on its paths to true. has is false when
// no path limits the Python.
func (a *markerAlg) pythonRange(x mref) (lo, hi mbound, has bool) {
	if x == mTrue || x == mFalse {
		return mbound{}, mbound{}, false
	}
	var ranges []mset
	var walk func(r mref, cur mset)
	walk = func(r mref, cur mset) {
		switch r {
		case mTrue:
			ranges = append(ranges, cur)
			return
		case mFalse:
			return
		}
		n := a.nodes[r]
		if n.v.kind == mvExtra {
			walk(n.hi, cur)
			walk(n.lo, cur)
			return
		}
		for _, e := range n.edges {
			if n.v == mPython {
				walk(e.to, e.r)
			} else {
				walk(e.to, cur)
			}
		}
	}
	walk(x, fullSet())
	var all mset
	limited := false
	for _, r := range ranges {
		if !(len(r) == 1 && r[0].lo.kind == mUnbounded && r[0].hi.kind == mUnbounded) {
			limited = true
		}
		all = union(mvVersion, all, r)
	}
	if !limited || len(all) == 0 {
		return mbound{}, mbound{}, false
	}
	return all[0].lo, all[len(all)-1].hi, true
}

// uvForkEnv is one fork: its marker within requires-python and the
// Pythons it covers.
type uvForkEnv struct {
	m      mref
	lo, hi mbound
	floor  Version
}

// forkEnv reads a fork marker (already within requires-python).
func (c *uvCtx) forkEnv(m mref) (uvForkEnv, bool) {
	lo, hi, has := c.alg.pythonRange(m)
	if !has {
		lo, hi = c.py.lo, c.py.hi
	}
	if lo.kind != mIncluded {
		return uvForkEnv{}, false
	}
	v, err := ParseVersion(releaseString(lo.v.rel))
	if err != nil {
		return uvForkEnv{}, false
	}
	return uvForkEnv{m: m, lo: lo, hi: hi, floor: v}, true
}

// orderForks puts forks in the order uv solves them: the highest lowest
// Python first, the lock's order among equals.
func orderForks(forks []uvForkEnv) []uvForkEnv {
	out := slices.Clone(forks)
	sort.SliceStable(out, func(i, j int) bool { return lowerLess(mvVersion, out[i].lo, out[j].lo) > 0 })
	return out
}

// uvPref is a version uv prefers for a package: one the lock records, in
// the forks given by marker, or one an earlier fork took.
type uvPref struct {
	v      Version
	marker mref
	lock   bool
}

// pythonFit is how a version's Requires-Python meets a fork.
type pythonFit int

const (
	pythonFits pythonFit = iota
	// pythonSplits: uv would split the fork at the version's lowest Python.
	pythonSplits
	// pythonAbove: the version needs a Python above the fork's.
	pythonAbove
)

// fitPython places a Requires-Python against a fork as uv does: its
// lowest Python at most the fork's lowest fits; one inside the fork
// splits it; one past the fork rules the version out there.
func fitPython(requiresPython string, f uvForkEnv) (pythonFit, bool) {
	lower, ok := fileLowerBound(requiresPython)
	if !ok {
		return 0, false
	}
	if lowerLess(mvVersion, lower, f.lo) <= 0 {
		return pythonFits, true
	}
	if f.hi.kind == mUnbounded || upperLess(mvVersion, mbound{kind: flipKind(lower.kind), v: lower.v}, f.hi) < 0 {
		return pythonSplits, true
	}
	return pythonAbove, true
}

// flipKind is the kind of the upper bound that ends where a lower bound
// starts.
func flipKind(k int8) int8 {
	if k == mIncluded {
		return mExcluded
	}
	return mIncluded
}

// fileLowerBound is the lower end of a Requires-Python's bounding range,
// release numbers only.
func fileLowerBound(requiresPython string) (mbound, bool) {
	requiresPython = strings.TrimSpace(requiresPython)
	if requiresPython == "" {
		return mbound{}, true
	}
	c, err := parseConstraint(requiresPython)
	if err != nil || len(c.alts) != 1 {
		return mbound{}, false
	}
	out := mbound{}
	for _, cl := range c.alts[0] {
		var b mbound
		switch cl.op {
		case ">=", "~=", "==":
			b = mbound{kind: mIncluded, v: mval{rel: trimRelease(cl.v.release)}}
		case ">":
			b = mbound{kind: mExcluded, v: mval{rel: trimRelease(cl.v.release)}}
		case "!=", "<", "<=":
			continue
		default:
			return mbound{}, false
		}
		if cl.v.epoch != 0 || cl.v.IsPrerelease() || cl.v.hasPost || len(cl.v.local) > 0 {
			return mbound{}, false
		}
		if lowerLess(mvVersion, b, out) > 0 {
			out = b
		}
	}
	return out, true
}

// wheelBelow reports whether some file of a version can serve a Python
// below the fork's upper bound, as uv requires before taking the version
// in a fork with one. ok is false where guget cannot tell.
func wheelBelow(files uvFiles, hi mbound) (below, ok bool) {
	if hi.kind == mUnbounded || files.sdist != nil {
		return true, true
	}
	for _, w := range files.wheels {
		name := w.url[strings.LastIndex(w.url, "/")+1:]
		minor, ok := wheelMinPython(name)
		if !ok {
			return false, false
		}
		if minor < 0 {
			return true, true
		}
		c := cmpVal(mvVersion, mval{rel: []int{3, minor}}, hi.v)
		if c < 0 || c == 0 && hi.kind == mIncluded {
			return true, true
		}
	}
	return false, false
}

// wheelMinPython is the lowest Python 3 minor a wheel's tags name, or -1
// for a tag that names none.
func wheelMinPython(filename string) (int, bool) {
	parts := strings.Split(strings.TrimSuffix(filename, ".whl"), "-")
	if len(parts) != 5 && len(parts) != 6 {
		return 0, false
	}
	best := math.MaxInt
	for _, py := range strings.Split(parts[len(parts)-3], ".") {
		switch {
		case py == "py3":
			return -1, true
		case strings.HasPrefix(py, "py2"), strings.HasPrefix(py, "cp2"):
		case len(py) > 3 && (strings.HasPrefix(py, "cp3") || strings.HasPrefix(py, "pp3") || strings.HasPrefix(py, "py3")):
			n, err := strconv.Atoi(py[3:])
			if err != nil {
				return 0, false
			}
			best = min(best, n)
		default:
			return 0, false
		}
	}
	if best == math.MaxInt {
		return 0, false
	}
	return best, true
}

// uvPlatform are uv's platform markers, by the name it filters wheels
// with.
var uvPlatform = map[string]string{
	"linux":   "os_name == 'posix' and sys_platform == 'linux'",
	"windows": "os_name == 'nt' and sys_platform == 'win32'",
	"macos":   "os_name == 'posix' and sys_platform == 'darwin'",
	"android": "sys_platform == 'android'",
	"arm":     "platform_machine == 'aarch64' or platform_machine == 'arm64' or platform_machine == 'ARM64'",
	"x86_64":  "platform_machine == 'x86_64' or platform_machine == 'amd64' or platform_machine == 'AMD64'",
	"x86":     "platform_machine == 'i686' or platform_machine == 'i386' or platform_machine == 'win32' or platform_machine == 'x86'",
	"ppc64le": "platform_machine == 'ppc64le'",
	"ppc64":   "platform_machine == 'ppc64'",
	"s390x":   "platform_machine == 's390x'",
	"riscv64": "platform_machine == 'riscv64'",
	"loong":   "platform_machine == 'loongarch64'",
	"armv7l":  "platform_machine == 'armv7l' or platform_machine == 'armv8l'",
	"armv6l":  "platform_machine == 'armv6l'",
}

// platformMarker is uv's marker for an operating system ("" for none)
// and an architecture ("" for none).
func (c *uvCtx) platformMarker(osName, arch string) mref {
	m := mTrue
	for _, k := range []string{osName, arch} {
		if k == "" {
			continue
		}
		x, ok := c.alg.parse(uvPlatform[k])
		if !ok {
			panic("uv platform marker: " + k)
		}
		m = c.alg.and(m, x)
	}
	return m
}

// wheelTag is what uv reads from a wheel's platform tag: its operating
// system and architecture, "" where it names none.
type wheelTag struct{ os, arch string }

func parseWheelTag(tag string) (wheelTag, bool) {
	linuxArch := func(a string) (string, bool) {
		switch a {
		case "aarch64":
			return "arm", true
		case "x86_64":
			return "x86_64", true
		case "i686":
			return "x86", true
		case "ppc64le", "ppc64", "s390x", "riscv64", "armv7l", "armv6l":
			return a, true
		case "loongarch64":
			return "loong", true
		}
		return "", false
	}
	switch {
	case tag == "any":
		return wheelTag{os: "any"}, true
	case tag == "win32":
		return wheelTag{"windows", "x86"}, true
	case tag == "win_amd64":
		return wheelTag{"windows", "x86_64"}, true
	case tag == "win_arm64":
		return wheelTag{"windows", "arm"}, true
	case tag == "win_ia64":
		return wheelTag{"windows", ""}, true
	}
	// pyodide_<major>_<minor>_wasm32 and pyemscripten_<major>_<minor>_wasm32:
	// uv has no marker set for them, so nothing rules them out.
	for _, prefix := range []string{"pyodide_", "pyemscripten_"} {
		rest, ok := strings.CutPrefix(tag, prefix)
		if !ok {
			continue
		}
		f := strings.Split(rest, "_")
		if len(f) != 3 || f[2] != "wasm32" {
			return wheelTag{}, false
		}
		for _, n := range f[:2] {
			if _, err := strconv.Atoi(n); err != nil {
				return wheelTag{}, false
			}
		}
		return wheelTag{"wasm", "wasm32"}, true
	}
	// ios_<major>_<minor>_<multiarch>: uv has no iOS platform marker,
	// so only the architecture rules a wheel out.
	if rest, ok := strings.CutPrefix(tag, "ios_"); ok {
		f := strings.SplitN(rest, "_", 3)
		if len(f) != 3 {
			return wheelTag{}, false
		}
		if _, err := strconv.Atoi(f[0]); err != nil {
			return wheelTag{}, false
		}
		if _, err := strconv.Atoi(f[1]); err != nil {
			return wheelTag{}, false
		}
		switch f[2] {
		case "arm64_iphoneos", "arm64_iphonesimulator":
			return wheelTag{"ios", "arm"}, true
		case "x86_64_iphonesimulator":
			return wheelTag{"ios", "x86_64"}, true
		}
		return wheelTag{}, false
	}
	f := strings.Split(tag, "_")
	switch f[0] {
	case "manylinux1", "manylinux2010", "manylinux2014", "linux":
		arch, ok := linuxArch(strings.Join(f[1:], "_"))
		return wheelTag{"linux", arch}, ok
	case "manylinux", "musllinux":
		if len(f) < 4 {
			return wheelTag{}, false
		}
		arch, ok := linuxArch(strings.Join(f[3:], "_"))
		return wheelTag{"linux", arch}, ok
	case "macosx":
		if len(f) < 4 {
			return wheelTag{}, false
		}
		switch strings.Join(f[3:], "_") {
		case "arm64":
			return wheelTag{"macos", "arm"}, true
		case "x86_64":
			return wheelTag{"macos", "x86_64"}, true
		case "i386":
			return wheelTag{"macos", "x86"}, true
		case "universal2", "universal", "intel", "fat", "fat3", "fat32", "fat64", "ppc", "ppc64":
			return wheelTag{"macos", ""}, true
		}
	}
	return wheelTag{}, false
}

// wheelReachable reports whether uv keeps a wheel for a package reached
// under reach: a wheel only for platforms reach rules out is left out.
// ok is false where guget cannot tell.
func (c *uvCtx) wheelReachable(filename string, reach mref) (keep, ok bool) {
	if reach == mTrue || c.alg.pythonOnly(c.alg.withoutExtras(reach)) {
		return true, true
	}
	parts := strings.Split(strings.TrimSuffix(filename, ".whl"), "-")
	if len(parts) != 5 && len(parts) != 6 {
		return false, false
	}
	var tags []wheelTag
	any := true
	amd64 := false
	for _, t := range strings.Split(parts[len(parts)-1], ".") {
		w, ok := parseWheelTag(t)
		if !ok {
			return false, false
		}
		if w.os != "any" {
			any = false
		}
		amd64 = amd64 || t == "win_amd64"
		tags = append(tags, w)
	}
	if any {
		return true, true
	}
	all := func(f func(wheelTag) bool) bool {
		for _, t := range tags {
			if !f(t) {
				return false
			}
		}
		return true
	}
	// gone reports whether reach rules out a platform.
	gone := func(osName, arch string) (bool, bool) {
		return c.alg.disjointSure(reach, c.platformMarker(osName, arch))
	}
	if amd64 {
		g, sure := gone("windows", "arm")
		if !sure {
			return false, false
		}
		if !g {
			return true, true
		}
	}
	for _, osName := range []string{"linux", "windows", "macos", "android"} {
		if !all(func(t wheelTag) bool { return t.os == osName }) {
			continue
		}
		arch := tags[0].arch
		if arch == "" || !all(func(t wheelTag) bool { return t.arch == arch }) {
			arch = ""
		}
		g, sure := gone(osName, arch)
		if !sure {
			return false, false
		}
		if g {
			return false, true
		}
	}
	for _, arch := range []string{"arm", "x86_64", "x86", "ppc64le", "ppc64", "s390x", "riscv64", "loong", "armv7l", "armv6l"} {
		if !all(func(t wheelTag) bool { return t.arch == arch }) {
			continue
		}
		g, sure := gone("", arch)
		if !sure {
			return false, false
		}
		if g {
			return false, true
		}
	}
	return true, true
}

// disjointSure is disjoint as uv decides it, which also rules out the
// platform pairs it knows never hold together (os_name 'nt' with
// sys_platform 'linux'). sure is false when only those pairs part x
// and y.
func (a *markerAlg) disjointSure(x, y mref) (disjoint, sure bool) {
	m := a.and(x, y)
	if m == mFalse {
		return true, true
	}
	free := false
	var walk func(r mref, path map[mvar]mset)
	walk = func(r mref, path map[mvar]mset) {
		if free || r == mFalse {
			return
		}
		if r == mTrue {
			if !forcedExclusion(path) {
				free = true
			}
			return
		}
		n := a.nodes[r]
		if n.v.kind != mvString {
			for _, ch := range a.children(r) {
				walk(ch, path)
			}
			return
		}
		for _, e := range n.edges {
			next := maps.Clone(path)
			if old, ok := next[n.v]; ok {
				next[n.v] = intersect(mvString, old, e.r)
			} else {
				next[n.v] = e.r
			}
			walk(e.to, next)
		}
	}
	walk(m, map[mvar]mset{})
	if free {
		return false, true
	}
	return false, false
}

// forcedExclusion reports whether a path's string values can only be
// ones uv knows never hold together.
func forcedExclusion(path map[mvar]mset) bool {
	type choice struct{ bits []uint }
	var forced []choice
	for v, set := range path {
		values := platformValues[mStringKeys[v.key]]
		var bits []uint
		open := false
		for _, s := range set {
			if s.lo.kind != mIncluded || s.hi.kind != mIncluded || s.lo.v.s != s.hi.v.s {
				open = true
				break
			}
			b, ok := values[s.lo.v.s]
			if !ok {
				open = true
				break
			}
			bits = append(bits, b)
		}
		if !open {
			forced = append(forced, choice{bits})
		}
	}
	var try func(i int, acc uint32) bool
	try = func(i int, acc uint32) bool {
		if excludedPair(acc) {
			return false
		}
		if i == len(forced) {
			return true
		}
		for _, b := range forced[i].bits {
			if try(i+1, acc|1<<b) {
				return true
			}
		}
		return false
	}
	return !try(0, 0)
}
