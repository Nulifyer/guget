package pypi

import (
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// pipPinned is one package of a pip-compile run's result.
type pipPinned struct {
	version Version
	extras  map[string]bool
	via     map[string]bool
}

// relock writes the file as pip-compile's full resolution does: from the
// input after the edit, with the old pins kept until a conflict names them.
// old are the entries as the file has them. It writes nothing unless the same
// resolution of the input before the edit gives the old file. fails is set when
// pip-compile would not write the version asked for either.
func (w *pipWriter) relock(old []*pipEntry, picks, pins map[string]string) (why string, fails bool, err error) {
	w.reader = newLockReader(w.ctx, w.a, func(string) string { return w.index })
	warm := map[string]*Version{}
	for _, e := range old {
		if v, err := ParseVersion(e.version); err == nil {
			warm[e.name] = &v
		}
	}
	for _, name := range w.after.order {
		if _, ok := warm[name]; !ok {
			warm[name] = nil
		}
	}
	w.reader.warm(warm)
	before, why, err := w.resolve(w.before, old, nil)
	if err != nil || why != "" {
		return why, false, err
	}
	if !w.reproduces(before, old) {
		return "requirements.txt is not what pip-compile writes here for " + w.source + " before the edit", false, nil
	}
	after, why, err := w.resolve(w.after, old, picks)
	if err != nil || why != "" {
		return why, why == noVersionsFit || why == noPinsFit, err
	}
	was := map[string]*pipEntry{}
	for _, e := range old {
		was[e.name] = e
	}
	var entries []*pipEntry
	var unsafe []string
	w.pages = w.reader.pages
	for _, name := range sortedKeys(after) {
		p := after[name]
		if want, asked := pins[name]; asked && want != p.version.String() {
			return "pip-compile picks " + name + " " + p.version.String() + ", not " + want, true, nil
		}
		if pipUnsafe[name] {
			unsafe = append(unsafe, name)
			continue
		}
		e := &pipEntry{name: name, version: p.version.String(), marker: w.after.markers[name], via: sortedKeys(p.via)}
		if len(p.extras) > 0 {
			e.extras = "[" + strings.Join(sortedKeys(p.extras), ",") + "]"
		}
		if o := was[name]; o != nil && o.version == e.version {
			e.hashes = o.hashes
		} else {
			w.relocked = w.relocked || o != nil && w.before.reqs[name] == w.after.reqs[name]
			e.hashes, why = w.fileHashes(name, p.version)
			if why != "" {
				return why, false, nil
			}
		}
		entries = append(entries, e)
	}
	w.c.entries = entries
	w.c.tail = pipTail(unsafe, w.hashes && len(entries) > 0)
	if len(entries) == 0 && !strings.HasSuffix(w.c.head, "\n\n") {
		return "requirements.txt needs a full resolution: it has no entries", false, nil
	}
	return "", false, nil
}

// reproduces reports whether found is what the old entries and tail say. A
// comment of the old file may name a package more: the first to ask for a
// version, in the run that chose it.
func (w *pipWriter) reproduces(found map[string]*pipPinned, old []*pipEntry) bool {
	var unsafe []string
	n := 0
	for name := range found {
		if pipUnsafe[name] {
			unsafe = append(unsafe, name)
		} else {
			n++
		}
	}
	tail := pipTailNames(w.c.tail)
	if n != len(old) || len(unsafe) != len(tail) || slices.ContainsFunc(unsafe, func(name string) bool { return !tail[name] }) {
		return false
	}
	for _, e := range old {
		p := found[e.name]
		if p == nil || p.version.String() != e.version || e.marker != w.before.markers[e.name] || !slices.Equal(sortedKeys(p.extras), e.extraSet()) {
			return false
		}
		for by := range p.via {
			if !hasString(e.via, by) {
				return false
			}
		}
	}
	return true
}

// pipTail is how pip-compile ends a file with unsafe packages.
func pipTail(unsafe []string, hashes bool) string {
	if len(unsafe) == 0 {
		return ""
	}
	tail := "\n# The following packages are considered to be unsafe in a requirements file:\n"
	if hashes {
		tail = "\n# WARNING: The following packages were not pinned, but pip requires them to be\n# pinned when the requirements file includes hashes and the requirement is not\n# satisfied by a package already installed. Consider using the --allow-unsafe flag.\n"
	}
	for _, name := range sortedStrings(unsafe) {
		tail += "# " + name + "\n"
	}
	return tail
}

// machines are what platform_machine reads, by system and Go's name for the
// processor.
var machines = map[string]string{
	"linux amd64": "x86_64", "linux arm64": "aarch64", "darwin amd64": "x86_64", "darwin arm64": "arm64", "windows amd64": "AMD64", "windows arm64": "ARM64",
}

// env is where pip-compile runs: the header's Python, on this machine.
func (w *pipWriter) env() environment {
	return environment{python: &w.python, exact: true, goos: w.a.goos, machine: machines[w.a.goos+" "+runtime.GOARCH]}
}

// resolve is pip-compile's result for in with the pins of old.
func (w *pipWriter) resolve(in *pipInput, old []*pipEntry, picks map[string]string) (map[string]*pipPinned, string, error) {
	env := w.env()
	env.extras = true
	var plain, extra []lockDep
	place := map[string]int{}
	n := 0
	add := func(name, spec string, extras []string) string {
		c, err := parseConstraint(spec)
		if err != nil || strings.Contains(spec, "===") {
			return "guget does not read " + name + " " + spec
		}
		n++
		if len(extras) == 0 || strings.TrimSpace(spec) != "" {
			d := lockDep{name: name, spec: spec, c: c}
			if len(extras) > 0 {
				d.split = splitAsker(in.names[name])
			}
			plain = append(plain, d)
			if place[name] == 0 {
				place[name] = n
			}
		}
		if len(extras) > 0 {
			id := withExtras(name, extras)
			extra = append(extra, lockDep{name: id, spec: spec, c: c})
			if strings.TrimSpace(spec) == "" && place[id] == 0 {
				place[id] = n
			}
		}
		return ""
	}
	for _, name := range in.order {
		if why := add(name, in.reqs[name], in.extras[name]); why != "" {
			return nil, why, nil
		}
	}
	for _, name := range sortedKeys(picks) {
		if why := add(name, "=="+picks[name], nil); why != "" {
			return nil, why, nil
		}
	}
	root := append(plain, extra...)
	pinned := map[string]lockDep{}
	drop := map[string]bool{}
	for _, e := range old {
		c, err := parseConstraint("==" + e.version)
		if err != nil {
			return nil, e.name + " is pinned at a version guget does not read", nil
		}
		v, err := ParseVersion(e.version)
		if err != nil {
			return nil, e.name + " is pinned at a version guget does not read", nil
		}
		pinned[e.name] = lockDep{name: e.name, spec: "==" + e.version, c: c}
		drop[e.name] = picks[e.name] != "" || !poetryAllows(nonEmpty(in.reqs[e.name]), v)
	}
	s := &libSolver{candidates: func(id string, deps []lockDep, bad map[string]bool) ([]libCand, string, error) {
		name, _ := splitExtraName(id)
		if pin, ok := pinned[name]; ok && !drop[name] {
			deps = append(slices.Clip(deps), pin)
		}
		out, why, err := w.applicable(name, deps, pinned[name].spec)
		return libCands(slices.DeleteFunc(out, func(v Version) bool { return bad[v.String()] })), why, err
	}}
	s.requires = func(id string, at libCand) ([]lockDep, string, error) {
		v := at.Version
		name, extras := splitExtraName(id)
		list, why, err := w.reader.requires(name, v)
		if err != nil || why != "" {
			return nil, why, err
		}
		var out []lockDep
		asked := []string{""}
		if extras != nil {
			c, _ := parseConstraint("==" + v.String())
			out = append(out, lockDep{name: name, spec: "==" + v.String(), c: c, direct: true})
			asked = extras
		} else if strings.TrimSpace(w.reader.requiresPython(name, v)) != "" {
			out = append(out, needPython)
		}
		for _, q := range list {
			holds := no
			for _, x := range asked {
				env.extra = x
				if t := env.holds(q.marker); t == yes || t == maybe && holds == no {
					holds = t
				}
			}
			if holds == no {
				continue
			}
			c, err := parseConstraint(q.spec)
			if holds == maybe {
				return nil, name + " requires " + q.name + " under a marker guget does not judge", nil
			} else if err != nil || strings.Contains(q.spec, "===") {
				return nil, name + " has a requirement guget does not read", nil
			}
			dep := normalize(q.name)
			if len(q.extras) == 0 || strings.TrimSpace(q.spec) != "" {
				d := lockDep{name: dep, spec: q.spec, c: c}
				if len(q.extras) > 0 {
					d.split = splitAsker(q.name)
				}
				out = append(out, d)
			}
			if len(q.extras) > 0 {
				out = append(out, lockDep{name: withExtras(dep, q.extras), spec: q.spec, c: c})
			}
		}
		w.reader.warmRequired(out)
		return out, "", nil
	}
	s.less = func(a, b libOpen) bool {
		key := func(o libOpen) []int {
			k := []int{1, 1, 1, 1, 1 << 30, 1}
			if o.promoted {
				k[0] = 0
			}
			if place[o.name] > 0 {
				k[4] = place[o.name]
			}
			for _, d := range o.deps {
				if d.direct {
					k[1] = 0
					continue
				}
				if exactSpec(d.spec) {
					k[2] = 0
				}
				if cappedClause(d.c) {
					k[3] = 0
				}
				if clauseCount(d.spec) > 0 {
					k[5] = 0
				}
			}
			return k
		}
		if c := slices.Compare(key(a), key(b)); c != 0 {
			return c < 0
		}
		return a.name < b.name
	}
	s.asked = map[[2]string]string{}
	for range 10 {
		s.root, s.saved, s.safe = root, nil, false
		found, conflict, why, err := s.solve()
		if err != nil || why != "" {
			return nil, why, err
		}
		if found != nil {
			return w.pinnedOf(found, s, in), "", nil
		}
		for _, id := range conflict {
			name, _ := splitExtraName(id)
			if _, ok := pinned[name]; !ok || drop[name] {
				return nil, noPinsFit, nil // pip-compile fails
			}
			drop[name] = true
		}
	}
	return nil, noPinsFit, nil
}

// pinnedOf is what pip-compile lists of a solution.
func (w *pipWriter) pinnedOf(found map[string]Version, s *libSolver, in *pipInput) map[string]*pipPinned {
	out := map[string]*pipPinned{}
	for id, v := range found {
		name, extras := splitExtraName(id)
		p := out[name]
		if p == nil {
			p = &pipPinned{version: v, extras: map[string]bool{}, via: map[string]bool{}}
			out[name] = p
			if _, direct := in.reqs[name]; direct {
				p.via[w.input] = true
			}
			switch by, _ := splitExtraName(s.asked[[2]string{name, v.String()}]); by {
			case "", name, askedByNone:
			case askedByItself:
				p.via[name] = true
			default:
				p.via[by] = true // even when its version there lost
			}
		}
		for _, x := range extras {
			p.extras[x] = true
		}
		for _, d := range s.parents[id] {
			if by, _ := splitExtraName(d.from); by != "" && by != name {
				p.via[by] = true
			}
		}
	}
	return out
}

// cappedClause reports whether c has a clause pip takes for an upper bound.
func cappedClause(c constraint) bool {
	return slices.ContainsFunc(slices.Concat(c.alts...), func(cl clause) bool {
		return !cl.any && (cl.op == "<" || cl.op == "<=" || cl.op == "~=" || cl.op == "==" && cl.wildcard)
	})
}

// applicable are the versions of name pip tries under deps, newest first. A
// pre-release counts when a specifier names one, or when nothing else fits; a
// yanked version, when one version is pinned and all that fit are yanked. pip
// took the version of pin before.
func (w *pipWriter) applicable(name string, deps []lockDep, pin string) ([]Version, string, error) {
	page, why, err := w.reader.page(name)
	if err != nil || why != "" {
		return nil, why, err
	}
	pre, exact := false, false
	for _, d := range deps {
		for _, cl := range slices.Concat(d.c.alts...) {
			pre = pre || !cl.any && !cl.wildcard && cl.op != "!=" && cl.v.IsPrerelease()
		}
		exact = exact || exactSpec(d.spec)
	}
	runs := map[string]truth{}
	odd := ""
	var finals, all []Version
	for _, v := range slices.Backward(page.versions) {
		if !allowedBy(deps, v) {
			continue
		}
		t := w.runsOn(page, v)
		if t == no {
			continue
		}
		runs[v.String()] = t
		all = append(all, v)
		if !v.IsPrerelease() {
			finals = append(finals, v)
		}
	}
	out := finals
	if pre || len(finals) == 0 {
		out = all
	}
	yanked := func(v Version) bool { _, y := page.yanked[v.String()]; return y }
	if !exact || slices.ContainsFunc(out, func(v Version) bool { return !yanked(v) }) {
		out = slices.DeleteFunc(slices.Clone(out), yanked)
	}
	for i, v := range out {
		if runs[v.String()] == maybe && pin != "=="+v.raw && pin != "=="+v.String() {
			// pip may take it or not: what follows it is not sure.
			out, odd = out[:i], name+" "+v.String()+" has files for some platforms or Pythons only"
			break
		}
	}
	return out, odd, nil
}

// runsOn reports whether pip on the header's Python can take v of page. It is
// maybe for wheels of some platforms only and for some patch releases.
func (w *pipWriter) runsOn(page *projectPage, v Version) truth {
	out := no
	for _, f := range page.files {
		if f.version != v.String() {
			continue
		}
		t := pipPythonHolds(f.requiresPython, w.python)
		if t != no && strings.HasSuffix(f.filename, ".whl") {
			if r := wheelRuns(f.filename, w.python); r != yes {
				t = r
			}
		} else if t != no && !slices.ContainsFunc(pipArchives, func(ext string) bool { return strings.HasSuffix(f.filename, ext) }) {
			t = no
		}
		if t == yes {
			return yes
		} else if t == maybe {
			out = maybe
		}
	}
	return out
}

// pipPythonHolds reports whether requires holds on every patch release of
// python's minor version, on none, or on some.
func pipPythonHolds(requires string, python Version) truth {
	if strings.TrimSpace(requires) == "" {
		return yes
	}
	c, err := parseConstraint(requires)
	if err != nil || len(python.release) < 2 {
		return maybe
	}
	const patches = 60
	n := 0
	for patch := range patches {
		if c.allows(Version{release: []int{python.release[0], python.release[1], patch}}) {
			n++
		}
	}
	switch n {
	case 0:
		return no
	case patches:
		return yes
	}
	return maybe
}

// wheelRuns reports whether CPython python takes a wheel: yes on every
// platform, maybe on some.
func wheelRuns(filename string, python Version) truth {
	parts := strings.Split(strings.TrimSuffix(filename, ".whl"), "-")
	if len(parts) < 5 || len(python.release) < 2 || python.release[0] != 3 {
		return maybe
	}
	py, abi, platform := parts[len(parts)-3], parts[len(parts)-2], parts[len(parts)-1]
	minor := python.release[1]
	fits := false
	for tag := range strings.SplitSeq(py, ".") {
		for a := range strings.SplitSeq(abi, ".") {
			n := -1
			if len(tag) > 3 {
				n, _ = strconv.Atoi(tag[3:])
			}
			own := "cp3" + strconv.Itoa(minor)
			switch {
			case tag == "py3" || strings.HasPrefix(tag, "py3") && n > 0 && n <= minor:
				fits = fits || a == "none"
			case tag == own:
				fits = fits || a == own || a == "none" || a == "abi3"
			case strings.HasPrefix(tag, "cp3") && n > 1 && n <= minor:
				fits = fits || a == "abi3"
			}
		}
	}
	switch {
	case !fits:
		return no
	case platform == "any":
		return yes
	}
	return maybe
}

// pipEntries is a copy of entries, for an edit that changes them.
func pipEntries(entries []*pipEntry) []*pipEntry {
	out := make([]*pipEntry, len(entries))
	for i, e := range entries {
		c := *e
		c.via, c.hashes = slices.Clone(e.via), slices.Clone(e.hashes)
		out[i] = &c
	}
	return out
}
