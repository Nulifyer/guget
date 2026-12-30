package pypi

import (
	"regexp"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// settle finds the versions pdm.lock ends with when its old entries
// conflict with the edit, as PDM's reuse strategy does: each locked version
// stays while something it does not rule out allows it. fits is false when
// no versions do, when the graph would lose or gain packages, or when PDM
// weighs something guget does not read.
func (w *pdmWriter) settle(moves []ecosystem.LockMove) (why string, err error) {
	tracked := map[string]bool{}
	refresh := map[string]string{}
	for _, m := range moves {
		if m.Refresh {
			tracked[normalize(m.Name)], refresh[normalize(m.Name)] = true, m.Version
		}
	}
	picks := lockPicks(moves)
	s := &libSolver{}
	for _, q := range w.project.reqs {
		spec := q.spec
		if picks[q.name] != "" { // pdm add replaces the requirement
			spec = "==" + picks[q.name]
		}
		d, why := newLockDep(q.name, spec)
		if why != "" {
			return why, nil
		}
		s.root = append(s.root, d)
	}
	for _, name := range sortedKeys(picks) {
		tracked[name] = true
		if !slices.ContainsFunc(s.root, func(d lockDep) bool { return d.name == name }) {
			d, why := newLockDep(name, "=="+picks[name])
			if why != "" {
				return why, nil
			}
			s.root = append(s.root, d)
		}
	}
	added := map[string]bool{}
	for _, q := range w.added {
		added[q.name] = true
	}
	locked := map[string]Version{}
	for name, b := range w.byName {
		if !w.removed[name] {
			if locked[name], err = ParseVersion(b.version); err != nil || locked[name].IsPrerelease() {
				return name + " is locked at a pre-release, " + b.version, nil
			}
		}
	}
	s.candidates = func(name string, deps []lockDep, bad map[string]bool) ([]Version, string, error) {
		at, isLocked := locked[name]
		if !isLocked && !added[name] {
			return nil, name + " is not locked", nil
		}
		page, err := w.a.page(w.ctx, pageKey{w.index, name})
		if err != nil {
			return nil, "", err
		}
		w.pages[name] = page
		out, unfit, why := pickable(name, page, deps, func(v Version) (bool, bool) { return w.scope.takes(w.requiresPython(name, v)) })
		out = slices.DeleteFunc(out, func(v Version) bool { return bad[v.String()] })
		if why == "" && len(out) == 0 && len(unfit) > 0 {
			// PDM tries them then.
			why = name + " has no version for the project's Pythons"
		}
		if isLocked && !tracked[name] && !bad[at.String()] && allowedBy(deps, at) {
			out = append([]Version{at}, out...)
		}
		return out, why, nil
	}
	s.requires = func(name string, v Version) ([]lockDep, string, error) {
		if at, ok := locked[name]; ok && CompareVersions(at, v) == 0 {
			var out []lockDep
			for _, b := range w.lock.blocks {
				if b.name != name {
					continue
				}
				for _, r := range b.requires {
					dep := normalize(r.name)
					if b.extras && dep == name {
						continue
					}
					d, why := newLockDep(dep, r.spec)
					if why != "" {
						return nil, why, nil
					}
					d.partly = w.scope.partly(r.marker) || w.scope.partly(blockMark(b.text, "marker"))
					out = append(out, d)
				}
			}
			return out, "", nil
		}
		meta, err := w.a.coreMetadata(w.ctx, w.index, w.pages[name], v)
		if err != nil {
			return nil, "", err
		}
		list, ok := w.scope.applying(meta.requires)
		if !ok {
			return nil, name + " has a requirement guget does not read", nil
		}
		out, why := lockDeps(list, w.scope)
		return out, why, nil
	}
	s.less = func(a, b libOpen) bool {
		key := func(o libOpen) []int {
			k := []int{1, 1, 1, 0}
			for _, d := range o.deps {
				if d.from == "" {
					k[0] = 0
				}
				if strings.Contains(d.spec, "==") {
					k[1] = 0
				}
				k[3] -= clauseCount(d.spec)
			}
			if o.cause {
				k[2] = 0
			}
			return k
		}
		if c := slices.Compare(key(a), key(b)); c != 0 {
			return c < 0
		}
		return a.name < b.name
	}
	found, _, why, err := s.solve()
	if err != nil || why != "" {
		return why, err
	}
	if found == nil {
		return "no versions fit together", nil
	}
	if len(found) != len(locked)+len(added) {
		return unlike(found, sortedKeys(locked)), nil
	}
	to := map[string]Version{}
	for name, v := range found {
		at, isLocked := locked[name]
		if isLocked && CompareVersions(at, v) == 0 && refresh[name] == "" {
			continue
		}
		if refresh[name] != "" && v.String() != refresh[name] {
			return "PDM picks " + name + " " + v.String(), nil
		}
		if slices.ContainsFunc(w.lock.blocks, func(b *pdmBlock) bool { return b.extras && b.name == name }) {
			return name + " is locked with extras", nil
		}
		to[name] = v
	}
	w.to, w.settled = to, true
	return "", nil
}

// lockDeps are requirements as a solver weighs them.
func lockDeps(list []requirement, scope *lockScope) (out []lockDep, why string) {
	for _, q := range list {
		d, why := newLockDep(normalize(q.name), q.spec)
		if why != "" {
			return nil, why
		}
		d.partly = scope.partly(q.marker)
		out = append(out, d)
	}
	return out, ""
}

func clauseCount(spec string) int {
	return len(slices.DeleteFunc(strings.Split(spec, ","), func(c string) bool { return strings.TrimSpace(c) == "" }))
}

// pdmDependencies is a block's text once its dependencies are now instead of
// old. ok is false when the block does not list old as guget would, or for a
// marker PDM may write in another form.
func pdmDependencies(text string, old, now []string) (string, bool) {
	const head = "dependencies = [\n"
	start, _, ok := filesSection(text)
	if !ok {
		return text, false
	}
	end := start
	var had []string
	if at := strings.Index(text[:start], "\n"+head); at >= 0 {
		start = at + 1
		end = start + strings.Index(text[start:], "\n]\n") + 3
		had = slices.Collect(strings.Lines(strings.TrimSuffix(text[start+len(head):end], "]\n")))
	}
	marks := map[string]bool{"": true}
	var was, lines []string
	for i, list := range [][]string{old, now} {
		for _, line := range list {
			if extraOnly(line) {
				continue
			}
			q, err := parseRequirement(line)
			q.marker = strings.ReplaceAll(strings.Join(strings.Fields(q.marker), " "), "'", `"`)
			switch {
			case err != nil || q.url != "":
				return text, false
			case i == 0:
				marks[q.marker] = true
				was = append(was, pdmListed(pdmDependency(q)))
			case !marks[q.marker] && !plainMarker.MatchString(q.marker):
				return text, false
			default:
				lines = append(lines, pdmDependency(q))
			}
		}
	}
	if !sameStrings(was, had) {
		return text, false
	}
	section := ""
	if len(lines) > 0 {
		slices.Sort(lines)
		section = head
		for _, line := range lines {
			section += pdmListed(line)
		}
		section += "]\n"
	}
	return text[:start] + section + text[end:], true
}

// blockMark is the marker of a block's own line key, or "".
func blockMark(text, key string) string {
	_, rest, _ := strings.Cut(text, "\n"+key+" = ")
	line, _, _ := strings.Cut(rest, "\n")
	return strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(line, `"`), `"`), `\"`, `"`)
}

