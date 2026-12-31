package pypi

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// pdmReq is a requirement as PDM weighs it.
type pdmReq struct {
	name    string // in its own case, with "-" for other characters
	extras  []string
	clauses []string
	c       constraint
	marker  *pdmMarker // nil for none
	python  *pdmSpec   // the Pythons it is for
	groups  []string
	// exact is set for one version, and pre for a specifier that names a
	// pre-release.
	exact, pre bool
	// pick is set for a version the user picked of a package the project
	// does not require itself.
	pick bool
}

// id is what PDM knows a package by: its name and the extras asked for.
func (q *pdmReq) id() string { return withExtras(normalize(q.name), q.extras) }

// line is q as PDM lists it.
func (q *pdmReq) line() string {
	s := q.name
	if len(q.extras) > 0 {
		s += "[" + strings.Join(slices.Sorted(slices.Values(q.extras)), ",") + "]"
	}
	s += strings.Join(q.clauses, ",")
	if q.marker != nil {
		s += "; " + q.marker.String()
	}
	return s
}

// before is how PDM orders the requirements on a package: it looks for
// versions under the first.
func (q *pdmReq) before(o *pdmReq) int {
	key := func(q *pdmReq) []int { return []int{notInt(q.exact), notInt(q.pre), -len(q.clauses)} }
	return slices.Compare(key(q), key(o))
}

func notInt(b bool) int {
	if b {
		return 0
	}
	return 1
}

func firstPDM(list []*pdmReq) *pdmReq { return slices.MinFunc(list, (*pdmReq).before) }

// pdmEntry is a [[package]] of pdm.lock.
type pdmEntry struct {
	name, version    string
	extras           []string
	python, summary  string
	groups           []string
	marker           string
	requires         []string
	files            string
	parsed           Version
	unread, pythonOf bool
}

