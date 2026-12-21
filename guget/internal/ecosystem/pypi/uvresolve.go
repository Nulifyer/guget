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
// resolved again from the index, the locked versions kept where the
// requirements still allow them (uv's preferences), a Refresh move as uv
// lock --upgrade-package name==version, and the file lists read from the
// index again. It covers one project (no workspace) whose packages come
// from one index, with markers uv writes as they are, and refuses the rest.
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
	// uv writes requires-python without spaces: ">= 3.11" is ">=3.11".
	if strings.Join(strings.Fields(proj.requiresPython), "") != old.requiresPython {
		return nil, nil, false, "requires-python changed since uv.lock was written", nil
	}
	python, ok := uvRequiresPythonFloor(proj.requiresPython)
	if !ok {
		return nil, nil, false, "requires-python " + proj.requiresPython + " is not >=X.Y", nil
	}
	var root *uvLockEntry
	registry := ""
	locked := map[string]string{}
	for _, p := range old.packages {
		switch p.sourceKind {
		case "registry":
			if registry != "" && registry != p.source {
				return nil, nil, false, "uv.lock takes packages from several indexes", nil
			}
			registry = p.source
			if _, dup := locked[p.name]; dup {
				return nil, nil, false, "uv.lock has several versions of " + p.name, nil
			}
			locked[p.name] = p.version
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
	index, why := a.uvLockIndex(manifest, registry)
	if why != "" {
		return nil, nil, false, why, nil
	}
	r := &uvResolver{a: a, ctx: ctx, index: index, python: python, locked: locked,
		upgrade: map[string]string{}, nodes: map[string]*uvNode{}}
	for _, m := range moves {
		if m.Refresh {
			r.upgrade[normalize(m.Name)] = m.Version
		}
	}
	rootReqs, why := proj.allRequirements(&python)
	if why != "" {
		return nil, nil, false, why, nil
	}
	for name := range r.upgrade {
		if _, ok := locked[name]; !ok {
			return nil, nil, false, name + " is not in uv.lock", nil
		}
	}
	why, err = r.resolve(rootReqs)
	if err != nil || why != "" {
		return nil, nil, false, why, err
	}
	out := &uvLockFile{version: old.version, revision: 5, requiresPython: old.requiresPython}
	rootEntry, why := proj.lockEntry(root, &python)
	if why != "" {
		return nil, nil, false, why, nil
	}
	out.packages = append(out.packages, rootEntry)
	for _, n := range r.nodes {
		e, why := r.entry(n, registry)
		if why != "" {
			return nil, nil, false, why, nil
		}
		out.packages = append(out.packages, e)
	}
	dropEmptyExtras(out.packages, r.emptyExtras)
	sort.Slice(out.packages, func(i, j int) bool { return out.packages[i].name < out.packages[j].name })
	var held []string
	for name, v := range r.upgrade {
		if n := r.nodes[name]; n == nil {
			held = append(held, fmt.Sprintf("%s stays out of uv.lock: nothing requires it now", name))
		} else if n.version.String() != v {
			held = append(held, fmt.Sprintf("%s stays at %s: uv lock picks it", name, n.version.String()))
		}
	}
	sort.Strings(held)
	return []byte(renderUVLock(out)), held, true, "", nil
}

// uvLockIndex is the index URL guget asks for uv.lock's packages:
// registry, which must be the one index the project resolves from.
func (a *Adapter) uvLockIndex(manifest, registry string) (string, string) {
	a.mu.Lock()
	refs, loaded := a.plans[manifest]
	rules := a.rules[manifest]
	a.mu.Unlock()
	if !loaded {
		return "", "the project is not loaded"
	}
	if !rules.limit.cutoff.IsZero() || len(rules.limit.packages) > 0 {
		return "", "uv's exclude-newer is set"
	}
	var urls []string
	for _, ref := range refs {
		if !ref.explicit {
			urls = append(urls, ref.url)
		}
	}
	if len(urls) != 1 || len(refs) != 1 {
		return "", "the project resolves from several indexes"
	}
	if registry == "" {
		return cleanIndex(urls[0]), ""
	}
	if strings.TrimSuffix(cleanIndex(urls[0]), "/") != strings.TrimSuffix(cleanIndex(registry), "/") {
		return "", "uv.lock was resolved from another index"
	}
	return cleanIndex(urls[0]), ""
}

// uvManifest is what uv reads from pyproject.toml to lock it.
type uvManifest struct {
	name, version, requiresPython string
	deps                          []string
	extras                        []uvNamedList // [project.optional-dependencies], as declared
	groups                        []uvNamedList // [dependency-groups], sorted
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
			case "package", "managed":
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
	// marker is uv's simplified marker for the lock's dependency lists.
	marker string
	// direct marks the project's own requirement.
	direct bool
}

// parseUVReq reads one requirement string. applies is false when no
// supported Python meets its marker.
func parseUVReq(s string, python *Version) (uvReq, bool, string) {
	r, err := parseRequirement(s)
	if err != nil {
		return uvReq{}, false, err.Error()
	}
	if r.url != "" {
		return uvReq{}, false, r.name + " comes from a URL"
	}
	q := uvReq{name: normalize(r.name), spec: r.spec}
	for _, e := range r.extras {
		q.extras = append(q.extras, normalize(e))
	}
	sort.Strings(q.extras)
	if q.c, err = parseConstraint(r.spec); err != nil {
		return uvReq{}, false, fmt.Sprintf("%s has a specifier guget does not read", r.name)
	}
	if _, ok := uvSpecifier(r.spec); !ok {
		return uvReq{}, false, fmt.Sprintf("%s has a specifier guget does not write as uv does", r.name)
	}
	marker, applies, ok := uvMarker(r.marker, python)
	if !ok {
		return uvReq{}, false, fmt.Sprintf("%s has a marker guget does not resolve as uv does", r.name)
	}
	q.marker = marker
	return q, applies, ""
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
// extra, and every group, which uv lock resolves together.
func (p *uvManifest) allRequirements(python *Version) ([]uvReq, string) {
	var out []uvReq
	lists := [][]string{p.deps}
	for _, e := range p.extras {
		lists = append(lists, e.reqs)
	}
	for _, g := range p.groups {
		lists = append(lists, g.reqs)
	}
	for _, list := range lists {
		for _, s := range list {
			q, applies, why := parseUVReq(s, python)
			if why != "" {
				return nil, why
			}
			if q.name == normalize(p.name) {
				return nil, "the project requires itself"
			}
			if applies {
				q.direct = true
				out = append(out, q)
			}
		}
	}
	return out, ""
}

// depEntries are the lock's dependency entries for reqs.
func depEntries(reqs []string, python *Version) ([]uvLockDepEntry, string) {
	var out []uvLockDepEntry
	seen := map[string]bool{}
	for _, s := range reqs {
		q, applies, why := parseUVReq(s, python)
		if why != "" {
			return nil, why
		}
		if !applies {
			continue
		}
		if seen[q.name] {
			return nil, q.name + " is required twice"
		}
		seen[q.name] = true
		out = append(out, uvLockDepEntry{name: q.name, extras: q.extras, marker: q.marker})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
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

// lockEntry is the project's own [[package]].
func (p *uvManifest) lockEntry(old *uvLockEntry, python *Version) (*uvLockEntry, string) {
	e := &uvLockEntry{name: old.name, version: old.version, sourceKind: old.sourceKind, source: old.source, meta: &uvLockMeta{}}
	var why string
	if e.deps, why = depEntries(p.deps, python); why != "" {
		return nil, why
	}
	var all []uvLockReq
	reqs, why := metaReqs(p.deps, "")
	if why != "" {
		return nil, why
	}
	all = append(all, reqs...)
	for _, x := range p.extras {
		deps, why := depEntries(x.reqs, python)
		if why != "" {
			return nil, why
		}
		if len(deps) > 0 {
			e.optional = append(e.optional, uvLockGroup{x.name, deps})
		}
		reqs, why := metaReqs(x.reqs, x.name)
		if why != "" {
			return nil, why
		}
		all = append(all, reqs...)
		e.meta.providesExtra = append(e.meta.providesExtra, x.name)
	}
	sort.Slice(e.optional, func(i, j int) bool { return e.optional[i].name < e.optional[j].name })
	e.meta.hasProvides = len(p.extras) > 0
	// uv orders requires-dist by name, then extras, then marker: the
	// same name twice is written only when the extras tell them apart.
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].name != all[j].name {
			return all[i].name < all[j].name
		}
		return slices.Compare(all[i].extras, all[j].extras) < 0
	})
	for i := 1; i < len(all); i++ {
		if all[i].name == all[i-1].name && slices.Equal(all[i].extras, all[i-1].extras) {
			return nil, all[i].name + " is required twice"
		}
	}
	e.meta.requiresDist = all
	for _, g := range p.groups {
		deps, why := depEntries(g.reqs, python)
		if why != "" {
			return nil, why
		}
		if len(deps) > 0 {
			e.dev = append(e.dev, uvLockGroup{g.name, deps})
		}
		reqs, why := metaReqs(g.reqs, "")
		if why != "" {
			return nil, why
		}
		e.meta.requiresDev = append(e.meta.requiresDev, uvLockReqGroup{g.name, reqs})
	}
	return e, ""
}

// uvNode is one resolved package.
type uvNode struct {
	name    string
	version Version
	page    *projectPage
	// requires are its Requires-Dist, read once chosen.
	requires []string
	read     bool
	// extras are the extras something requires of it.
	extras map[string]bool
	// applied are the extras whose requirements are in the resolution.
	applied map[string]bool
}

// uvResolver resolves as uv lock does with the old lock as preferences,
// one layer of newly required packages at a time. It never backtracks:
// a requirement that rules out a version already picked ends with a
// refusal.
type uvResolver struct {
	a       *Adapter
	ctx     context.Context
	index   string
	python  Version
	locked  map[string]string
	upgrade map[string]string

	mu    sync.Mutex
	nodes map[string]*uvNode
	// specs are every requirement on each name.
	specs map[string][]uvReq
	// emptyExtras are the extras of each package that require nothing
	// on the project's Pythons, which entry finds.
	emptyExtras map[string]map[string]bool
}

func (r *uvResolver) resolve(roots []uvReq) (string, error) {
	r.specs = map[string][]uvReq{}
	pending := map[string]bool{}
	add := func(q uvReq) string {
		r.specs[q.name] = append(r.specs[q.name], q)
		if n := r.nodes[q.name]; n != nil {
			if !q.c.allows(n.version) {
				return "needs a full resolution: " + q.name + " " + n.version.String() + " is ruled out later"
			}
			for _, e := range q.extras {
				n.extras[e] = true
			}
			return ""
		}
		pending[q.name] = true
		return ""
	}
	for _, q := range roots {
		if why := add(q); why != "" {
			return why, nil
		}
	}
	for len(pending) > 0 {
		names := make([]string, 0, len(pending))
		for n := range pending {
			names = append(names, n)
		}
		sort.Strings(names)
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
			keys := make([]string, 0, len(r.nodes))
			for k := range r.nodes {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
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

// requirementsOf are n's requirements that apply for extra ("" for its
// own), with markers as the lock writes them.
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
		q, applies, why := parseUVReq(s, &r.python)
		if why != "" {
			return nil, why
		}
		if q.name == n.name {
			if len(q.extras) > 0 {
				return nil, n.name + " requires its own extras"
			}
			continue
		}
		if applies {
			out = append(out, q)
		}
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

// choose picks name's version as uv does: the locked one when every
// requirement known so far allows it, else the newest they allow.
func (r *uvResolver) choose(name string, page *projectPage) (*uvNode, string) {
	specs := r.specs[name]
	var cs []constraint
	for _, q := range specs {
		if q.direct && q.c.explicitPrerelease() {
			return nil, name + " asks for a pre-release"
		}
		cs = append(cs, q.c)
	}
	if v, ok := r.upgrade[name]; ok {
		c, err := parseConstraint("==" + v)
		if err != nil {
			return nil, name + " " + v + " is not a version"
		}
		cs = append(cs, c)
	}
	allowed := func(v Version) bool {
		for _, c := range cs {
			if !c.allows(v) {
				return false
			}
		}
		return true
	}
	usable := func(v Version) (bool, string) {
		if _, yanked := page.yanked[v.String()]; yanked {
			return false, ""
		}
		files, why := r.files(name, page, v)
		if why != "" {
			return false, why
		}
		if files.newerPython {
			// uv splits the resolution by Python version to take it
			// where it can.
			return false, "needs a split resolution: " + name + " " + v.String() + " needs a newer Python"
		}
		return len(files.wheels) > 0 || files.sdist != nil, ""
	}
	if pref, ok := r.locked[name]; ok && r.upgrade[name] == "" {
		if v, err := ParseVersion(pref); err == nil && allowed(v) {
			if v.IsPrerelease() {
				return nil, name + " is locked at a pre-release"
			}
			ok, why := usable(v)
			if why != "" {
				return nil, why
			}
			if ok {
				return &uvNode{name: name, version: v, page: page}, ""
			}
			return nil, name + " " + pref + " is no longer on the index"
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
		ok, why := usable(v)
		if why != "" {
			return nil, why
		}
		if ok {
			return &uvNode{name: name, version: v, page: page}, ""
		}
	}
	return nil, "needs a full resolution: no version of " + name + " fits"
}

// uvFiles are a version's files as uv.lock lists them.
type uvFiles struct {
	sdist  *uvLockDist
	wheels []uvLockDist
	// newerPython is set when the files need a newer Python than the
	// project's lowest.
	newerPython bool
}

// files lists version v's sdist and the wheels uv keeps. why is set for a
// version guget cannot list as uv does.
func (r *uvResolver) files(name string, page *projectPage, v Version) (uvFiles, string) {
	var out uvFiles
	rp, first := "", true
	for _, f := range page.files {
		if f.version != v.String() {
			continue
		}
		if f.yanked {
			return out, name + " " + v.String() + " has yanked files"
		}
		if first {
			rp, first = f.requiresPython, false
		} else if rp != f.requiresPython {
			return out, name + " " + v.String() + " has files for different Pythons"
		}
		d, why := uvDist(f)
		if why != "" {
			return out, name + " " + v.String() + ": " + why
		}
		switch {
		case strings.HasSuffix(f.filename, ".whl"):
			keep, ok := uvKeepsWheel(f.filename, r.python)
			if !ok {
				return out, name + " has a wheel tag guget does not know: " + f.filename
			}
			if keep {
				out.wheels = append(out.wheels, d)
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
	if !first {
		supports, ok := fileSupports(rp, r.python)
		if !ok {
			return out, name + " " + v.String() + " has a Requires-Python guget does not read"
		}
		if !supports {
			return uvFiles{newerPython: true}, ""
		}
	}
	sort.Slice(out.wheels, func(i, j int) bool { return path.Base(out.wheels[i].url) < path.Base(out.wheels[j].url) })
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

// entry is n's [[package]].
func (r *uvResolver) entry(n *uvNode, registry string) (*uvLockEntry, string) {
	files, why := r.files(n.name, n.page, n.version)
	if why != "" {
		return nil, why
	}
	e := &uvLockEntry{name: n.name, version: n.version.String(), sourceKind: "registry", source: registry, sdist: files.sdist, wheels: files.wheels}
	deps, why := r.requirementsOf(n, "")
	if why != "" {
		return nil, why
	}
	if e.deps, why = lockDeps(deps); why != "" {
		return nil, why
	}
	var extras []string
	for x := range n.extras {
		extras = append(extras, x)
	}
	sort.Strings(extras)
	for _, x := range extras {
		reqs, why := r.requirementsOf(n, x)
		if why != "" {
			return nil, why
		}
		deps, why := lockDeps(reqs)
		if why != "" {
			return nil, why
		}
		if len(deps) == 0 {
			// Nothing the extra asks for applies to the project's
			// Pythons: uv writes no entry for it and leaves it off
			// every edge (see dropEmptyExtras).
			if r.emptyExtras == nil {
				r.emptyExtras = map[string]map[string]bool{}
			}
			if r.emptyExtras[n.name] == nil {
				r.emptyExtras[n.name] = map[string]bool{}
			}
			r.emptyExtras[n.name][x] = true
			continue
		}
		e.optional = append(e.optional, uvLockGroup{x, deps})
	}
	return e, ""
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

func lockDeps(reqs []uvReq) ([]uvLockDepEntry, string) {
	var out []uvLockDepEntry
	seen := map[string]bool{}
	for _, q := range reqs {
		if seen[q.name] {
			return nil, q.name + " is required twice by one package"
		}
		seen[q.name] = true
		out = append(out, uvLockDepEntry{name: q.name, extras: q.extras, marker: q.marker})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out, ""
}