// marks are the packages' markers once those in now have those requirements.
func (w *pdmWriter) marks(now map[string][]string) (map[string]string, bool) {
	var edges [2][]needEdge
	added := map[string]bool{}
	for _, q := range w.added {
		added[q.name] = true
	}
	for _, q := range w.project.reqs {
		e := needEdge{child: q.name, marker: q.other, group: q.group, unread: q.other != ""}
		if !added[q.name] {
			edges[0] = append(edges[0], e)
		}
		edges[1] = append(edges[1], e)
	}
	marks := map[string]string{}
	add := func(i int, name string, list []requirement) {
		for _, r := range list {
			m := strings.ReplaceAll(r.marker, "'", `"`)
			edges[i] = append(edges[i], needEdge{child: normalize(r.name), parent: name, marker: m, unread: m != "" && !plainMarker.MatchString(m)})
		}
	}
	for _, b := range w.lock.blocks {
		if w.removed[b.name] {
			continue
		}
		if !b.extras {
			marks[b.name] = blockMark(b.text, "marker")
		}
		add(0, b.key, b.requires)
		if _, moved := now[b.name]; !moved || b.extras {
			add(1, b.key, b.requires)
		}
	}
	for name, requires := range now {
		list, ok := w.scope.applying(requires)
		if !ok {
			return nil, false
		}
		add(1, name, list)
	}
	return lockMarks(edges[0], edges[1], marks)
}