// text is e as PDM writes it.
func (e *pdmEntry) text() (string, bool) {
	summary, ok := tomlText(e.summary)
	if !ok || !plainTOML(e.python) || !plainTOML(strings.Join(e.extras, "")+strings.Join(e.groups, "")) {
		return "", false
	}
	list := func(items []string) string {
		quoted := make([]string, len(items))
		for i, s := range items {
			quoted[i] = tomlString(s)
		}
		return "[" + strings.Join(quoted, ", ") + "]"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[[package]]\nname = %s\nversion = %s\n", tomlString(e.name), tomlString(e.version))
	if len(e.extras) > 0 {
		fmt.Fprintf(&b, "extras = %s\n", list(slices.Sorted(slices.Values(e.extras))))
	}
	if e.python != "" {
		fmt.Fprintf(&b, "requires_python = %s\n", tomlString(e.python))
	}
	fmt.Fprintf(&b, "summary = %s\ngroups = %s\n", summary, list(e.groups))
	if e.marker != "" {
		fmt.Fprintf(&b, "marker = %s\n", tomlString(strings.ReplaceAll(e.marker, `"`, `\"`)))
	}
	if len(e.requires) > 0 {
		b.WriteString("dependencies = [\n")
		for _, line := range slices.Sorted(slices.Values(e.requires)) {
			b.WriteString(pdmListed(line))
		}
		b.WriteString("]\n")
	}
	b.WriteString(e.files)
	return b.String(), true
}

// pdmVersion is a version PDM can lock for the project's Pythons.
type pdmVersion struct {
	Version
	requires string
	python   *pdmSpec
	yanked   bool // every file is
}

// pdmRelock is PDM's full resolution, with the old lockfile's versions kept
// where it keeps them.
type pdmRelock struct {
	w        *pdmWriter
	l        *pdmLogic
	r        *lockReader
	project  *pdmSpec
	old      map[string]*pdmEntry
	versions map[string][]pdmVersion
	// facts are the requirements PDM listed for a package at a version.
	facts map[string]*pdmEntry
	known map[string][]lockDep
}

// relock writes pdm.lock as PDM's resolution of the edited project does. It
// writes nothing unless the same resolution of the project before the edit
// gives the old lockfile. fails is set when PDM would not end with the edit's
// versions either.
func (w *pdmWriter) relock(before *pdmProject, moves []ecosystem.LockMove) (why string, fails bool, err error) {
	p := &pdmRelock{w: w, versions: map[string][]pdmVersion{}}
	p.r = newLockReader(w.ctx, w.a, func(string) string { return w.index })
	unread := readLock(func() { why, fails, err = p.run(before, moves) })
	if unread != "" {
		return unread, false, nil
	}
	return why, fails, err
}

func (p *pdmRelock) run(before *pdmProject, moves []ecosystem.LockMove) (why string, fails bool, err error) {
	w := p.w
	p.old = map[string]*pdmEntry{}
	warm := map[string]*Version{}
	for _, b := range w.lock.blocks {
		e, ok := b.entry()
		if !ok {
			return b.name + " has an entry guget does not read", false, nil
		}
		p.old[b.key] = e
	}
	for _, d := range w.project.deps {
		if q, err := parseRequirement(d.line); err == nil {
			if name := normalize(q.name); w.byName[name] == nil {
				warm[name] = nil
			}
		}
	}
	for _, m := range moves {
		warm[normalize(m.Name)] = nil
	}
	picks, tracked := lockPicks(moves), map[string]bool{}
	for name := range picks {
		tracked[name] = true
	}
	want := maps.Clone(picks)
	for _, m := range moves {
		if name := normalize(m.Name); m.Refresh {
			want[name] = m.Version
			// pdm update follows the package as the project names it.
			direct := false
			for _, q := range w.project.reqs {
				direct = direct || q.name == name && !strings.Contains(q.other, "|extras:")
			}
			if direct || !slices.ContainsFunc(w.project.reqs, func(q poetryReq) bool { return q.name == name }) {
				tracked[name] = true
			}
		}
	}
	was, why, err := p.resolve(before, nil, nil)
	if err != nil || why != "" {
		return why, false, err
	}
	for id := range p.old {
		if was[id] == nil || was[id].version != p.old[id].version {
			return "pdm.lock is not what PDM writes for the project before the edit", false, nil
		}
	}
	if len(was) != len(p.old) {
		return "pdm.lock is not what PDM writes for the project before the edit", false, nil
	}
	p.r.warm(warm)
	now, why, err := p.resolve(w.project, picks, tracked)
	if err != nil || why != "" {
		return why, why == noVersionsFit, err
	}
	for _, name := range sortedKeys(want) {
		switch e := now[name]; {
		case e == nil:
			return "PDM leaves " + name + " out", true, nil
		case e.version != want[name]:
			return "PDM picks " + name + " " + e.version, true, nil
		}
	}
	texts := map[string]string{}
	for _, b := range w.lock.blocks {
		texts[b.key] = strings.TrimRight(b.text, "\n") + "\n"
	}
	var out []*pdmBlock
	for _, id := range sortedKeys(now) {
		e := now[id]
		name, extras := splitExtraName(id)
		if had := p.old[id]; had == nil || had.version != e.version {
			w.relocked = w.relocked || had != nil && !w.asks(before, name)
		}
		if e.files == "" {
			v, err := ParseVersion(e.version)
			if err != nil {
				return name + " has a version guget does not read", false, nil
			}
			page, why, err := p.r.page(name)
			if err != nil || why != "" {
				return why, false, err
			}
			if e.files, why = pdmFiles(name, page, v, p.project, false); why != "" {
				return why, false, nil
			}
		}
		text, ok := e.text()
		if !ok {
			return name + " has a summary or a requires_python with a control character", false, nil
		}
		if old := texts[id]; old != "" {
			had, _ := was[id].text()
			if had != old && had != text {
				return name + " has an entry guget does not write as PDM does", false, nil
			} else if had == text {
				text = old
			}
		}
		out = append(out, &pdmBlock{text: text + "\n", name: name, key: id, extras: extras != nil})
	}
	if len(out) == 0 {
		return "pdm.lock locks no package", false, nil
	}
	last := out[len(out)-1]
	last.text = strings.TrimSuffix(last.text, "\n")
	w.lock.blocks = out
	return "", false, nil
}

// asks reports whether the edit changes the project's requirements on name.
func (w *pdmWriter) asks(before *pdmProject, name string) bool {
	of := func(p *pdmProject) (out []poetryReq) {
		for _, q := range p.reqs {
			if q.name == name {
				out = append(out, q)
			}
		}
		return out
	}
	return !slices.Equal(of(before), of(w.project))
}

// entry is b as PDM reads it.
func (b *pdmBlock) entry() (*pdmEntry, bool) {
	e := &pdmEntry{name: b.name, version: b.version, extras: b.withExtras, python: b.python, summary: b.summary, requires: b.lines}
	v, err := ParseVersion(b.version)
	start, end, ok := filesSection(b.text)
	if err != nil || !ok || len(v.local) > 0 {
		return nil, false
	}
	e.parsed, e.files = v, b.text[start:end]
	return e, true
}

// read reads a requirement.
func (p *pdmRelock) read(line string) *pdmReq {
	q, err := parseRequirement(line)
	if err != nil || q.url != "" {
		panic(lockUnread("guget does not read the requirement " + line))
	}
	c, err := parseConstraint(q.spec)
	if err != nil || strings.Contains(q.spec, "===") {
		panic(lockUnread("guget does not read the requirement " + line))
	}
	out := &pdmReq{name: pdmNameBreak.ReplaceAllString(q.name, "-"), extras: q.extras, c: c, python: anyPDMSpec}
	for _, cl := range pdmClauses(q.spec) {
		text := cl[0] + cl[1]
		if slices.Contains(out.clauses, text) {
			continue
		}
		out.clauses = append(out.clauses, text)
		wild := strings.HasSuffix(cl[1], ".*")
		v, err := ParseVersion(strings.TrimSuffix(cl[1], ".*"))
		out.pre = out.pre || err == nil && cl[0] != "!=" && !wild && v.IsPrerelease()
		out.exact = cl[0] == "==" && !wild
	}
	slices.Sort(out.clauses)
	out.exact = out.exact && len(out.clauses) == 1
	if strings.TrimSpace(q.marker) != "" {
		out.marker = p.l.parse(q.marker)
		out.python = p.l.python(out.marker)
	}
	return out
}

func (q *pdmReq) dep() lockDep {
	return lockDep{name: q.id(), spec: strings.Join(q.clauses, ","), c: q.c, pdm: q}
}

func pdmBoth(list ...*pdmSpec) *pdmSpec {
	out := list[0]
	for _, s := range list[1:] {
		out, _ = out.combine(pdmAnd, s)
	}
	return out
}

// resolve is what PDM locks for project, by id. tracked are the packages
// whose old version does not count.
func (p *pdmRelock) resolve(project *pdmProject, picks map[string]string, tracked map[string]bool) (map[string]*pdmEntry, string, error) {
	p.l = newPDMLogic()
	p.project = p.w.python
	p.facts, p.known = map[string]*pdmEntry{}, map[string][]lockDep{}
	s := &libSolver{late: true}
	python := needPython
	python.pdm = &pdmReq{python: p.project}
	s.root = append(s.root, python)
	s.python = func(deps []lockDep) bool {
		return !slices.ContainsFunc(deps[1:], func(d lockDep) bool { return !d.pdm.python.contains(p.project) })
	}
	direct := map[string]bool{}
	for _, d := range project.deps {
		q := p.read(d.line)
		name := normalize(q.name)
		if name == project.name {
			return nil, "the project requires itself", nil
		}
		if picks[name] != "" { // pdm add replaces the requirement
			line, marker, _ := strings.Cut(d.line, ";")
			r, _ := parseRequirement(line)
			line = line[:r.specStart] + "==" + picks[name]
			if marker != "" {
				line += ";" + marker
			}
			q = p.read(line)
		}
		direct[name] = true
		q.groups = []string{d.group}
		if q.marker != nil && !p.l.matches(q.marker, p.project) {
			continue
		}
		s.root = append(s.root, q.dep())
	}
	for _, name := range sortedKeys(picks) {
		if !direct[name] {
			q := p.read(name + "==" + picks[name])
			q.pick = true
			s.root = append(s.root, q.dep())
		}
	}
	s.candidates = func(id string, deps []lockDep, bad map[string]bool) ([]libCand, string, error) {
		return p.candidates(id, deps, bad, tracked)
	}
	s.more = func(id string, deps []lockDep, bad map[string]bool) ([]libCand, string, error) {
		return p.others(id, deps, bad)
	}
	s.requires = p.requires
	s.less = func(a, b libOpen) bool {
		key := func(o libOpen) []int {
			k := []int{1, notInt(o.promoted), 1, notInt(o.cause), 0}
			for _, d := range o.deps {
				if d.from == "" {
					k[0] = 0
				}
				if strings.Contains(","+d.spec, ",==") {
					k[2] = 0
				}
				k[4] -= clauseCount(d.spec)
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
		return nil, why, err
	}
	if found == nil {
		return nil, noVersionsFit, nil
	}
	g := &pdmGraph{l: p.l, order: slices.DeleteFunc(s.order, func(id string) bool { return id == needPython.name }), parents: map[string][]lockDep{}}
	for id, deps := range s.parents {
		g.parents[id] = slices.DeleteFunc(slices.Clone(deps), func(d lockDep) bool { return d.pdm.pick })
	}
	marks, groups := g.markers(), g.groups()
	out := map[string]*pdmEntry{}
	for _, id := range g.order {
		marker := marks[id]
		if marker.kind == pdmEmpty {
			continue
		}
		c := s.chosen[id]
		name, _ := splitExtraName(id)
		if name == project.name {
			return nil, "the project requires itself", nil
		}
		fact := p.facts[id+" "+c.String()]
		if fact == nil {
			return nil, "guget has no requirements for " + id, nil
		}
		e := *fact
		e.name, e.version, e.extras = name, c.String(), c.req.extras
		e.marker = marker.String()
		if c.locked {
			e.files, e.python = p.old[id].files, p.old[id].python
		} else {
			e.files = ""
		}
		e.groups = groups[id]
		out[id] = &e
	}
	return out, "", nil
}

// candidates are the versions PDM tries for id: its old one first, and the
// others when that is not to be kept.
func (p *pdmRelock) candidates(id string, deps []lockDep, bad map[string]bool, tracked map[string]bool) ([]libCand, string, error) {
	name, _ := splitExtraName(id)
	var own []*pdmReq
	for _, d := range deps {
		if d.name == id {
			own = append(own, d.pdm)
		}
	}
	old := p.old[id]
	if len(own) == 0 {
		if old != nil && !tracked[name] {
			return nil, name + " is no longer required during PDM's search", nil
		}
		return nil, "", nil
	}
	if old != nil && !tracked[name] && !bad[old.parsed.String()] && pdmAllows(own, old.parsed) {
		return []libCand{{Version: old.parsed, req: firstPDM(own), locked: true}}, "", nil
	}
	return p.others(id, deps, bad)
}

func pdmAllows(reqs []*pdmReq, v Version) bool {
	return !slices.ContainsFunc(reqs, func(q *pdmReq) bool { return !q.c.allows(v) })
}

// others are the versions the index has that the narrowest requirement and
// then all of them allow, the newest first.
func (p *pdmRelock) others(id string, deps []lockDep, bad map[string]bool) (out []libCand, why string, err error) {
	name, extras := splitExtraName(id)
	var own, reqs []*pdmReq
	for _, d := range deps {
		if d.name == id {
			own = append(own, d.pdm)
		}
		reqs = append(reqs, d.pdm)
	}
	list, why, err := p.listed(name)
	if err != nil || why != "" {
		return nil, why, err
	}
	slices.SortStableFunc(reqs, (*pdmReq).before)
	req := reqs[0]
	from := req
	if extras != nil {
		from = firstPDM(own)
	}
	force := req.exact && req.pre || p.old[req.id()] != nil && p.old[req.id()].parsed.IsPrerelease()
	python := pdmBoth(req.python, p.project)
	pick := func(pre bool) (out []pdmVersion) {
		var unfit []pdmVersion
		for _, v := range list {
			if v.yanked && !req.exact || v.IsPrerelease() && !pre || !req.c.allows(v.Version) {
				continue
			}
			if python.within(v.python) {
				out = append(out, v)
			} else {
				unfit = append(unfit, v)
			}
		}
		if len(out) == 0 {
			return unfit
		}
		return out
	}
	fit := pick(force || req.pre)
	if len(fit) == 0 && !force {
		fit = pick(true)
	}
	for _, v := range fit {
		if !bad[v.String()] && pdmAllows(reqs, v.Version) {
			out = append(out, libCand{Version: v.Version, req: from})
		}
	}
	return out, "", nil
}

// listed are name's versions, the newest first.
func (p *pdmRelock) listed(name string) ([]pdmVersion, string, error) {
	if list, ok := p.versions[name]; ok {
		return list, "", nil
	}
	page, why, err := p.r.page(name)
	if err != nil || why != "" {
		return nil, why, err
	}
	at := map[string]*pdmVersion{}
	specs := map[string]*pdmSpec{}
	for _, f := range page.files {
		spec := specs[f.requiresPython]
		if spec == nil {
			spec = parsePDMSpec(pdmPythonText(f.requiresPython))
			specs[f.requiresPython] = spec
		}
		if pdmBoth(spec, p.project).isEmpty() || !pdmTakesFile(f.filename, p.project) {
			continue
		}
		_, yanked := page.yanked[f.version]
		yanked = yanked || f.yanked
		if v := at[f.version]; v == nil {
			at[f.version] = &pdmVersion{requires: pdmPython(f.requiresPython), python: spec, yanked: yanked}
		} else {
			v.yanked = v.yanked && yanked
		}
	}
	list := []pdmVersion{}
	for _, v := range slices.Backward(page.versions) {
		if have := at[v.String()]; have != nil {
			have.Version = v
			list = append(list, *have)
		}
	}
	p.versions[name] = list
	return list, "", nil
}

// requires are what PDM weighs of the requirements of id at a version.
func (p *pdmRelock) requires(id string, at libCand) ([]lockDep, string, error) {
	name, extras := splitExtraName(id)
	key := id + " " + at.String()
	req := at.req
	// The requirement the version was found for has a say too.
	seen := key + " " + req.line() + " " + req.python.String()
	if at.locked {
		seen += " locked"
	}
	if list, ok := p.known[seen]; ok {
		return list, "", nil
	}
	var deps []*pdmReq
	fact := &pdmEntry{}
	old := p.old[id]
	if !at.locked {
		list, why, err := p.listed(name)
		if err != nil || why != "" {
			return nil, why, err
		}
		for _, v := range list {
			if v.String() == at.String() {
				fact.python = v.requires
			}
		}
	}
	if old != nil && old.parsed.String() == at.String() {
		for _, line := range old.requires {
			deps = append(deps, p.read(line))
		}
		if fact.python == "" {
			fact.python = old.python
		}
		fact.summary = old.summary
	} else {
		meta, why, err := p.r.meta(name, at.Version)
		if err != nil || why != "" {
			return nil, why, err
		}
		fact.summary = meta.summary
		for _, line := range meta.requires {
			q := p.read(line)
			if q.marker != nil && p.l.withExtras(q.marker, extras).kind == pdmEmpty {
				continue
			}
			if extras == nil || q.marker != nil && q.marker.names("extra") {
				deps = append(deps, q)
			}
		}
	}
	if extras != nil {
		self := *req
		self.extras, self.marker, self.python = nil, nil, anyPDMSpec
		if !self.exact {
			self.clauses = append([]string{"==" + at.String()}, self.clauses...)
			slices.Sort(self.clauses)
			self.clauses = slices.Compact(self.clauses)
			self.exact = len(self.clauses) == 1
			self.pre = self.pre || at.IsPrerelease()
			self.c, _ = parseConstraint(strings.Join(self.clauses, ","))
		}
		if !slices.ContainsFunc(deps, func(q *pdmReq) bool { return q.id() == name && q.marker == nil }) {
			deps = append([]*pdmReq{&self}, deps...)
		}
	}
	for _, q := range deps {
		fact.requires = append(fact.requires, q.line())
	}
	p.facts[key] = fact
	python := parsePDMSpec(pdmPythonText(fact.python))
	out := []lockDep{}
	for _, q := range deps {
		if q.marker != nil {
			d := *q
			d.marker, d.python = p.l.withExtras(q.marker, extras), anyPDMSpec
			switch d.marker.kind {
			case pdmEmpty:
				continue
			case pdmAny:
				d.marker = nil
			default:
				d.python = p.l.python(d.marker)
			}
			q = &d
		}
		if pdmBoth(q.python, python, req.python, p.project).isEmpty() || q.marker != nil && !p.l.matches(q.marker, p.project) {
			continue
		}
		d := *q
		d.python = pdmBoth(q.python, req.python)
		out = append(out, d.dep())
	}
	if on := pdmBoth(req.python, p.project); !on.isEmpty() && !python.contains(on) {
		d := needPython
		d.pdm = &pdmReq{python: python}
		out = append(out, d)
	}
	p.known[seen] = out
	p.r.warmRequired(slices.DeleteFunc(slices.Clone(out), func(d lockDep) bool { return p.old[d.name] != nil }))
	return out, "", nil
}

// pdmPython is a Requires-Python as PDM lists it, "" when it does not read it.
func pdmPython(s string) string {
	switch text := pdmPythonText(s); {
	case text == "":
		return ""
	case strings.Trim(s, "0123456789") == "":
		return text
	}
	return s
}

// pdmPythonText is a Requires-Python with the old forms PDM still reads put
// in the new one.
func pdmPythonText(s string) string {
	s = strings.TrimSpace(s)
	if strings.ContainsAny(s, `'"`) {
		return "" // PDM does not read it
	}
	if s != "" && strings.Trim(s, "0123456789") == "" {
		n, _ := strconv.Atoi(s)
		return ">=" + s + ",<" + strconv.Itoa(n+1)
	}
	var out []string
	for _, c := range pdmClauses(s) {
		if v, wild := strings.CutSuffix(c[1], ".*"); wild && c[0] != "==" && c[0] != "!=" {
			switch c[0] {
			case "<", "<=":
				c[0] = "<"
			case ">", ">=":
				c[0] = ">="
			}
			c[1] = v + ".0"
		}
		out = append(out, c[0]+c[1])
	}
	return strings.Join(out, ",")
}

// pdmArchives are the other files PDM takes a version from.
var pdmArchives = []string{".zip", ".tar.bz2", ".tbz", ".tar.xz", ".txz", ".tlz", ".tar.lz", ".tar.lzma", ".tar.gz", ".tgz", ".tar"}

// pdmTakesFile reports whether PDM locks a file for a project on python: a
// wheel for one of its versions, or an archive.
func pdmTakesFile(filename string, python *pdmSpec) bool {
	stem, wheel := strings.CutSuffix(filename, ".whl")
	if !wheel {
		return slices.ContainsFunc(pdmArchives, func(ext string) bool { return strings.HasSuffix(strings.ToLower(filename), ext) })
	}
	parts := strings.Split(stem, "-")
	if len(parts) != 5 && len(parts) != 6 {
		return false
	}
	for tag := range strings.SplitSeq(parts[len(parts)-3], ".") {
		if len(tag) < 3 || strings.Trim(tag[2:], "0123456789") != "" {
			continue
		}
		impl, major, minor := tag[:2], tag[2:3], tag[3:]
		for abi := range strings.SplitSeq(parts[len(parts)-2], ".") {
			abi, _, _ = strings.Cut(abi, "_")
			abi = strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(abi, "pypy", "pp"), "pyston", "pt"))
			spec := "==" + major + ".*"
			switch {
			case abi == "abi3" || abi == "abi3t":
				if impl != "cp" {
					continue
				}
				if minor == "" {
					minor = "0"
				}
				spec = ">=" + major + "." + minor
			case abi != "none" && !strings.HasPrefix(abi, strings.ToLower(tag)):
				continue
			case minor != "" && impl == "py" && abi == "none":
				spec = "~=" + major + "." + minor
			case minor != "":
				spec = "==" + major + "." + minor + ".*"
			}
			if !pdmBoth(parsePDMSpec(spec), python).isEmpty() {
				return true
			}
		}
	}
	return false
}

// pdmGraph is a solution: its packages in the order they were pinned, and
// what requires each.
type pdmGraph struct {
	l       *pdmLogic
	order   []string
	parents map[string][]lockDep
}

// markers is when each package is needed. PDM joins the markers on the way
// to it in this order, going around a circle once.
func (g *pdmGraph) markers() map[string]*pdmMarker {
	out := map[string]*pdmMarker{}
	open := slices.Clone(g.order)
	kept := map[string]map[string]bool{}
	var circles []string
	for len(open) > 0 {
		unresolved := map[string]bool{}
		for _, id := range open {
			unresolved[id] = true
		}
		found := map[string]*pdmMarker{}
		for _, id := range open {
			if slices.ContainsFunc(g.parents[id], func(d lockDep) bool { return d.from != "" && unresolved[d.from] && !kept[id][d.from] }) {
				continue
			}
			found[id] = g.marker(id, out, kept[id])
		}
		if len(found) > 0 {
			maps.Copy(out, found)
			open = slices.DeleteFunc(open, func(id string) bool { return found[id] != nil })
			continue
		}
		i := slices.IndexFunc(open, func(id string) bool { return kept[id] == nil })
		if i < 0 {
			break
		}
		id := open[i]
		kept[id] = map[string]bool{}
		circles = append(circles, id)
		for _, d := range g.parents[id] {
			if unresolved[d.from] && d.from != id {
				kept[id][d.from] = true
			}
		}
	}
	for _, id := range circles {
		out[id] = g.marker(id, out, nil)
	}
	for _, id := range g.order {
		if out[id] == nil {
			out[id] = anyPDM
		}
	}
	return out
}

func (g *pdmGraph) marker(id string, known map[string]*pdmMarker, skip map[string]bool) *pdmMarker {
	var out *pdmMarker
	for _, d := range g.parents[id] {
		above := anyPDM
		if d.from != "" {
			if above = known[d.from]; above == nil || skip[d.from] {
				continue
			}
		}
		m := anyPDM
		if d.pdm.marker != nil {
			m = d.pdm.marker
		}
		m = g.l.and(m, above)
		if out != nil {
			m = g.l.or(out, m)
		}
		out = m
	}
	if out == nil {
		return anyPDM
	}
	return out
}

// groups are the project's groups that need each package, the main one first.
func (g *pdmGraph) groups() map[string][]string {
	known := map[string]map[string]bool{}
	var of func(id string) map[string]bool
	of = func(id string) map[string]bool {
		if set := known[id]; set != nil {
			return set
		}
		set := map[string]bool{}
		known[id] = set
		for _, d := range g.parents[id] {
			for _, name := range d.pdm.groups {
				set[name] = true
			}
			if d.from != "" {
				maps.Copy(set, of(d.from))
			}
		}
		return set
	}
	out := map[string][]string{}
	for _, id := range g.order {
		var list []string
		for _, name := range sortedKeys(of(id)) {
			if name == "default" {
				list = append([]string{name}, list...)
			} else {
				list = append(list, name)
			}
		}
		out[id] = list
	}
	return out
}
