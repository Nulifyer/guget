package pypi

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/toml"
)

// writeUVLock writes uv.lock after an edit as uv lock would: every package
// resolved again from the index in each fork the lock records, the locked
// versions kept where the requirements still allow them (uv's
// preferences), a Refresh move and a version the user picked as uv lock
// --upgrade-package name==version,
// and the file lists read from the index again. It covers one project (no
// workspace) whose packages come from one index, and refuses a change
// that would make uv split the resolution further.
func writeUVLock(ctx context.Context, a *Adapter, lockfile string, read, _ func(string) ([]byte, error), moves []ecosystem.LockMove) ([]byte, []string, bool, string, error) {
	before, err := read(lockfile)
	if err != nil {
		return nil, nil, false, "", err
	}
	old, why, err := parseUVLock(before)
	if err != nil {
		return nil, nil, false, "", fmt.Errorf("%s: %w", lockfile, err)
	}
	if why != "" {
		return nil, nil, false, why, nil
	}
	// uv 0.14 writes revision 5, and moves an older lockfile to it
	// whenever it resolves again, as after an edit or a move. Revisions 2
	// to 4 already record what uv writes for the packages guget keeps
	// (upload times since 2), so only the number changes; older ones lack
	// upload times uv would have to fetch.
	if old.revision < 2 || old.revision > 5 {
		return nil, nil, false, fmt.Sprintf("uv.lock revision %d is not one guget writes (2 to 5)", old.revision), nil
	}
	if renderUVLock(old) != string(before) {
		return nil, nil, false, errUVLockForm.Error(), nil
	}
	manifest := filepath.Join(filepath.Dir(lockfile), "pyproject.toml")
	data, err := read(manifest)
	if err != nil {
		return nil, nil, false, "", err
	}
	proj, why, err := readUVProject(data)
	if err != nil {
		return nil, nil, false, "", fmt.Errorf("%s: %w", manifest, err)
	}
	if why != "" {
		return nil, nil, false, why, nil
	}
	py, ok := parseUVPython(proj.requiresPython)
	if !ok {
		return nil, nil, false, requiresPythonWhy(proj.requiresPython, ">=X.Y or >=X.Y,<Z"), nil
	}
	// uv writes requires-python without spaces in a clause, and ", "
	// between clauses: ">= 3.11,<4" is ">=3.11, <4".
	if py.text != old.requiresPython {
		return nil, nil, false, "requires-python changed since uv.lock was written", nil
	}
	c := newUVCtx(py)
	forks, why := c.lockForks(old.forks)
	if why != "" {
		return nil, nil, false, why, nil
	}
	var root *uvLockEntry
	registry := ""
	prefs := map[string][]uvPref{}
	seen := map[string]bool{}
	for _, p := range old.packages {
		switch p.sourceKind {
		case "registry":
			if registry != "" && registry != p.source {
				return nil, nil, false, "uv.lock takes packages from several indexes", nil
			}
			registry = p.source
			v, err := ParseVersion(p.version)
			if err != nil || seen[p.name+"@"+p.version] {
				return nil, nil, false, errUVLockForm.Error(), nil
			}
			seen[p.name+"@"+p.version] = true
			markers := []mref{mTrue}
			if len(p.forks) > 0 {
				markers = nil
				for _, s := range p.forks {
					m, ok := c.readFork(s)
					if !ok {
						return nil, nil, false, "uv.lock forks on markers guget does not read", nil
					}
					markers = append(markers, m)
				}
			}
			for _, m := range markers {
				prefs[p.name] = append(prefs[p.name], uvPref{v: v, marker: m, lock: true})
			}
		default:
			if root != nil || p.source != "." {
				return nil, nil, false, "uv.lock has several local projects", nil
			}
			root = p
		}
	}
	if root == nil || root.name != normalize(proj.name) {
		return nil, nil, false, "uv.lock does not lock this project", nil
	}
	if proj.version != "" && root.version != proj.version || proj.version == "" && root.version != "" {
		return nil, nil, false, "the project's version changed since uv.lock was written", nil
	}
	index, limit, why := a.uvLockIndex(manifest, registry)
	if why != "" {
		return nil, nil, false, why, nil
	}
	// uv resolves afresh, without the lock's versions, once exclude-newer
	// differs from the lock's [options].
	limit, ok = old.options.limitFor(limit, timeNow())
	if !ok {
		return nil, nil, false, "exclude-newer changed since uv.lock was written", nil
	}
	upgrade := map[string]string{}
	for _, m := range moves {
		if m.Refresh {
			upgrade[normalize(m.Name)] = m.Version
		}
	}
	for name, v := range lockPicks(moves) {
		if _, locked := prefs[name]; locked {
			upgrade[name] = v
		}
	}
	rootReqs, why := proj.allRequirements(c)
	if why != "" {
		return nil, nil, false, why, nil
	}
	for name := range upgrade {
		if _, ok := prefs[name]; !ok {
			return nil, nil, false, name + " is not in uv.lock", nil
		}
	}
	g := &uvGraph{c: c, forked: len(old.forks) > 0}
	earlier := map[string][]uvPref{}
	settled := false
	for _, f := range orderForks(forks) {
		r := &uvResolver{a: a, ctx: ctx, index: index, c: c, fork: f, locked: prefs, earlier: earlier,
			upgrade: upgrade, limit: limit, nodes: map[string]*uvNode{}}
		why, err := r.resolve(rootReqs)
		if strings.HasPrefix(why, uvUnresolved) {
			why, err = r.settle(rootReqs, why)
			settled = true
		}
		if err != nil || why != "" {
			return nil, nil, false, why, err
		}
		for _, name := range sortedKeys(r.nodes) {
			earlier[name] = append(earlier[name], uvPref{v: r.nodes[name].version, marker: f.m})
		}
		if why := g.add(r); why != "" {
			return nil, nil, false, why, nil
		}
	}
	rootEntry, why := proj.lockEntry(root)
	if why != "" {
		return nil, nil, false, why, nil
	}
	out, why := g.lock(r0(old), rootEntry, proj, registry)
	if why != "" {
		return nil, nil, false, why, nil
	}
	var held []string
	for name, v := range upgrade {
		got := g.versions[name]
		if len(got) == 0 {
			held = append(held, fmt.Sprintf("%s stays out of uv.lock: nothing requires it now", name))
		} else if len(got) != 1 || got[0].String() != v {
			var vs []string
			for _, x := range got {
				vs = append(vs, x.String())
			}
			held = append(held, fmt.Sprintf("%s stays at %s: uv lock picks it", name, strings.Join(vs, ", ")))
		}
	}
	sort.Strings(held)
	after := []byte(renderUVLock(out))
	if settled {
		noteRebuilt(ctx, lockfile, before, after, moves)
	}
	return after, held, true, "", nil
}