// pdmDependency is q as PDM lists it: the name in its own case, with "-" for
// each run of other characters, and the extras sorted.
func pdmDependency(q requirement) string {
	q.name = pdmNameBreak.ReplaceAllString(q.name, "-")
	q.extras = slices.Sorted(slices.Values(q.extras))
	return pdmRequireLine(q)
}

var pdmNameBreak = regexp.MustCompile(`[^A-Za-z0-9]+`)

// pdmListed is a dependency as a line of a block.
func pdmListed(dep string) string {
	return `    "` + strings.ReplaceAll(dep, `"`, `\"`) + "\",\n"
}

// settle finds the pins pip-compile writes when the old ones conflict with
// the edit: it keeps them all, and while no versions fit, drops those the
// conflict names. fits is false when pip-compile would fail, when the graph
// would lose or gain packages, or when it weighs something guget does not
// read.
func (w *pipWriter) settle(gone map[string]bool, added []string, picks map[string]string) (why string, err error) {
	var root []lockDep
	place := map[string]int{}
	add := func(name, spec string) string {
		d, why := newLockDep(name, spec)
		root = append(root, d)
		return why
	}
	for i, name := range w.after.order {
		place[name] = i + 1
		if why := add(name, w.after.reqs[name]); why != "" {
			return why, nil
		}
	}
	for _, name := range sortedKeys(picks) {
		if why := add(name, "=="+picks[name]); why != "" {
			return why, nil
		}
	}
	pinned := map[string]Version{}
	drop := map[string]bool{}
	n := len(added)
	for _, e := range w.c.entries {
		if gone[e.name] {
			continue
		}
		n++
		v, err := ParseVersion(e.version)
		if err != nil || v.IsPrerelease() {
			return e.name + " is locked at a pre-release, " + e.version, nil
		}
		pinned[e.name] = v
		drop[e.name] = picks[e.name] != "" || !poetryAllows(nonEmpty(w.after.reqs[e.name]), v)
	}
	s := &libSolver{candidates: func(name string, deps []lockDep, bad map[string]bool) ([]Version, string, error) {
		if _, ok := pinned[name]; !ok && !slices.Contains(added, name) {
			return nil, name + " is not locked", nil
		}
		page, err := w.a.page(w.ctx, pageKey{w.index, name})
		if err != nil {
			return nil, "", err
		}
		w.pages[name] = page
		if v, ok := pinned[name]; ok && !drop[name] {
			if bad[v.String()] || !allowedBy(deps, v) {
				return nil, "", nil
			}
			return []Version{v}, "", nil
		}
		out, _, why := pickable(name, page, deps, func(v Version) (bool, bool) { return w.runs(page, v), true })
		return slices.DeleteFunc(out, func(v Version) bool { return bad[v.String()] }), why, nil
	}}
	s.requires = func(name string, v Version) ([]lockDep, string, error) {
		list, why, err := w.requiresAt(name, v)
		out, odd := lockDeps(list, nil)
		if why == "" {
			why = odd
		}
		if slices.ContainsFunc(w.pages[name].files, func(f distFile) bool {
			return f.version == v.String() && strings.TrimSpace(f.requiresPython) != ""
		}) {
			out = append(out, needPython)
		}
		return out, why, err
	}
	s.less = func(a, b libOpen) bool {
		key := func(o libOpen) []int {
			k := []int{1, 1, 1 << 30, 1}
			if place[o.name] > 0 {
				k[2] = place[o.name]
			}
			for _, d := range o.deps {
				if exactSpec(d.spec) {
					k[0] = 0
				}
				if cappedSpec(d.spec) && !exactSpec(d.spec) {
					k[1] = 0
				}
				if clauseCount(d.spec) > 0 {
					k[3] = 0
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
			return why, err
		}
		if found != nil {
			if len(found) != n {
				return unlike(found, sortedKeys(pinned)), nil
			}
			w.settled, w.asked = found, map[string]string{}
			for name, v := range found {
				w.asked[name] = s.asked[[2]string{name, v.String()}]
			}
			return "", nil
		}
		for _, name := range conflict {
			if _, ok := pinned[name]; !ok || drop[name] {
				return "no versions fit with the old pins", nil // pip-compile fails
			}
			drop[name] = true
		}
	}
	return "no versions fit with the old pins", nil
}

// runs reports whether pip takes v of page on the header's Python.
func (w *pipWriter) runs(page *projectPage, v Version) bool {
	return slices.ContainsFunc(page.files, func(f distFile) bool {
		return f.version == v.String() && (strings.TrimSpace(f.requiresPython) == "" || pipPythonFits(f.requiresPython, w.python))
	})
}

// requiresAt is what name at v requires on the header's Python. A marker
// about more than that, or an extra, holds when the file says the same
// requirement of the pinned version did. why is set when nothing says so.
func (w *pipWriter) requiresAt(name string, v Version) (out []requirement, why string, err error) {
	page, err := w.a.page(w.ctx, pageKey{w.index, name})
	if err != nil {
		return nil, "", err
	}
	meta, err := w.a.coreMetadata(w.ctx, w.index, page, v)
	if err != nil {
		return nil, "", err
	}
	odd := name + " " + v.String() + " has a requirement guget does not read"
	read := func(requires []string) (list []requirement, ok bool) {
		for _, line := range requires {
			q, err := parseRequirement(line)
			if err != nil || q.url != "" {
				return nil, false
			}
			e := w.byName[name]
			if t := (environment{python: &w.python, exact: true}).holds(q.marker); t == no || extraOnly(line) && (e == nil || e.extras == "") {
				continue
			} else if t == yes {
				q.marker = ""
			}
			list = append(list, q)
		}
		return list, true
	}
	list, ok := read(meta.requires)
	if !ok {
		return nil, odd, nil
	}
	var had []requirement
	for _, q := range list {
		if q.marker == "" {
			out = append(out, q)
			continue
		}
		odd := name + " requires " + q.name + " under a marker"
		e := w.byName[name]
		if e == nil {
			return nil, odd, nil
		}
		if had == nil {
			at, _ := ParseVersion(e.version)
			old, err := w.a.coreMetadata(w.ctx, w.index, page, at)
			if err != nil {
				return nil, "", err
			}
			if had, ok = read(old.requires); !ok {
				return nil, odd, nil
			}
		}
		// The file tells one requirement on a package apart, not two.
		same := func(o requirement) bool { return normalize(o.name) == normalize(q.name) }
		i := slices.IndexFunc(had, same)
		if i < 0 || pdmRequireLine(requirement{marker: had[i].marker}) != pdmRequireLine(requirement{marker: q.marker}) || slices.ContainsFunc(had[i+1:], same) {
			return nil, odd, nil
		}
		if dep := w.byName[normalize(q.name)]; dep != nil && hasString(dep.via, name) {
			out = append(out, q)
		}
	}
	return out, "", nil
}
