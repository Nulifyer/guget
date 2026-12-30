package pypi

import (
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// settle finds the versions poetry.lock ends with when its old entries
// conflict with the edit, as Poetry's version solver does: each locked
// version stays while something it does not rule out allows it. fits is
// false when no versions do, when the graph would lose or gain packages,
// or when Poetry weighs something guget does not read.
func (w *poetryWriter) settle(moves []ecosystem.LockMove) (why string, err error) {
	latest := map[string]bool{}
	refresh := map[string]string{}
	for _, m := range moves {
		if m.Refresh {
			latest[normalize(m.Name)], refresh[normalize(m.Name)] = true, m.Version
		}
	}
	s := &pubSolver{}
	for _, q := range w.project.reqs {
		d, why := newLockDep(q.name, q.spec)
		if why != "" {
			return why, nil
		}
		s.root = append(s.root, d)
	}
	picks := lockPicks(moves)
	if w.lock.v1 && (w.lock.minor < 3 || w.lock.minor < 5 && len(picks) > 0) {
		return "guget does not search as this version of Poetry does", nil // these search in another order, or poetry add moves more
	}
	for _, name := range sortedKeys(picks) {
		latest[name] = true
		d, why := newLockDep(name, "=="+picks[name])
		if why != "" {
			return why, nil
		}
		s.root = append(s.root, d)
	}
	for _, b := range w.lock.blocks {
		if v, err := ParseVersion(b.version); err != nil || v.IsPrerelease() {
			return b.name + " is locked at a pre-release, " + b.version, nil
		}
	}
	slices.SortStableFunc(s.root, func(a, b lockDep) int { return strings.Compare(a.name, b.name) })
	locked := func(name string) (Version, bool) {
		b := w.byName[name]
		if b == nil {
			return Version{}, false
		}
		v, err := ParseVersion(b.version)
		return v, err == nil
	}
	allowed := func(name string, deps []lockDep) (out, unfit []Version, why string) {
		page := w.pages[name]
		if page == nil {
			return nil, nil, name + " is not locked"
		}
		if len(page.yanked) > 0 && w.lock.files != nil {
			return nil, nil, "Poetry 1.1 takes yanked versions"
		}
		return pickable(name, page, deps, func(v Version) (bool, bool) { return w.scope.takes(w.requiresPython(name, v)) })
	}
	s.pick = func(name string, deps []lockDep, tried map[string]bool) (Version, bool, string, error) {
		if v, ok := locked(name); ok && !latest[name] && !tried[v.String()] && allowedBy(deps, v) {
			return v, true, "", nil
		}
		vs, _, why := allowed(name, deps)
		for _, v := range vs {
			if !tried[v.String()] {
				return v, true, "", nil
			}
		}
		return Version{}, false, why, nil
	}
	s.requires = func(name string, v Version, _ []string) ([]lockDep, string, error) {
		var out []lockDep
		add := func(dep, spec string) string {
			d, why := newLockDep(dep, spec)
			out = append(out, d)
			return why
		}
		if at, ok := locked(name); ok && CompareVersions(at, v) == 0 {
			b := w.byName[name]
			for _, dep := range sortedKeys(b.requires) {
				specs := b.requires[dep]
				if len(specs) != 1 {
					return nil, name + " requires " + dep + " twice, for different Pythons", nil
				} else if w.lock.v1 && strings.Contains(b.text, "markers = ") {
					return nil, name + " requires a package under a marker", nil
				} else if why := add(dep, specs[0]); why != "" {
					return nil, why, nil
				}
				out[len(out)-1].partly = w.scope.partly(b.markers[dep]) || w.scope.partly(blockMark(b.text, "markers"))
			}
			return out, "", nil
		}
		meta, err := w.a.coreMetadata(w.ctx, w.indexOf(name), w.pages[name], v)
		if err != nil {
			return nil, "", err
		}
		seen := map[string]bool{}
		list, ok := w.scope.applying(meta.requires)
		if !ok {
			return nil, name + " has a requirement guget does not weigh as Poetry does", nil
		}
		for _, q := range list {
			dep := normalize(q.name)
			if seen[dep] {
				return nil, name + " requires " + dep + " twice, for different Pythons", nil
			} else if w.lock.v1 && q.marker != "" {
				return nil, name + " requires a package under a marker", nil
			} else if why := add(dep, q.spec); why != "" {
				return nil, why, nil
			}
			out[len(out)-1].partly = w.scope.partly(q.marker)
			seen[dep] = true
		}
		return out, "", nil
	}
	// weighed are the ranges Poetry ranks name at v by: a new version's
	// count for Pythons the project does not support too.
	weighed := func(name string, v Version) (specs []string, err error) {
		if at, ok := locked(name); ok && CompareVersions(at, v) == 0 {
			for _, alt := range w.byName[name].requires {
				specs = append(specs, alt...)
			}
			return specs, nil
		}
		meta, err := w.a.coreMetadata(w.ctx, w.indexOf(name), w.pages[name], v)
		if err != nil {
			return nil, err
		}
		for _, r := range meta.requires {
			if q, err := parseRequirement(r); err == nil && !extraOnly(r) {
				specs = append(specs, q.spec)
			}
		}
		return specs, nil
	}
	s.next = func(open []string, deps map[string][]lockDep) (string, string, error) {
		best, bestKey := "", []int(nil)
		for _, name := range open {
			key := []int{4, 0, 1, 0}
			v, ok := locked(name)
			n := 1
			if ok && !latest[name] && allowedBy(deps[name], v) {
				key[0] = 3
			} else {
				vs, unfit, why := allowed(name, deps[name])
				if why != "" {
					return "", why, nil
				}
				vs = append(vs, unfit...)
				if n = len(vs); n > 0 {
					v = slices.MaxFunc(vs, CompareVersions)
				}
				if n < 2 {
					key[0] = 1
				} else if latest[name] {
					key[0] = 2
				}
			}
			key[3] = -n
			if w.lock.v1 { // Poetry 1 weighs no requirements, and before 1.6 takes the fewest versions first
				if w.lock.minor < 6 {
					key[3] = n
				}
			} else if n > 0 {
				specs, err := weighed(name, v)
				if err != nil {
					return "", "", err
				}
				if len(specs) > 0 {
					key[2] = 0
				}
				for _, spec := range specs {
					if cappedSpec(spec) {
						key[1]--
					}
				}
			}
			if best == "" || slices.Compare(key, bestKey) < 0 {
				best, bestKey = name, key
			}
		}
		return best, "", nil
	}
	found, why, err := s.solve()
	if err != nil || why != "" {
		return why, err
	}
	if found == nil {
		return "no versions fit together", nil
	}
	to := map[string]Version{}
	for _, name := range sortedKeys(w.byName) {
		if w.removed[name] {
			continue
		}
		b := w.byName[name]
		v, in := found[name]
		if !in && w.optional(name, "optional = true") {
			return name + " is there for an extra", nil
		} else if !in {
			return name + " is no longer required", nil
		} else if refresh[name] != "" && v.String() != refresh[name] {
			return "Poetry picks " + name + " " + v.String(), nil
		}
		if at, _ := ParseVersion(b.version); CompareVersions(at, v) != 0 {
			to[name] = v
			if w.optional(name, "optional = true}") {
				return name + " is there for an extra", nil
			}
		}
	}
	for _, q := range w.added {
		to[q.name] = found[q.name]
	}
	w.to, w.settled = to, true
	return "", nil
}

// optional reports whether a locked package requires name only for an
// extra, as mark says. A line that ends there does not say which extra.
func (w *poetryWriter) optional(name, mark string) bool {
	return slices.ContainsFunc(w.lock.blocks, func(b *poetryBlock) bool {
		return !w.removed[b.name] && b.requires[name] != nil && strings.Contains(b.text, mark)
	})
}

// indexOf is the index name comes from.
func (w *poetryWriter) indexOf(name string) string {
	if b := w.byName[name]; b != nil {
		return b.index
	}
	index, _, _ := w.newSource()
	return index
}

// cappedSpec reports whether spec sets an upper bound.
func cappedSpec(spec string) bool {
	c, err := parseConstraint(spec)
	return err == nil && len(c.alts) > 0 && slices.ContainsFunc(c.alts[len(c.alts)-1], func(cl clause) bool {
		return !cl.any && cl.op != ">=" && cl.op != ">" && cl.op != "!="
	})
}

// dependencies is a block's text once its [package.dependencies] are now
// instead of old. ok is false when the block does not list old as guget
// would, or for a line Poetry may write in another form.
func (w *poetryWriter) dependencies(text string, old, now []string) (string, bool) {
	was, okWas := w.scope.applying(old)
	is, okIs := w.scope.applying(now)
	if !okWas || !okIs {
		return text, false
	}
	const head = "\n[package.dependencies]\n"
	start := strings.Index(text, head)
	end := start
	lines := map[string]string{}
	if start >= 0 {
		end = start + len(head)
		end += strings.Index(text[end:]+"\n\n", "\n\n") + 1
		for line := range strings.Lines(text[start+len(head) : end]) {
			name, _, _ := strings.Cut(line, " = ")
			lines[name] = line
		}
	} else {
		for _, next := range []string{"\n[package.extras]\n", "\n[package.source]\n"} {
			if start < 0 {
				start = strings.Index(text, next)
			}
		}
		if start < 0 {
			start = blockEnd(text)
		}
		end = start
	}
	if len(lines) != len(was) {
		return text, false
	}
	bare := func(q requirement) string { q.spec = ""; return pdmRequireLine(q) }
	prior := map[string]requirement{}
	for _, q := range was {
		if lines[tomlKey(q.name)] == "" {
			return text, false
		}
		prior[bare(q)] = q
	}
	out := map[string]string{}
	for _, q := range is {
		p, same := prior[bare(q)]
		key := tomlKey(q.name)
		line := lines[key]
		if out[key] != "" {
			return text, false
		}
		if !same || p.spec != q.spec {
			from, okFrom := w.lock.dependencyRange(p.spec)
			to, okTo := w.lock.dependencyRange(q.spec)
			switch {
			case !okTo:
				return text, false
			case same && okFrom && strings.Count(line, tomlString(from)) == 1:
				line = strings.Replace(line, tomlString(from), tomlString(to), 1)
			case len(q.extras) > 0:
				return text, false
			case q.marker == "":
				line = key + " = " + tomlString(to) + "\n"
			case plainMarker.MatchString(q.marker):
				line = key + " = {version = " + tomlString(to) + ", markers = " + markerTOML(q.marker) + "}\n"
			default:
				return text, false
			}
		}
		out[key] = line
	}
	section := ""
	if len(out) > 0 {
		names := sortedKeys(out)
		slices.SortStableFunc(names, func(a, b string) int {
			return strings.Compare(normalize(strings.Trim(a, `"`)), normalize(strings.Trim(b, `"`)))
		})
		section = head
		for _, name := range names {
			section += out[name]
		}
	}
	return text[:start] + section + text[end:], true
}

// marks are the packages' markers once those in now have those requirements.
func (w *poetryWriter) marks(now map[string][]string) (map[string]string, bool) {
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
	edge := func(child, parent, marker string) needEdge {
		if w.scope.holds(marker) == yes {
			marker = ""
		}
		return needEdge{child: normalize(child), parent: parent, marker: marker,
			unread: marker != "" && (!plainMarker.MatchString(marker) || strings.Contains(marker, "python") || strings.HasPrefix(marker, "extra"))}
	}
	marks := map[string]string{}
	for _, b := range w.lock.blocks {
		if w.removed[b.name] {
			continue
		}
		marks[b.name] = blockMark(b.text, "markers")
		_, moved := now[b.name]
		for dep := range b.requires {
			e := edge(dep, b.name, b.markers[dep])
			edges[0] = append(edges[0], e)
			if !moved {
				edges[1] = append(edges[1], e)
			}
		}
	}
	for name, requires := range now {
		list, ok := w.scope.applying(requires)
		if !ok {
			return nil, false
		}
		for _, q := range list {
			edges[1] = append(edges[1], edge(q.name, name, q.marker))
		}
	}
	return lockMarks(edges[0], edges[1], marks)
}

// dependencyRange is spec as a dependency has it: "*" for any version, and
// one version alone. ok is false for "!=" before Poetry 2.5, which wrote the
// ranges around it.
func (l *poetryLockFile) dependencyRange(spec string) (string, bool) {
	if strings.TrimSpace(spec) == "" {
		return "*", true
	}
	out, ok := l.spec(spec)
	return strings.TrimPrefix(out, "=="), ok && (l.at(5) || !strings.Contains(out, "!="))
}
