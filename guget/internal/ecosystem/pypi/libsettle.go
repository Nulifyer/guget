package pypi

import (
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// settle finds the versions pdm.lock ends with when its old entries
// conflict with the edit, as PDM's reuse strategy does: each locked version
// stays while something it does not rule out allows it. fits is false when
// no versions do, when the graph would lose or gain packages, or when PDM
// weighs something guget does not read.
func (w *pdmWriter) settle(moves []ecosystem.LockMove) (fits bool, err error) {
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
		d, ok := newLockDep(q.name, spec)
		if !ok {
			return false, nil
		}
		s.root = append(s.root, d)
	}
	for _, name := range sortedKeys(picks) {
		tracked[name] = true
		if !slices.ContainsFunc(s.root, func(d lockDep) bool { return d.name == name }) {
			d, ok := newLockDep(name, "=="+picks[name])
			if !ok {
				return false, nil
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
			if locked[name], err = ParseVersion(b.version); err != nil {
				return false, nil
			}
		}
	}
	s.candidates = func(name string) ([]Version, string, error) {
		at, isLocked := locked[name]
		if !isLocked && !added[name] {
			return nil, name + " is not in pdm.lock", nil
		}
		page, err := w.a.page(w.ctx, pageKey{w.index, name})
		if err != nil {
			return nil, "", err
		}
		w.pages[name] = page
		var out []Version
		if isLocked && !tracked[name] {
			out = append(out, at)
		}
		return append(out, newestFirst(page)...), "", nil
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
					d, ok := newLockDep(dep, r.spec)
					if !ok {
						return nil, name + " has a requirement guget does not read", nil
					}
					out = append(out, d)
				}
			}
			return out, "", nil
		}
		meta, err := w.a.coreMetadata(w.ctx, w.index, w.pages[name], v)
		if err != nil {
			return nil, "", err
		}
		out, why := plainDeps(name, meta.requires)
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
	if err != nil || why != "" || len(found) != len(locked)+len(added) {
		return false, err
	}
	to := map[string]Version{}
	for name, v := range found {
		at, isLocked := locked[name]
		if isLocked && CompareVersions(at, v) == 0 && refresh[name] == "" {
			continue
		}
		if refresh[name] != "" && v.String() != refresh[name] {
			return false, nil
		}
		if slices.ContainsFunc(w.lock.blocks, func(b *pdmBlock) bool { return b.extras && b.name == name }) {
			return false, nil
		}
		to[name] = v
	}
	w.to, w.settled = to, true
	return true, nil
}

// newestFirst are page's versions as the tools try them: no pre-release,
// none yanked.
func newestFirst(page *projectPage) []Version {
	var out []Version
	for _, v := range slices.Backward(page.versions) {
		if _, yanked := page.yanked[v.String()]; !yanked && !v.IsPrerelease() {
			out = append(out, v)
		}
	}
	return out
}

// plainDeps are the requirements in requires that no extra brings in.
func plainDeps(name string, requires []string) ([]lockDep, string) {
	var out []lockDep
	for _, line := range pdmPlainRequires(requires) {
		q, err := parseRequirement(line)
		d, ok := newLockDep(normalize(q.name), q.spec)
		if err != nil || q.url != "" || !ok {
			return nil, name + " has a requirement guget does not read"
		}
		out = append(out, d)
	}
	return out, ""
}

func clauseCount(spec string) int {
	return len(slices.DeleteFunc(strings.Split(spec, ","), func(c string) bool { return strings.TrimSpace(c) == "" }))
}

// pdmRespec is a block's text once the version ranges of its dependencies
// are now's instead of old's. ok is false when more than the ranges differ,
// or a line is not as PDM writes it.
func pdmRespec(text string, old, now []string) (string, bool) {
	pairs, ok := respecs(pdmPlainRequires(old), pdmPlainRequires(now))
	const head = "\ndependencies = [\n"
	start := strings.Index(text, head)
	if !ok || start < 0 {
		return text, false
	}
	start += len(head)
	end := start + strings.Index(text[start:], "]\n")
	lines := strings.SplitAfter(strings.TrimSuffix(text[start:end], "\n"), "\n")
	for i := range lines {
		lines[i] = strings.TrimSuffix(lines[i], "\n")
	}
	for _, p := range pairs {
		at := slices.Index(lines, pdmDependency(p[0]))
		if at < 0 {
			return text, false
		}
		lines[at] = pdmDependency(p[1])
	}
	slices.Sort(lines)
	return text[:start] + strings.Join(lines, "\n") + "\n" + text[end:], true
}

// pdmDependency is q as a line of a block's dependencies.
func pdmDependency(q requirement) string {
	return `    "` + strings.ReplaceAll(pdmRequireLine(q), `"`, `\"`) + `",`
}