// r0 is the new lock's header: uv.lock's version, revision 5, and the
// same requires-python.
func r0(old *uvLockFile) *uvLockFile {
	return &uvLockFile{version: old.version, revision: 5, requiresPython: old.requiresPython, options: old.options}
}

// readFork reads a marker uv.lock records for a fork, which uv writes
// simplified by requires-python: the marker within requires-python. ok is
// false for one guget does not read back as uv writes it.
func (c *uvCtx) readFork(s string) (mref, bool) {
	m, ok := c.alg.parse(s)
	if !ok || c.show(m) != s {
		return 0, false
	}
	return c.cplx(m), true
}

// lockForks are the forks uv resolves uv.lock in again: its
// resolution-markers, or the whole Python range for a lock without.
func (c *uvCtx) lockForks(markers []string) ([]uvForkEnv, string) {
	const unread = "uv.lock forks on markers guget does not read"
	if len(markers) == 0 {
		f, ok := c.forkEnv(c.pyNode)
		if !ok {
			return nil, unread
		}
		return []uvForkEnv{f}, ""
	}
	var out []uvForkEnv
	for _, s := range markers {
		m, ok := c.readFork(s)
		if !ok {
			return nil, unread
		}
		f, ok := c.forkEnv(m)
		if !ok {
			return nil, unread
		}
		for _, o := range out {
			if !c.alg.disjoint(o.m, m) {
				return nil, "uv.lock's forks overlap"
			}
		}
		out = append(out, f)
	}
	return out, ""
}

// uvLockIndex is the index URL guget asks for uv.lock's packages:
// registry, which must be the one index the project resolves from, and
// the project's exclude-newer.
func (a *Adapter) uvLockIndex(manifest, registry string) (string, uploadLimit, string) {
	a.mu.Lock()
	refs, loaded := a.plans[manifest]
	rules := a.rules[manifest]
	a.mu.Unlock()
	if !loaded {
		return "", uploadLimit{}, "the project is not loaded"
	}
	limit := rules.limit
	var urls []string
	for _, ref := range refs {
		if !ref.explicit {
			urls = append(urls, ref.url)
		}
	}
	if len(urls) != 1 || len(refs) != 1 {
		return "", limit, "the project resolves from several indexes"
	}
	if registry == "" {
		return cleanIndex(urls[0]), limit, ""
	}
	if strings.TrimSuffix(cleanIndex(urls[0]), "/") != strings.TrimSuffix(cleanIndex(registry), "/") {
		return "", limit, "uv.lock was resolved from another index"
	}
	return cleanIndex(urls[0]), limit, ""
}

// uvManifest is what uv reads from pyproject.toml to lock it.
type uvManifest struct {
	name, version, requiresPython string
	deps                          []string
	extras                        []uvNamedList // [project.optional-dependencies], as declared
	groups                        []uvNamedList // [dependency-groups], sorted
	// defaultGroups is [tool.uv] default-groups, normalized, sorted
	// and deduplicated.
	defaultGroups []string
}

type uvNamedList struct {
	name string
	reqs []string
}

func readUVProject(data []byte) (*uvManifest, string, error) {
	var doc map[string]any
	if err := toml.Decode(data, &doc); err != nil {
		return nil, "", err
	}
	project, _ := doc["project"].(map[string]any)
	if project == nil {
		return nil, "pyproject.toml has no [project]", nil
	}
	p := &uvManifest{}
	p.name, _ = project["name"].(string)
	p.version, _ = project["version"].(string)
	p.requiresPython, _ = project["requires-python"].(string)
	if dyn, ok := project["dynamic"].([]any); ok {
		for _, d := range dyn {
			// A dynamic version is fine: uv leaves it out of uv.lock,
			// and a root that still records one is refused below.
			if d == "dependencies" || d == "optional-dependencies" {
				return nil, "the project's " + d.(string) + " are dynamic", nil
			}
		}
	}
	if v, ok := project["version"]; ok {
		s, isStr := v.(string)
		if !isStr {
			return nil, "pyproject.toml has a version that is not a string", nil
		}
		pv, err := ParseVersion(s)
		if err != nil {
			return nil, "the project's version is not PEP 440", nil
		}
		p.version = pv.String()
	}
	var ok bool
	if raw, has := project["dependencies"]; has {
		if p.deps, ok = stringList(raw); !ok {
			return nil, "", fmt.Errorf("[project] dependencies is not a list of strings")
		}
	}
	if raw, has := project["optional-dependencies"]; has {
		m, isMap := raw.(map[string]any)
		if !isMap {
			return nil, "", fmt.Errorf("[project.optional-dependencies] is not a table")
		}
		// uv keeps the extras in the order declared; TOML decoding does
		// not, so guget asks for the file's order.
		order := tomlKeyOrder(data, "project", "optional-dependencies")
		if len(order) != len(m) {
			return nil, errUVLockForm.Error(), nil
		}
		for _, name := range order {
			reqs, ok := stringList(m[name])
			if !ok {
				return nil, "", fmt.Errorf("optional-dependencies.%s is not a list of strings", name)
			}
			p.extras = append(p.extras, uvNamedList{normalize(name), reqs})
		}
	}
	if raw, has := doc["dependency-groups"]; has {
		m, isMap := raw.(map[string]any)
		if !isMap {
			return nil, "", fmt.Errorf("[dependency-groups] is not a table")
		}
		raw := map[string][]any{}
		for _, name := range sortedKeys(m) {
			v := m[name]
			list, ok := v.([]any)
			if !ok {
				return nil, "dependency group " + name + " is not a list", nil
			}
			raw[normalize(name)] = list
		}
		for name := range raw {
			reqs, why := flattenGroup(raw, name, nil)
			if why != "" {
				return nil, why, nil
			}
			p.groups = append(p.groups, uvNamedList{name, reqs})
		}
	}
	tool, _ := doc["tool"].(map[string]any)
	if uv, ok := tool["uv"].(map[string]any); ok {
		for _, k := range sortedKeys(uv) {
			v := uv[k]
			switch k {
			case "dev-dependencies":
				reqs, ok := stringList(v)
				if !ok {
					return nil, "", fmt.Errorf("[tool.uv] dev-dependencies is not a list of strings")
				}
				for _, g := range p.groups {
					if g.name == "dev" {
						return nil, "dev dependencies are declared twice", nil
					}
				}
				p.groups = append(p.groups, uvNamedList{"dev", reqs})
			case "package", "managed", "build-backend":
				// build-backend configures uv_build only; uv lock reads
				// the static metadata.
			case "default-groups":
				// uv resolves every group; it records the defaults
				// for uv sync.
				list, ok := stringList(v)
				if !ok {
					return nil, "[tool.uv] sets default-groups to all", nil
				}
				p.defaultGroups = nil
				for _, g := range list {
					p.defaultGroups = append(p.defaultGroups, normalize(g))
				}
				slices.Sort(p.defaultGroups)
				p.defaultGroups = slices.Compact(p.defaultGroups)
			case "exclude-newer", "exclude-newer-package":
				// Read with the project's other uv settings, and
				// checked against uv.lock's [options].
			default:
				return nil, "[tool.uv] sets " + k, nil
			}
		}
	}
	sort.Slice(p.groups, func(i, j int) bool { return p.groups[i].name < p.groups[j].name })
	return p, "", nil
}

