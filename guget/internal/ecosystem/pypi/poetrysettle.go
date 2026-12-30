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
func (w *poetryWriter) settle(moves []ecosystem.LockMove) (fits bool, err error) {
	latest := map[string]bool{}
	refresh := map[string]string{}
	for _, m := range moves {
		if m.Refresh {
			latest[normalize(m.Name)], refresh[normalize(m.Name)] = true, m.Version
		}
	}
	s := &pubSolver{}
	for _, q := range w.project.reqs {
		d, ok := newLockDep(q.name, q.spec)
		if !ok {
			return false, nil
		}
		s.root = append(s.root, d)
	}
	picks := lockPicks(moves)
	if w.lock.v1 && (w.lock.minor < 3 || w.lock.minor < 5 && len(picks) > 0) {
		return false, nil // these search in another order, or poetry add moves more
	}
	for _, name := range sortedKeys(picks) {
		latest[name] = true
		d, ok := newLockDep(name, "=="+picks[name])
		if !ok {
			return false, nil
		}
		s.root = append(s.root, d)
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
	allowed := func(name string, deps []lockDep) ([]Version, string, error) {
		page := w.pages[name]
		if page == nil {
			return nil, name + " is not in poetry.lock", nil
		}
		var out []Version
		for _, v := range slices.Backward(page.versions) {
			if _, yanked := page.yanked[v.String()]; !yanked && !v.IsPrerelease() && allowedBy(deps, v) {
				out = append(out, v)
			} else if yanked && w.lock.files != nil {
				return nil, "Poetry 1.1 takes yanked versions", nil
			}
		}
		return out, "", nil
	}
	s.pick = func(name string, deps []lockDep, tried map[string]bool) (Version, bool, string, error) {
		if v, ok := locked(name); ok && !latest[name] && !tried[v.String()] && allowedBy(deps, v) {
			return v, true, "", nil
		}
		vs, why, err := allowed(name, deps)
		for _, v := range vs {
			if !tried[v.String()] {
				return v, true, "", nil
			}
		}
		return Version{}, false, why, err
	}
	s.requires = func(name string, v Version, _ []string) ([]lockDep, string, error) {
		var out []lockDep
		add := func(dep, spec string) bool {
			d, ok := newLockDep(dep, spec)
			out = append(out, d)
			return ok
		}
		odd := name + " has a requirement guget does not weigh as Poetry does"
		if at, ok := locked(name); ok && CompareVersions(at, v) == 0 {
			b := w.byName[name]
			for _, dep := range sortedKeys(b.requires) {
				if specs := b.requires[dep]; len(specs) != 1 || !add(dep, specs[0]) || w.lock.v1 && strings.Contains(b.text, "markers = ") {
					return nil, odd, nil
				}
			}
			return out, "", nil
		}
		meta, err := w.a.coreMetadata(w.ctx, w.indexOf(name), w.pages[name], v)
		if err != nil {
			return nil, "", err
		}
		seen := map[string]bool{}
		for _, line := range pdmPlainRequires(meta.requires) {
			q, err := parseRequirement(line)
			dep := normalize(q.name)
			if err != nil || q.url != "" || seen[dep] || !add(dep, q.spec) || w.lock.v1 && q.marker != "" {
				return nil, odd, nil
			}
			seen[dep] = true
		}
		return out, "", nil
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
				vs, why, err := allowed(name, deps[name])
				if err != nil || why != "" {
					return "", why, err
				}
				if n = len(vs); n > 0 {
					v = vs[0]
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
				list, why, err := s.requires(name, v, nil)
				if err != nil || why != "" {
					return "", why, err
				}
				if len(list) > 0 {
					key[2] = 0
				}
				for _, d := range list {
					if cappedSpec(d.spec) {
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
	if err != nil || why != "" || found == nil {
		return false, err
	}
	to := map[string]Version{}
	n := 0
	for name, b := range w.byName {
		if w.removed[name] {
			continue
		}
		n++
		v, in := found[name]
		if !in || refresh[name] != "" && v.String() != refresh[name] {
			return false, nil
		}
		if at, _ := ParseVersion(b.version); CompareVersions(at, v) != 0 {
			to[name] = v
			if w.optional(name) {
				return false, nil
			}
		}
	}
	for _, q := range w.added {
		to[q.name] = found[q.name]
	}
	if len(found) != n+len(w.added) {
		return false, nil
	}
	w.to, w.settled = to, true
	return true, nil
}

// optional reports whether a locked package requires name only for an
// extra, which the lock does not say is in use.
func (w *poetryWriter) optional(name string) bool {
	return slices.ContainsFunc(w.lock.blocks, func(b *poetryBlock) bool {
		return !w.removed[b.name] && b.requires[name] != nil && strings.Contains(b.text, "optional = true}")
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

// respec is a block's text once the version ranges in its
// [package.dependencies] are now's instead of old's. ok is false when more
// than the ranges differ, or a line is not as Poetry writes it.
func (l *poetryLockFile) respec(text string, old, now []string) (string, bool) {
	pairs, ok := respecs(pdmPlainRequires(old), pdmPlainRequires(now))
	if !ok {
		return text, false
	}
	const head = "\n[package.dependencies]\n"
	start := strings.Index(text, head)
	if start < 0 {
		return text, false
	}
	start += len(head)
	end := start + strings.Index(text[start:]+"\n\n", "\n\n")
	section := "\n" + text[start:end]
	for _, p := range pairs {
		from, okFrom := l.dependencyRange(p[0].spec)
		to, okTo := l.dependencyRange(p[1].spec)
		if okFrom && okTo && from == to {
			continue
		}
		for _, open := range []string{"\n" + p[0].name + " = ", "\n" + p[0].name + " = {version = "} {
			if line := open + tomlString(from); okFrom && okTo && strings.Count(section, line) == 1 {
				section, from = strings.Replace(section, line, open+tomlString(to), 1), to
				break
			}
		}
		if from != to {
			return text, false
		}
	}
	return text[:start] + section[1:] + text[end:], true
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

// newDependencies is the [package.dependencies] of the new package q. ok is
// false unless each package it requires is locked already for q's group,
// everywhere.
func (w *poetryWriter) newDependencies(q poetryReq, requires []string) (string, bool) {
	var names []string
	lines := map[string]string{}
	for _, line := range requires {
		r, err := parseRequirement(line)
		dep := normalize(r.name)
		b := w.byName[dep]
		if err != nil || r.url != "" || r.marker != "" || len(r.extras) > 0 || b == nil || w.removed[dep] || lines[dep] != "" {
			return "", false
		}
		spec, ok := w.lock.dependencyRange(r.spec)
		if !ok || strings.Contains(b.text, "\nmarkers = ") || strings.Contains(b.text, "\noptional = true\n") || !w.inGroup(b, q.group) || strings.Contains(r.name, ".") {
			return "", false
		}
		names = append(names, dep)
		lines[dep] = r.name + " = " + tomlString(spec) + "\n"
	}
	slices.Sort(names)
	out := "\n[package.dependencies]\n"
	for _, n := range names {
		out += lines[n]
	}
	return out, true
}

// inGroup reports whether b is locked for group. Poetry 1
// records no groups from 1.5 on, and before only whether the main one needs
// a package.
func (w *poetryWriter) inGroup(b *poetryBlock, group string) bool {
	if w.lock.v1 {
		return w.lock.minor >= 5 || strings.Contains(b.text, "\ncategory = \"main\"\n") || group != "main"
	}
	for line := range strings.Lines(b.text) {
		if list, ok := strings.CutPrefix(line, "groups = ["); ok {
			return strings.Contains(list, tomlString(group))
		}
	}
	return false
}