// newDependencies is the dependencies of the new package q. ok is false
// unless each package it requires is locked already for q's group,
// everywhere.
func (w *pdmWriter) newDependencies(q poetryReq, requires []string) (string, bool) {
	var lines []string
	for _, line := range pdmPlainRequires(requires) {
		r, err := parseRequirement(line)
		if err != nil || r.url != "" || r.marker != "" || len(r.extras) > 0 {
			return "", false
		}
		b := w.byName[normalize(r.name)]
		if b == nil || w.removed[b.name] || !slices.ContainsFunc(b.groups, func(g string) bool { return normalize(g) == normalize(q.group) }) || strings.Contains(b.text, "\nmarker = ") {
			return "", false
		}
		lines = append(lines, pdmDependency(r)+"\n")
	}
	slices.Sort(lines)
	return "dependencies = [\n" + strings.Join(lines, "") + "]\n", true
}

// settle finds the pins pip-compile writes when the old ones conflict with
// the edit: it keeps them all, and while no versions fit, drops those the
// conflict names. fits is false when pip-compile would fail, when the graph
// would lose or gain packages, or when it weighs something guget does not
// read.
func (w *pipWriter) settle(gone map[string]bool, added []string, picks map[string]string) (fits bool, err error) {
	var root []lockDep
	place := map[string]int{}
	add := func(name, spec string) bool {
		d, ok := newLockDep(name, spec)
		root = append(root, d)
		return ok
	}
	for i, name := range w.after.order {
		place[name] = i + 1
		if !add(name, w.after.reqs[name]) {
			return false, nil
		}
	}
	for _, name := range sortedKeys(picks) {
		if !add(name, "=="+picks[name]) {
			return false, nil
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
		if err != nil {
			return false, nil
		}
		pinned[e.name] = v
		drop[e.name] = picks[e.name] != "" || !poetryAllows(nonEmpty(w.after.reqs[e.name]), v)
	}
	s := &libSolver{candidates: func(name string) ([]Version, string, error) {
		if _, ok := pinned[name]; !ok && !slices.Contains(added, name) {
			return nil, name + " is not pinned", nil
		}
		page, err := w.a.page(w.ctx, pageKey{w.index, name})
		if err != nil {
			return nil, "", err
		}
		w.pages[name] = page
		if v, ok := pinned[name]; ok && !drop[name] {
			return []Version{v}, "", nil
		}
		return newestFirst(page), "", nil
	}}
	s.requires = func(name string, v Version) ([]lockDep, string, error) {
		return w.requiresAt(name, v, pinned)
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
	for range 10 {
		s.root, s.saved, s.safe = root, nil, false
		found, conflict, why, err := s.solve()
		if err != nil || why != "" {
			return false, err
		}
		if found != nil {
			w.settled = found
			return w.connected(found, n), nil
		}
		for _, name := range conflict {
			if _, ok := pinned[name]; !ok || drop[name] {
				return false, nil // pip-compile fails
			}
			drop[name] = true
		}
	}
	return false, nil
}

// connected reports whether found holds the n packages the file will, and
// clears settled when it does not.
func (w *pipWriter) connected(found map[string]Version, n int) bool {
	if len(found) != n {
		w.settled = nil
		return false
	}
	return true
}

// requiresAt is what name at v requires on the header's Python. A
// requirement with a marker or an extra applies when the file says the
// pinned version's did. why is set for one the pinned version does not
// have.
func (w *pipWriter) requiresAt(name string, v Version, pinned map[string]Version) ([]lockDep, string, error) {
	page, err := w.a.page(w.ctx, pageKey{w.index, name})
	if err != nil {
		return nil, "", err
	}
	meta, err := w.a.coreMetadata(w.ctx, w.index, page, v)
	if err != nil {
		return nil, "", err
	}
	odd := name + " " + v.String() + " requires other packages"
	at, isPinned := pinned[name]
	if !isPinned {
		out, why := plainDeps(name, meta.requires)
		if slices.ContainsFunc(pdmPlainRequires(meta.requires), func(r string) bool { return strings.ContainsAny(r, ";[") }) {
			why = odd
		}
		return out, why, nil
	}
	had, err := w.a.coreMetadata(w.ctx, w.index, page, at)
	if err != nil {
		return nil, "", err
	}
	lines := [2][]string{pdmPlainRequires(had.requires), pdmPlainRequires(meta.requires)}
	if w.byName[name].extras != "" {
		lines = [2][]string{had.requires, meta.requires}
	}
	pairs, ok := respecs(lines[0], lines[1])
	if !ok {
		return nil, odd, nil
	}
	var out []lockDep
	for _, p := range pairs {
		dep := normalize(p[1].name)
		if e := w.byName[dep]; e == nil || !hasString(e.via, name) {
			if p[1].marker == "" {
				return nil, odd, nil
			}
			continue // its marker does not hold
		}
		if strings.Count(strings.Join(lines[1], "\n")+"\n", p[1].name) > 1 && p[1].marker != "" {
			return nil, odd, nil
		}
		d, ok := newLockDep(dep, p[1].spec)
		if !ok {
			return nil, odd, nil
		}
		out = append(out, d)
	}
	return out, "", nil
}