// tomlKeyOrder lists the keys of the table at path in the order the file
// has them.
func tomlKeyOrder(data []byte, path ...string) []string {
	doc, err := scanTOML(data)
	if err != nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, st := range doc.tableKeys(path...) {
		if len(st.path) > len(path) && !seen[st.path[len(path)]] {
			seen[st.path[len(path)]] = true
			out = append(out, st.path[len(path)])
		}
	}
	return out
}

// uvReq is one requirement as uv resolves it.
type uvReq struct {
	name   string
	extras []string
	spec   string
	c      constraint
	// m is the requirement's marker, extras taken out.
	m mref
	// direct marks the project's own requirement; section is the list it
	// is in: "" for its dependencies, "x:" and an extra, "g:" and a group.
	direct  bool
	section string
}

// parseReq reads one requirement string.
func (c *uvCtx) parseReq(s string) (uvReq, string) {
	r, err := parseRequirement(s)
	if err != nil {
		return uvReq{}, err.Error()
	}
	if r.url != "" {
		return uvReq{}, r.name + " comes from a URL"
	}
	q := uvReq{name: normalize(r.name), spec: r.spec}
	for _, e := range r.extras {
		q.extras = append(q.extras, normalize(e))
	}
	sort.Strings(q.extras)
	q.extras = slices.Compact(q.extras)
	if q.c, err = parseConstraint(r.spec); err != nil {
		return uvReq{}, fmt.Sprintf("%s has a specifier guget does not read", r.name)
	}
	if _, ok := uvSpecifier(r.spec); !ok {
		return uvReq{}, fmt.Sprintf("%s has a specifier guget does not write as uv does", r.name)
	}
	m, ok := c.alg.parse(r.marker)
	if !ok || c.alg.withoutExtras(m) != m {
		return uvReq{}, fmt.Sprintf("%s has a marker guget does not resolve as uv does", r.name)
	}
	q.m = m
	return q, ""
}

// flattenGroup is the requirements of dependency group name with each
// { include-group = "..." } replaced by that group's requirements, as uv
// locks them. A requirement repeated letter for letter (spaces aside)
// is kept once, as uv does; other repeats are refused later.
func flattenGroup(groups map[string][]any, name string, stack []string) ([]string, string) {
	for _, s := range stack {
		if s == name {
			return nil, "dependency group " + name + " includes itself"
		}
	}
	list, ok := groups[name]
	if !ok {
		return nil, "dependency group " + name + " is not declared"
	}
	stack = append(stack, name)
	var out []string
	seen := map[string]bool{}
	add := func(s string) {
		key := strings.Join(strings.Fields(s), "")
		if !seen[key] {
			seen[key] = true
			out = append(out, s)
		}
	}
	for _, x := range list {
		switch v := x.(type) {
		case string:
			add(v)
		case map[string]any:
			inc, isStr := v["include-group"].(string)
			if !isStr || len(v) != 1 {
				return nil, "dependency group " + name + " has an entry guget does not read"
			}
			reqs, why := flattenGroup(groups, normalize(inc), stack)
			if why != "" {
				return nil, why
			}
			for _, s := range reqs {
				add(s)
			}
		default:
			return nil, "dependency group " + name + " has an entry guget does not read"
		}
	}
	return out, ""
}

// allRequirements are what the project asks for: its dependencies, every
// extra, and every group, which uv lock resolves together. Those no
// Python of the project meets are left out.
func (p *uvManifest) allRequirements(c *uvCtx) ([]uvReq, string) {
	var out []uvReq
	type list struct {
		section string
		reqs    []string
	}
	lists := []list{{"", p.deps}}
	for _, e := range p.extras {
		lists = append(lists, list{"x:" + e.name, e.reqs})
	}
	for _, g := range p.groups {
		lists = append(lists, list{"g:" + g.name, g.reqs})
	}
	for _, l := range lists {
		seen := map[string]bool{}
		for _, s := range l.reqs {
			q, why := c.parseReq(s)
			if why != "" {
				return nil, why
			}
			if q.name == normalize(p.name) {
				return nil, "the project requires itself"
			}
			if c.alg.disjoint(q.m, c.pyNode) {
				continue
			}
			if seen[q.name] {
				return nil, q.name + " is required twice"
			}
			seen[q.name] = true
			q.direct, q.section = true, l.section
			out = append(out, q)
		}
	}
	return out, ""
}

// metaReqs are reqs as [package.metadata] lists them; extra, when set,
// is the extra that brings them in.
func metaReqs(reqs []string, extra string) ([]uvLockReq, string) {
	var out []uvLockReq
	for _, s := range reqs {
		r, err := parseRequirement(s)
		if err != nil {
			return nil, err.Error()
		}
		q := uvLockReq{name: normalize(r.name)}
		for _, e := range r.extras {
			q.extras = append(q.extras, normalize(e))
		}
		sort.Strings(q.extras)
		spec, ok := uvSpecifier(r.spec)
		if !ok {
			return nil, fmt.Sprintf("%s has a specifier guget does not write as uv does", r.name)
		}
		q.specifier = spec
		m := r.marker
		if extra != "" {
			if strings.TrimSpace(m) != "" {
				if strings.Contains(m, " or ") {
					return nil, fmt.Sprintf("%s has a marker guget does not write as uv does", r.name)
				}
				m = m + " and extra == '" + extra + "'"
			} else {
				m = "extra == '" + extra + "'"
			}
		}
		marker, _, ok := uvMarker(m, nil)
		if !ok {
			return nil, fmt.Sprintf("%s has a marker guget does not write as uv does", r.name)
		}
		q.marker = marker
		out = append(out, q)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].name < out[j].name })
	for i := 1; i < len(out); i++ {
		if out[i].name == out[i-1].name {
			return nil, out[i].name + " is required twice"
		}
	}
	return out, ""
}

// lockEntry is the project's own [[package]] without its dependency
// lists, which come from the resolution.
func (p *uvManifest) lockEntry(old *uvLockEntry) (*uvLockEntry, string) {
	e := &uvLockEntry{name: old.name, version: old.version, sourceKind: old.sourceKind, source: old.source, meta: &uvLockMeta{}}
	if !slices.Equal(p.defaultGroups, []string{"dev"}) {
		e.defaultGroups = p.defaultGroups
	}
	// uv writes the groups sorted and deduplicated; guget keeps them only
	// when uv.lock already agrees.
	if !slices.Equal(e.defaultGroups, old.defaultGroups) {
		return nil, "default-groups changed since uv.lock was written"
	}
	var all []uvLockReq
	reqs, why := metaReqs(p.deps, "")
	if why != "" {
		return nil, why
	}
	all = append(all, reqs...)
	for _, x := range p.extras {
		reqs, why := metaReqs(x.reqs, x.name)
		if why != "" {
			return nil, why
		}
		all = append(all, reqs...)
		e.meta.providesExtra = append(e.meta.providesExtra, x.name)
	}
	e.meta.hasProvides = len(p.extras) > 0
	// uv orders requires-dist by name, then extras, then marker. The
	// same name and extras twice is written only when each marker is a
	// bare extra, which uv orders by the extra's name.
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].name != all[j].name {
			return all[i].name < all[j].name
		}
		if c := slices.Compare(all[i].extras, all[j].extras); c != 0 {
			return c < 0
		}
		return bareExtra(all[i].marker) < bareExtra(all[j].marker)
	})
	for i := 1; i < len(all); i++ {
		if all[i].name == all[i-1].name && slices.Equal(all[i].extras, all[i-1].extras) {
			a, b := bareExtra(all[i-1].marker), bareExtra(all[i].marker)
			if a == "" || b == "" || a == b {
				return nil, all[i].name + " is required twice"
			}
		}
	}
	e.meta.requiresDist = all
	for _, g := range p.groups {
		reqs, why := metaReqs(g.reqs, "")
		if why != "" {
			return nil, why
		}
		e.meta.requiresDev = append(e.meta.requiresDev, uvLockReqGroup{g.name, reqs})
	}
	return e, ""
}

// bareExtra is N when marker is exactly extra == 'N', else "".
func bareExtra(marker string) string {
	n, ok := strings.CutPrefix(marker, "extra == '")
	if !ok || !strings.HasSuffix(n, "'") || strings.ContainsAny(n[:len(n)-1], "' ") {
		return ""
	}
	return n[:len(n)-1]
}

// uvNode is one package resolved in a fork.
type uvNode struct {
	name    string
	version Version
	page    *projectPage
	files   uvFiles
	// requires are its Requires-Dist, read once chosen.
	requires []string
	read     bool
	// extras are the extras something requires of it.
	extras map[string]bool
	// applied are the extras whose requirements are in the resolution,
	// and reqs those requirements ("" for its own) within the fork.
	applied map[string]bool
	reqs    map[string][]uvReq
}

func (n *uvNode) key() string { return n.name + "@" + n.version.String() }

// uvResolver resolves one fork as uv lock does with the old lock as
// preferences, one layer of newly required packages at a time. When a
// requirement rules out a version already picked, settle searches for the
// versions uv goes back to.
type uvResolver struct {
	a     *Adapter
	ctx   context.Context
	index string
	c     *uvCtx
	fork  uvForkEnv
	// locked are the lock's versions with the forks that took them;
	// earlier the versions forks solved before this one took.
	locked, earlier map[string][]uvPref
	upgrade         map[string]string
	// limit is exclude-newer: files uploaded at its cutoff or later are
	// left out.
	limit uploadLimit

	mu    sync.Mutex
	nodes map[string]*uvNode
	// specs are every requirement on each name.
	specs map[string][]uvReq
	// roots are the project's requirements within the fork.
	roots []uvReq
	// only, when set, are the versions settle found.
	only map[string]Version
	// tried are versions choose passes over.
	tried map[string]bool
}

// uvUnresolved starts the reasons the plain pass of resolve ends with when
// versions conflict; uvNoVersion, choose's when no version is left.
const (
	uvUnresolved = "needs a full resolution: "
	uvNoVersion  = uvUnresolved + "no version of "
)

// settle resolves again after resolve ended with why, going back on
// versions as uv does (pubSolver): it decides a package held to one version
// first, then the packages in the order they are required, those of one list
// by name, each at the lock's version while that fits. It returns why when no versions fit.
func (r *uvResolver) settle(all []uvReq, why string) (string, error) {
	nodes := map[string]*uvNode{}
	convert := func(reqs []uvReq) []lockDep {
		var out []lockDep
		for _, q := range reqs {
			out = append(out, lockDep{name: q.name, spec: q.spec, c: q.c, extras: q.extras})
		}
		slices.SortStableFunc(out, func(a, b lockDep) int { return strings.Compare(a.name, b.name) })
		return out
	}
	var root []lockDep
	direct := map[string][]uvReq{}
	sections := map[string][]uvReq{}
	var order []string
	for _, q := range all {
		if sections[q.section] == nil {
			order = append(order, q.section)
		}
		sections[q.section] = append(sections[q.section], q)
	}
	for _, s := range order {
		reqs, w := r.within(sections[s], "")
		if w != "" {
			return w, nil
		}
		for _, q := range reqs {
			direct[q.name] = append(direct[q.name], q)
		}
		root = append(root, convert(reqs)...)
	}
	s := &pubSolver{root: root}
	s.pick = func(name string, deps []lockDep, tried map[string]bool) (Version, bool, string, error) {
		pages, err := r.pages([]string{name})
		if err != nil {
			return Version{}, false, "", err
		}
		r.specs = map[string][]uvReq{name: slices.Clone(direct[name])}
		for _, d := range deps {
			if d.from != "" {
				r.specs[name] = append(r.specs[name], uvReq{name: name, c: d.c})
			}
		}
		r.tried = tried
		n, w := r.choose(name, pages[0])
		r.tried = nil
		if strings.HasPrefix(w, uvNoVersion) {
			return Version{}, false, "", nil
		}
		if w != "" {
			return Version{}, false, w, nil
		}
		if nodes[n.key()] == nil {
			nodes[n.key()] = n
		}
		return n.version, true, "", nil
	}
	s.requires = func(name string, v Version, extras []string) ([]lockDep, string, error) {
		n := nodes[name+"@"+v.String()]
		if !n.read {
			if err := r.readRequires([]*uvNode{n}); err != nil {
				return nil, "", err
			}
		}
		var out []lockDep
		for _, extra := range append([]string{""}, extras...) {
			reqs, w := r.requirementsOf(n, extra)
			if w == "" {
				reqs, w = r.within(reqs, n.name)
			}
			if w != "" {
				return nil, w, nil
			}
			out = append(out, convert(reqs)...)
		}
		return out, "", nil
	}
	s.next = func(open []string, deps map[string][]lockDep) (string, string, error) {
		for _, name := range open {
			_, upgraded := r.upgrade[name]
			if upgraded || slices.ContainsFunc(deps[name], func(d lockDep) bool { return exactSpec(d.spec) }) {
				return name, "", nil
			}
		}
		return open[0], "", nil
	}
	found, refused, err := s.solve()
	if err != nil || refused != "" {
		return refused, err
	}
	if found == nil {
		return why, nil
	}
	r.only, r.nodes, r.roots = found, map[string]*uvNode{}, nil
	return r.resolve(all)
}

func (r *uvResolver) resolve(all []uvReq) (string, error) {
	r.specs = map[string][]uvReq{}
	pending := map[string]bool{}
	add := func(q uvReq) string {
		r.specs[q.name] = append(r.specs[q.name], q)
		if n := r.nodes[q.name]; n != nil {
			if !q.c.allows(n.version) {
				return uvUnresolved + q.name + " " + n.version.String() + " is ruled out later"
			}
			for _, e := range q.extras {
				n.extras[e] = true
			}
			return ""
		}
		pending[q.name] = true
		return ""
	}
	sections := map[string][]uvReq{}
	for _, q := range all {
		sections[q.section] = append(sections[q.section], q)
	}
	for _, s := range sortedKeys(sections) {
		reqs, why := r.within(sections[s], "")
		if why != "" {
			return why, nil
		}
		r.roots = append(r.roots, reqs...)
		for _, q := range reqs {
			if why := add(q); why != "" {
				return why, nil
			}
		}
	}
	for len(pending) > 0 {
		names := sortedKeys(pending)
		pending = map[string]bool{}
		pages, err := r.pages(names)
		if err != nil {
			return "", err
		}
		var chosen []*uvNode
		for i, name := range names {
			n, why := r.choose(name, pages[i])
			if why != "" {
				return why, nil
			}
			n.extras = map[string]bool{}
			for _, q := range r.specs[name] {
				for _, e := range q.extras {
					n.extras[e] = true
				}
			}
			n.applied = map[string]bool{}
			n.reqs = map[string][]uvReq{}
			r.nodes[name] = n
			chosen = append(chosen, n)
		}
		if err := r.readRequires(chosen); err != nil {
			return "", err
		}
		// Apply requirements until the extras stop growing: a requirement
		// can ask for an extra of a package already resolved.
		for changed := true; changed; {
			changed = false
			for _, k := range sortedKeys(r.nodes) {
				n := r.nodes[k]
				if !n.read {
					continue
				}
				var todo []string
				if !n.applied[""] {
					todo = append(todo, "")
				}
				for e := range n.extras {
					if !n.applied[e] {
						todo = append(todo, e)
					}
				}
				sort.Strings(todo)
				for _, extra := range todo {
					n.applied[extra] = true
					changed = true
					reqs, why := r.requirementsOf(n, extra)
					if why != "" {
						return why, nil
					}
					if reqs, why = r.within(reqs, n.name); why != "" {
						return why, nil
					}
					n.reqs[extra] = reqs
					for _, q := range reqs {
						if why := add(q); why != "" {
							return why, nil
						}
					}
				}
			}
		}
	}
	return "", nil
}

// within keeps the requirements of one list (of owner, "" for the
// project) that apply in the fork. A requirement uv would split the fork
// on is refused.
func (r *uvResolver) within(reqs []uvReq, owner string) ([]uvReq, string) {
	var out []uvReq
	seen := map[string]bool{}
	for _, q := range reqs {
		if r.c.alg.disjoint(q.m, r.fork.m) {
			continue
		}
		if seen[q.name] {
			if owner == "" {
				return nil, q.name + " is required twice"
			}
			return nil, owner + " requires " + q.name + " twice"
		}
		seen[q.name] = true
		// uv forks on a marker that raises the lowest Python, unless the
		// fork already lies within it.
		if lo, _, has := r.c.alg.pythonRange(q.m); has && lowerLess(mvVersion, lo, r.fork.lo) > 0 &&
			r.c.alg.and(r.fork.m, r.c.alg.not(q.m)) != mFalse {
			return nil, "needs a split resolution: " + q.name + " is required on newer Pythons only"
		}
		out = append(out, q)
	}
	return out, ""
}

// requirementsOf are n's requirements for extra ("" for its own).
func (r *uvResolver) requirementsOf(n *uvNode, extra string) ([]uvReq, string) {
	var out []uvReq
	for _, line := range n.requires {
		pr, err := parseRequirement(line)
		if err != nil {
			return nil, n.name + " has a requirement guget does not read"
		}
		extras, rest := splitExtras(pr.marker)
		if strings.Contains(rest, "extra") {
			return nil, n.name + " has a marker guget does not resolve as uv does"
		}
		in := false
		if extra == "" {
			in = len(extras) == 0
		} else {
			for _, e := range extras {
				if normalize(e) == extra {
					in = true
				}
			}
		}
		if !in {
			continue
		}
		s := pr.name
		if len(pr.extras) > 0 {
			s += "[" + strings.Join(pr.extras, ",") + "]"
		}
		s += " " + pr.spec
		if rest != "" {
			s += " ; " + rest
		}
		q, why := r.c.parseReq(s)
		if why != "" {
			return nil, why
		}
		if q.name == n.name {
			if len(q.extras) > 0 {
				return nil, n.name + " requires its own extras"
			}
			continue
		}
		out = append(out, q)
	}
	return out, ""
}

func (r *uvResolver) pages(names []string) ([]*projectPage, error) {
	out := make([]*projectPage, len(names))
	errs := make([]error, len(names))
	var wg sync.WaitGroup
	sem := make(chan struct{}, maxConcurrentFetches)
	for i, name := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			out[i], errs[i] = r.a.page(r.ctx, pageKey{r.index, name})
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (r *uvResolver) readRequires(nodes []*uvNode) error {
	errs := make([]error, len(nodes))
	var wg sync.WaitGroup
	sem := make(chan struct{}, maxConcurrentFetches)
	for i, n := range nodes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			n.requires, errs[i] = r.a.requiresOf(r.ctx, lookupResult{page: n.page, from: r.index}, n.name, n.version)
			n.read = errs[i] == nil
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// choose picks name's version in the fork as uv does: the preferred
// versions first (those of the lock and of earlier forks, the ones whose
// fork meets this one first, the highest first), then the newest the
// requirements known so far allow.
func (r *uvResolver) choose(name string, page *projectPage) (*uvNode, string) {
	specs := r.specs[name]
	var cs []constraint
	for _, q := range specs {
		if q.direct && q.c.explicitPrerelease() {
			return nil, name + " asks for a pre-release"
		}
		cs = append(cs, q.c)
	}
	up, upgraded := r.upgrade[name]
	if upgraded {
		c, err := parseConstraint("==" + up)
		if err != nil {
			return nil, name + " " + up + " is not a version"
		}
		cs = append(cs, c)
	}
	allowed := func(v Version) bool {
		if want, ok := r.only[name]; r.tried[v.String()] || r.only != nil && (!ok || CompareVersions(v, want) != 0) {
			return false
		}
		for _, c := range cs {
			if !c.allows(v) {
				return false
			}
		}
		return true
	}
	// try reports the version's files when the fork can take it; why is
	// set when guget cannot follow uv from here.
	try := func(v Version) (*uvNode, string) {
		// uv keeps a yanked version the lock has, unless it upgrades the
		// package.
		keep := !upgraded && slices.ContainsFunc(r.locked[name], func(p uvPref) bool { return CompareVersions(p.v, v) == 0 })
		if _, yanked := page.yanked[v.String()]; yanked && !keep {
			return nil, ""
		}
		files, why := r.files(name, page, v, keep)
		if why != "" {
			return nil, why
		}
		if len(files.wheels) == 0 && files.sdist == nil {
			return nil, ""
		}
		fit, ok := fitPython(files.requiresPython, r.fork)
		if !ok {
			return nil, name + " " + v.String() + " has a Requires-Python guget does not read"
		}
		switch fit {
		case pythonSplits:
			// uv splits the fork by Python version to take it where it
			// can.
			return nil, "needs a split resolution: " + name + " " + v.String() + " needs a newer Python"
		case pythonAbove:
			return nil, ""
		}
		if below, ok := wheelBelow(files, r.fork.hi); !ok || !below {
			return nil, name + " " + v.String() + " has wheels guget cannot place in the fork"
		}
		return &uvNode{name: name, version: v, page: page, files: files}, ""
	}
	var prefs []uvPref
	if !upgraded {
		prefs = append(prefs, r.locked[name]...)
	}
	prefs = append(prefs, r.earlier[name]...)
	matches := make([]bool, len(prefs))
	for i, p := range prefs {
		matches[i] = !r.c.alg.disjoint(p.marker, r.fork.m)
	}
	order := make([]int, len(prefs))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool {
		a, b := order[i], order[j]
		if matches[a] != matches[b] {
			return matches[a]
		}
		return CompareVersions(prefs[a].v, prefs[b].v) > 0
	})
	for _, i := range order {
		p := prefs[i]
		if !allowed(p.v) {
			continue
		}
		if p.v.IsPrerelease() {
			if p.lock {
				return nil, name + " is locked at a pre-release"
			}
			continue
		}
		n, why := try(p.v)
		if why != "" || n != nil {
			return n, why
		}
		if p.lock && !onIndex(page, p.v) {
			return nil, name + " " + p.v.String() + " is no longer on the index"
		}
	}
	for i := len(page.versions) - 1; i >= 0; i-- {
		v := page.versions[i]
		if !allowed(v) {
			continue
		}
		if v.IsPrerelease() {
			// uv takes a pre-release only when nothing else is allowed or
			// one is asked for; guget leaves both to uv.
			continue
		}
		n, why := try(v)
		if why != "" || n != nil {
			return n, why
		}
	}
	return nil, uvNoVersion + name + " fits"
}

// onIndex reports whether the index still has files of v, yanked ones too.
func onIndex(page *projectPage, v Version) bool {
	for _, f := range page.files {
		if f.version == v.String() {
			return true
		}
	}
	return false
}

// uvFiles are a version's files as uv.lock lists them.
type uvFiles struct {
	sdist  *uvLockDist
	wheels []uvLockDist
	// names are the wheels' file names.
	names          []string
	requiresPython string
}

// files lists version v's sdist and the wheels uv keeps under
// requires-python, yanked ones too with yanked. why is set for a version guget
// cannot list as uv does.
func (r *uvResolver) files(name string, page *projectPage, v Version, yanked bool) (uvFiles, string) {
	var out uvFiles
	first := true
	type wheel struct {
		d    uvLockDist
		name string
	}
	var wheels []wheel
	cutoff := r.limit.cutoffFor(name)
	for _, f := range page.files {
		if f.version != v.String() {
			continue
		}
		// uv compares upload times to the millisecond, and leaves out a
		// file without one.
		if !cutoff.IsZero() && (f.uploaded.IsZero() || f.uploaded.UnixMilli() >= cutoff.UnixMilli()) {
			continue
		}
		if f.yanked && !yanked {
			return out, name + " " + v.String() + " has yanked files"
		}
		if first {
			out.requiresPython, first = f.requiresPython, false
		} else if out.requiresPython != f.requiresPython {
			return out, name + " " + v.String() + " has files for different Pythons"
		}
		d, why := uvDist(f)
		if why != "" {
			return out, name + " " + v.String() + ": " + why
		}
		switch {
		case strings.HasSuffix(f.filename, ".whl"):
			keep, ok := uvKeepsWheelIn(f.filename, r.c.py.floor, r.c.py.maxMinor)
			if !ok {
				return out, name + " has a wheel tag guget does not know: " + f.filename
			}
			if keep {
				wheels = append(wheels, wheel{d, f.filename})
			}
		case strings.HasSuffix(f.filename, ".tar.gz") || strings.HasSuffix(f.filename, ".zip"):
			if out.sdist != nil {
				return out, name + " " + v.String() + " has several source distributions"
			}
			out.sdist = &d
		default:
			return out, name + " " + v.String() + " has a file guget does not lock: " + f.filename
		}
	}
	sort.Slice(wheels, func(i, j int) bool { return path.Base(wheels[i].d.url) < path.Base(wheels[j].d.url) })
	for _, w := range wheels {
		out.wheels = append(out.wheels, w.d)
		out.names = append(out.names, w.name)
	}
	return out, ""
}

func uvDist(f distFile) (uvLockDist, string) {
	if f.url == "" || !plainTOML(f.url) {
		return uvLockDist{}, "a file URL guget does not write"
	}
	for algo := range f.hashes {
		if algo == "sha384" || algo == "sha512" {
			return uvLockDist{}, "a hash guget does not write"
		}
	}
	h := strings.ToLower(f.hashes["sha256"])
	if h == "" {
		return uvLockDist{}, "a file without a sha256"
	}
	d := uvLockDist{url: f.url, hash: "sha256:" + h, size: f.size}
	if !f.uploaded.IsZero() {
		d.uploaded = uvTime(f.uploaded)
	}
	return d, ""
}

// uvTime is an upload time as uv writes it: UTC, to the millisecond,
// trailing zeros dropped.
func uvTime(t time.Time) string {
	t = t.UTC().Truncate(time.Millisecond)
	s := t.Format("2006-01-02T15:04:05")
	if ms := t.Nanosecond() / int(time.Millisecond); ms > 0 {
		s += strings.TrimRight(fmt.Sprintf(".%03d", ms), "0")
	}
	return s + "Z"
}

// uvVertex is one node of uv's resolution graph: a package version (""
// for the project) and a section of it: "" for the package itself, "x:"
// and an extra, "g:" and a group.
type uvVertex struct{ node, section string }

// uvEdge is a requirement in the merged graph: from a vertex to a package
// version, with the extras asked for and the marker of the forks that
// took it.
type uvEdge struct {
	from    uvVertex
	to      string
	name    string
	version Version
	extras  []string
	m       mref
}

// uvGraph merges the forks' resolutions as uv does.
type uvGraph struct {
	c      *uvCtx
	forked bool
	forks  []uvForkEnv
	nodes  map[string]*uvNode
	// versions are the versions of each name, lowest first.
	versions map[string][]Version
	edges    map[string]*uvEdge
	order    []string
	// requested are the extras asked of each package version; brings
	// records, per fork, whether an extra brings in anything.
	requested map[string]map[string]bool
	brings    map[string]map[string][]bool
}

func (g *uvGraph) add(r *uvResolver) string {
	if g.nodes == nil {
		g.nodes, g.versions, g.edges = map[string]*uvNode{}, map[string][]Version{}, map[string]*uvEdge{}
		g.requested, g.brings = map[string]map[string]bool{}, map[string]map[string][]bool{}
	}
	g.forks = append(g.forks, r.fork)
	f := r.fork.m
	edge := func(from uvVertex, q uvReq) {
		to := r.nodes[q.name]
		key := from.node + "\x00" + from.section + "\x00" + to.key()
		m := g.c.alg.and(q.m, f)
		if e := g.edges[key]; e != nil {
			e.m = g.c.alg.or(e.m, m)
			return
		}
		g.edges[key] = &uvEdge{from: from, to: to.key(), name: q.name, version: to.version, extras: q.extras, m: m}
		g.order = append(g.order, key)
	}
	for _, q := range r.roots {
		edge(uvVertex{"", q.section}, q)
	}
	for _, name := range sortedKeys(r.nodes) {
		n := r.nodes[name]
		k := n.key()
		if g.nodes[k] == nil {
			g.nodes[k] = n
			g.versions[name] = append(g.versions[name], n.version)
			slices.SortFunc(g.versions[name], CompareVersions)
			g.requested[k], g.brings[k] = map[string]bool{}, map[string][]bool{}
		}
		for _, extra := range sortedKeys(n.reqs) {
			sec := ""
			if extra != "" {
				sec = "x:" + extra
				g.requested[k][extra] = true
				g.brings[k][extra] = append(g.brings[k][extra], len(n.reqs[extra]) > 0)
			}
			for _, q := range n.reqs[extra] {
				edge(uvVertex{k, sec}, q)
			}
		}
	}
	return ""
}

// reach is the marker under which each vertex is in the graph: the
// project's are the union of the forks (true for a lock without forks),
// and a requirement carries its parent's on along its edge.
func (g *uvGraph) reach(roots []uvVertex) map[uvVertex]mref {
	a := g.c.alg
	top := mTrue
	if g.forked {
		top = mFalse
		for _, f := range g.forks {
			top = a.or(top, f.m)
		}
	}
	out := map[uvVertex]mref{}
	from := map[uvVertex][]*uvEdge{}
	for _, k := range g.order {
		e := g.edges[k]
		from[e.from] = append(from[e.from], e)
	}
	queue := slices.Clone(roots)
	for _, v := range roots {
		out[v] = top
	}
	for len(queue) > 0 {
		v := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		for _, e := range from[v] {
			m := a.and(e.m, out[v])
			targets := []uvVertex{{e.to, ""}}
			for _, x := range e.extras {
				targets = append(targets, uvVertex{e.to, "x:" + x})
			}
			for _, t := range targets {
				old, seen := out[t]
				next := m
				if seen {
					next = a.or(m, old)
				}
				if !seen || next != old {
					out[t] = next
					queue = append(queue, t)
				}
			}
		}
	}
	return out
}

// lock is the new uv.lock: out's header, the project's entry with its
// dependency lists, and every package version of the graph.
func (g *uvGraph) lock(out *uvLockFile, rootEntry *uvLockEntry, proj *uvManifest, registry string) (*uvLockFile, string) {
	a, c := g.c.alg, g.c
	// An extra that brings in nothing in every fork is left off every
	// edge to it. One that brings in packages in some forks keeps its
	// edges in all of them.
	empty := map[string]map[string]bool{}
	for k, extras := range g.brings {
		for x, list := range extras {
			if !slices.Contains(list, true) {
				name := g.nodes[k].name
				if empty[name] == nil {
					empty[name] = map[string]bool{}
				}
				empty[name][x] = true
			}
		}
	}
	for name, vs := range g.versions {
		if len(vs) > 1 && empty[name] != nil {
			return nil, "needs a split resolution: an empty extra of " + name + ", locked at several versions"
		}
	}
	roots := []uvVertex{{"", ""}}
	for _, x := range proj.extras {
		roots = append(roots, uvVertex{"", "x:" + x.name})
	}
	for _, gr := range proj.groups {
		roots = append(roots, uvVertex{"", "g:" + gr.name})
	}
	reach := g.reach(roots)
	// uv drops what no environment reaches: a package required only
	// where its parent is never installed.
	alive := func(k string) bool {
		m, ok := reach[uvVertex{k, ""}]
		return ok && m != mFalse
	}
	for k, n := range g.nodes {
		if alive(k) {
			for x := range g.requested[k] {
				if m, ok := reach[uvVertex{k, "x:" + x}]; !ok || m == mFalse {
					return nil, "needs a split resolution: " + n.name + "[" + x + "] is reached nowhere"
				}
			}
			continue
		}
		delete(g.nodes, k)
		g.versions[n.name] = slices.DeleteFunc(g.versions[n.name], func(v Version) bool { return CompareVersions(v, n.version) == 0 })
	}
	envMarker := c.pyNode
	if g.forked {
		envMarker = mFalse
		for _, f := range g.forks {
			envMarker = a.or(envMarker, f.m)
		}
		for _, f := range g.forks {
			if s := c.show(f.m); s != "" {
				out.forks = append(out.forks, s)
			}
		}
	}
	env := c.simp(envMarker)
	byFrom := map[uvVertex][]*uvEdge{}
	for _, k := range g.order {
		e := g.edges[k]
		byFrom[e.from] = append(byFrom[e.from], e)
	}
	deps := func(v uvVertex) ([]uvLockDepEntry, string) {
		parent := c.simp(reach[v])
		var list []uvLockDepEntry
		var versions []Version
		for _, e := range byFrom[v] {
			if g.nodes[e.to] == nil {
				continue
			}
			s := c.simp(a.restrict(c.simp(e.m), parent))
			s = a.and(s, env)
			d := uvLockDepEntry{name: e.name, marker: a.str(a.restrict(s, env))}
			for _, x := range e.extras {
				if !empty[e.name][x] {
					d.extras = append(d.extras, x)
				}
			}
			if len(g.versions[e.name]) > 1 {
				d.version, d.registry = e.version.String(), registry
			}
			list = append(list, d)
			versions = append(versions, e.version)
		}
		idx := make([]int, len(list))
		for i := range idx {
			idx[i] = i
		}
		cmp := func(i, j int) int {
			if list[i].name != list[j].name {
				return strings.Compare(list[i].name, list[j].name)
			}
			if c := CompareVersions(versions[i], versions[j]); c != 0 {
				return c
			}
			return slices.Compare(list[i].extras, list[j].extras)
		}
		slices.SortFunc(idx, cmp)
		sorted := make([]uvLockDepEntry, len(list))
		for i, j := range idx {
			if i > 0 && cmp(idx[i-1], j) == 0 {
				return nil, list[j].name + " is required twice under different markers"
			}
			sorted[i] = list[j]
		}
		return sorted, ""
	}
	var why string
	if rootEntry.deps, why = deps(uvVertex{"", ""}); why != "" {
		return nil, why
	}
	for _, x := range proj.extras {
		d, why := deps(uvVertex{"", "x:" + x.name})
		if why != "" {
			return nil, why
		}
		if len(d) > 0 {
			rootEntry.optional = append(rootEntry.optional, uvLockGroup{x.name, d})
		}
	}
	sort.Slice(rootEntry.optional, func(i, j int) bool { return rootEntry.optional[i].name < rootEntry.optional[j].name })
	for _, gr := range proj.groups {
		d, why := deps(uvVertex{"", "g:" + gr.name})
		if why != "" {
			return nil, why
		}
		if len(d) > 0 {
			rootEntry.dev = append(rootEntry.dev, uvLockGroup{gr.name, d})
		}
	}
	out.packages = append(out.packages, rootEntry)
	type entry struct {
		e *uvLockEntry
		v Version
	}
	var entries []entry
	for _, k := range sortedKeys(g.nodes) {
		n := g.nodes[k]
		r := reach[uvVertex{k, ""}]
		e := &uvLockEntry{name: n.name, version: n.version.String(), sourceKind: "registry", source: registry, sdist: n.files.sdist}
		if len(g.versions[n.name]) > 1 {
			seen := map[string]bool{}
			for _, f := range g.forks {
				if a.disjoint(f.m, r) {
					continue
				}
				if s := c.show(f.m); s != "" && !seen[s] {
					seen[s] = true
					e.forks = append(e.forks, s)
				}
			}
		}
		if e.deps, why = deps(uvVertex{k, ""}); why != "" {
			return nil, why
		}
		for _, x := range sortedKeys(g.requested[k]) {
			if empty[n.name][x] {
				continue
			}
			d, why := deps(uvVertex{k, "x:" + x})
			if why != "" {
				return nil, why
			}
			e.optional = append(e.optional, uvLockGroup{x, d})
		}
		entries = append(entries, entry{e, n.version})
	}
	if a.mixed {
		return nil, "markers pair platform values uv rules out together"
	}
	// The wheel filter tests uv's platform markers, which pair such
	// values on purpose.
	for _, x := range entries {
		k := x.e.name + "@" + x.v.String()
		n := g.nodes[k]
		for i, w := range n.files.wheels {
			keep, ok := c.wheelReachable(n.files.names[i], reach[uvVertex{k, ""}])
			if !ok {
				return nil, n.name + " has wheels guget cannot place by platform"
			}
			if keep {
				x.e.wheels = append(x.e.wheels, w)
			}
		}
	}
	slices.SortStableFunc(entries, func(x, y entry) int {
		if x.e.name != y.e.name {
			return strings.Compare(x.e.name, y.e.name)
		}
		return CompareVersions(x.v, y.v)
	})
	for _, x := range entries {
		out.packages = append(out.packages, x.e)
	}
	sort.SliceStable(out.packages, func(i, j int) bool { return out.packages[i].name < out.packages[j].name })
	return out, ""
}

// dropEmptyExtras takes the extras in empty off the dependency entries
// of pkgs. uv records an extra on an edge only when the extra brings in
// a package, so coverage[toml] under requires-python >=3.11 is written
// { name = "coverage" }. [package.metadata] keeps the extras as declared.
func dropEmptyExtras(pkgs []*uvLockEntry, empty map[string]map[string]bool) {
	if len(empty) == 0 {
		return
	}
	fix := func(deps []uvLockDepEntry) {
		for i := range deps {
			drop := empty[deps[i].name]
			if drop == nil {
				continue
			}
			var keep []string
			for _, x := range deps[i].extras {
				if !drop[x] {
					keep = append(keep, x)
				}
			}
			deps[i].extras = keep
		}
	}
	for _, p := range pkgs {
		fix(p.deps)
		for _, g := range p.optional {
			fix(g.deps)
		}
		for _, g := range p.dev {
			fix(g.deps)
		}
	}
}

// requiresPythonWhy is why a lock writer leaves a project whose
// requires-python is not of the forms it reads.
func requiresPythonWhy(spec, forms string) string {
	if strings.TrimSpace(spec) == "" {
		return "the project sets no requires-python"
	}
	return "requires-python " + spec + " is a form guget does not read; it reads " + forms
}
