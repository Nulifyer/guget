// Package pnpmlock writes pnpm-lock.yaml (lockfile version 9.0, as pnpm 10
// and 11 write it) after an edit, as pnpm install --lockfile-only would:
// the parts the edit leaves alone stay as they are, what it changes is
// resolved as pnpm resolves it, and peer dependencies are resolved again
// over the whole graph (peers.go). What it does not reproduce exactly it
// refuses with ErrUnsupported.
package pnpmlock

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// ErrUnsupported marks a change the writer does not write as pnpm would;
// the error says why.
var ErrUnsupported = errors.New("pnpm-lock.yaml is left to pnpm")

func unsupported(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrUnsupported}, args...)...)
}

// Project is one project of the workspace: its directory relative to the
// lockfile ("." for the root) and its package.json.
type Project struct {
	Dir      string
	Manifest []byte
}

// Input is a lockfile and the workspace as it is after an edit.
type Input struct {
	Lockfile []byte
	Projects []Project
	// Catalogs are the workspace's catalogs: name ("default" for the
	// catalog key) to package to spec.
	Catalogs map[string]map[string]string
	// Overrides are the overrides pnpm reads, in their order.
	Overrides []Override
	// Pins move a project's own dependency on a name to a version its
	// spec allows, as pnpm add name@version does.
	Pins map[string]string
	// Picked are Pins of one project, by its Dir: pnpm add in that project
	// leaves the others. A catalog or an override gives every project that
	// takes the version from it the pin.
	Picked map[string]map[string]string
	// Major is the pnpm major that writes the lockfile.
	Major int
	// Version is the exact pnpm version that writes it, when the project
	// pins one; "" when it does not.
	Version string
	// LinkWorkspace is set when pnpm links a project's dependency on a
	// workspace project's name to that project (link-workspace-packages).
	LinkWorkspace bool
	// IgnoreCompat is set when pnpm adds nothing to the packages of
	// compat.json (ignoreCompatibilityDb).
	IgnoreCompat bool
	// StrictPeers is set when pnpm's install fails over a peer that a
	// package outside its range provides (strictPeerDependencies).
	StrictPeers bool
}

// since reports whether release or a later one of major writes the
// lockfile, or one of major the project does not pin exactly.
func (in Input) since(major int, release string) bool {
	if in.Major != major {
		return false
	}
	v, ok := parseVersion(in.Version)
	return !ok || int(v.Major) != major || npmsemver.Compare(v, npmsemver.MustParse(release)) >= 0
}

// namesCyclesLast reports whether pnpm names a cycle of peers once it has
// resolved every project (nameCycles).
func (in Input) namesCyclesLast() bool {
	return in.since(11, "11.28.12") || in.since(12, "12.21.0")
}

// lightLock reports whether pnpm weighs the versions the lockfile has below
// all others, as pnpm 11 does since 11.28.7; before, it weighs them highest.
func (in Input) lightLock() bool {
	return in.since(11, "11.28.7")
}

// heavyLock reports whether pnpm 11 before 11.28.7 writes the lockfile.
func (in Input) heavyLock() bool {
	return in.Major == 11 && !in.lightLock()
}

// lockWeight is what a version the lockfile has weighs.
func (b *builder) lockWeight() int {
	if b.in.heavyLock() {
		return 1_000_000
	}
	return 1
}

// Override is one overrides entry: a selector ("name", "parent>name")
// and the spec it sets.
type Override struct {
	Key, Spec string
}

// Result is the lockfile written.
type Result struct {
	Lockfile []byte
	Changed  bool
	Held     []string
	// Rebuilt are the packages whose old entry the edit ruled out.
	Rebuilt []string
}

// directWeight and resolvedWeight are what a project's own dependency and
// one resolved above weigh.
func (b *builder) directWeight() int {
	if b.in.lightLock() {
		return 1_000_000
	}
	return 1000
}

func (b *builder) resolvedWeight() int {
	if b.in.lightLock() {
		return 1000
	}
	return 1
}

// prefer adds s to p: pnpm 11 adds up what a version weighs since 11.28.0,
// the others keep the first.
func (b *builder) prefer(p *prefs, key string, s selector) {
	if b.in.since(11, "11.28.0") {
		p.raise(key, s)
		return
	}
	p.add(key, s)
}

type selector struct {
	kind   string
	weight int
}

// prefs are the preferred versions of one package name: selector to its
// kind and weight, in the order they were added.
type prefs struct {
	keys []string
	sel  map[string]selector
}

func (p *prefs) add(key string, s selector) {
	if p.sel == nil {
		p.sel = map[string]selector{}
	}
	if _, ok := p.sel[key]; ok {
		return
	}
	p.keys = append(p.keys, key)
	p.sel[key] = s
}

// raise adds s to what key weighs already, as pnpm 11 does.
func (p *prefs) raise(key string, s selector) {
	if old, ok := p.sel[key]; ok {
		p.sel[key] = selector{s.kind, old.weight + s.weight}
		return
	}
	p.add(key, s)
}

func (p *prefs) clone() *prefs {
	if p == nil {
		return &prefs{}
	}
	return &prefs{keys: slices.Clone(p.keys), sel: maps.Clone(p.sel)}
}

// scope is the preferred versions a level of the tree passes to the
// level below: its parent's, with versions added.
type scope struct {
	parent *scope
	adds   map[string]map[string]selector // name -> version -> selector
	order  map[string][]string
	names  map[string]bool // the aliases of the level
}

func (s *scope) name(alias string) {
	if s.names == nil {
		s.names = map[string]bool{}
	}
	s.names[alias] = true
}

func (s *scope) with(name, version string, sel selector) {
	if s.adds == nil {
		s.adds = map[string]map[string]selector{}
		s.order = map[string][]string{}
	}
	if s.adds[name] == nil {
		s.adds[name] = map[string]selector{}
	}
	if _, ok := s.adds[name][version]; ok {
		return
	}
	s.adds[name][version] = sel
	s.order[name] = append(s.order[name], version)
}

// manifest is the part of a package.json the writer reads.
type manifest struct {
	Name                 string            `json:"name"`
	Version              string            `json:"version"`
	Dependencies         map[string]string `json:"dependencies"`
	DevDependencies      map[string]string `json:"devDependencies"`
	OptionalDependencies map[string]string `json:"optionalDependencies"`
	PeerDependencies     map[string]string `json:"peerDependencies"`
	DependenciesMeta     json.RawMessage   `json:"dependenciesMeta"`
	PublishConfig        struct {
		Directory string `json:"directory"`
	} `json:"publishConfig"`
}

var sections = []string{"dependencies", "devDependencies", "optionalDependencies"}

func (m *manifest) section(name string) map[string]string {
	switch name {
	case "dependencies":
		return m.Dependencies
	case "devDependencies":
		return m.DevDependencies
	}
	return m.OptionalDependencies
}

// gnode is a package in the new tree.
type gnode struct {
	depPath, name, version string
	old                    *Node // its snapshot in the lockfile read, if any
	pkg                    *Node // its packages entry, when new
	// children are the dependencies it was given, once decided.
	children []child
	decided  bool
	// how its children were decided, to compare with other ways of
	// reaching it: kept from the lockfile, or resolved.
	fresh bool
	// unsure is a dependency pnpm 12 picks otherwise when it reaches the
	// package through its lockfile entry first.
	unsure string
}

type child struct {
	alias, depPath string
	optional       bool
}

// edge is a dependency as one package (or project) declares it.
type edge struct {
	alias, spec string
	optional    bool
}

type builder struct {
	ctx  context.Context
	reg  Registry
	in   Input
	lf   *Node
	snap *Node // snapshots read
	pkgs *Node // packages read

	static map[string]*prefs            // by name
	own    map[string]map[string]*prefs // by project, for pnpm 12
	ids    []string                     // the projects' ids, in order

	// overrides are the overrides pnpm reads now, oldOverrides those the
	// lockfile records; changedOverrides the names whose override differs.
	overrides, oldOverrides map[string]string
	changedOverrides        map[string]bool
	// exact, several and often are for prefsKey: the names it counts for,
	// those with several versions on a path, and with one often.
	exact, several, often map[string]bool

	mu         sync.Mutex
	ahead      sync.WaitGroup // lookahead fetches still running
	aheadSem   chan struct{}  // bounds them at maxAhead
	packuments map[string]*packumentResult
	deprecated map[string]*deprecationsResult
	manifests  map[string]*manifestResult

	nodes map[string]*gnode
	// visits are the dependencies of each package as the walk reached them,
	// the projects' own under the zero visited.
	visits map[visited][]visited
	// updated are the names pnpm resolves again wherever it meets them:
	// the names it resolved afresh (direct[i] for project i's own).
	updated map[string]bool
	direct  []map[string]bool
	// moved are the packages those are now.
	moved map[string]bool
	// resolves is set when a project's own dependency is added or changes
	// to a version the lockfile does not have yet.
	resolves bool
	// reread and reused are the packages pnpm 12 reads again and those it
	// reuses, by package id (markReread); wholesale is set when a catalog
	// or override changes.
	reread, reused map[string]bool
	wholesale      bool
	// edges are how each package is reached, by package id.
	edges map[string]edgeKinds
	// scoped are the names a package lists as an optional peer and as a
	// dependency: which of the two depends on what is above it.
	// scopedMore is set when the round found another.
	scoped     map[string]bool
	scopedMore bool
	// peers is what the lockfile read says of peers.
	peers *oldPeers
	// hoists are the missing peers the walk resolves for each project: the
	// lockfile's, then those pnpm installs instead.
	hoists map[string]map[string][2]string
	// rebuilt are the missing peers that made way for another version.
	rebuilt []string
}

type packumentResult struct {
	once sync.Once
	doc  *Packument
	err  error
}

type manifestResult struct {
	once sync.Once
	m    *Manifest
	err  error
}

// Build writes the lockfile in.Lockfile again for the projects as they are
// now, resolving what changed with reg.
func Build(ctx context.Context, reg Registry, in Input) (*Result, error) {
	if in.Major < 9 || in.Major > 12 {
		// Another pnpm is not compared with yet.
		return nil, unsupported("pnpm %d is not covered (only pnpm 9 to 12)", in.Major)
	}
	switch in.Major {
	case 9:
		if why := pnpm9Covered(in.Version); why != "" {
			return nil, unsupported("%s", why)
		}
		if why := catalogs9(in.Version, in.Catalogs); why != "" {
			return nil, unsupported("%s", why)
		}
	case 12:
		if why := pnpm12Covered(in.Version); why != "" {
			return nil, unsupported("%s", why)
		}
	}
	if err := in.compatProjects(); err != nil {
		return nil, err
	}
	env, main := SplitEnv(in.Lockfile)
	if env == nil {
		if in.Major == 9 {
			return build9(ctx, reg, in)
		}
		return build(ctx, reg, in)
	}
	if err := checkEnv(env, in); err != nil {
		return nil, err
	}
	full := in.Lockfile
	in.Lockfile = main
	res, err := build(ctx, reg, in)
	if err != nil {
		return nil, err
	}
	data := append(slices.Clip(env), res.Lockfile...)
	return &Result{Lockfile: data, Changed: string(data) != string(full), Held: res.Held, Rebuilt: res.Rebuilt}, nil
}

// build is Build on the lockfile document itself.
func build(ctx context.Context, reg Registry, in Input) (*Result, error) {
	lf, err := Parse(in.Lockfile)
	if err != nil {
		return nil, unsupported("%v", err)
	}
	if v := lf.Get("lockfileVersion"); v == nil || v.Kind != Str || v.S != "9.0" {
		text := "unknown"
		if v != nil {
			text = v.S
		}
		return nil, unsupported("lockfile version %s (pnpm 10 and 11 write 9.0)", text)
	}
	if numericKey(lf) {
		return nil, unsupported("it has a key pnpm orders as a number")
	}
	check := lf.Clone()
	Sort(check)
	again, err := Write(check)
	if err != nil || string(again) != string(in.Lockfile) {
		return nil, unsupported("it is not laid out as pnpm 10 and 11 write it")
	}
	for _, k := range lf.Keys {
		switch k {
		case "lockfileVersion", "settings", "importers", "packages", "snapshots", "catalogs", "overrides":
		default:
			return nil, unsupported("it has %s", k)
		}
	}
	settings := lf.Get("settings")
	for i, k := range settings.KeyList() {
		v := settings.Vals[i]
		switch {
		case k == "autoInstallPeers" && v.Kind == Bool && v.S == "true":
		case k == "excludeLinksFromLockfile" && v.Kind == Bool && v.S == "false":
		default:
			return nil, unsupported("it has the setting %s", k)
		}
	}
	if settings.Len() != 2 {
		return nil, unsupported("its settings are not pnpm's defaults")
	}
	projects, err := readProjects(lf, in)
	if err != nil {
		return nil, err
	}
	if in.Major >= 12 || in.since(11, "11.29.0") {
		if out := inPlace(lf, in, projects, false); out != nil {
			data, err := Write(out)
			if err != nil {
				return nil, err
			}
			return &Result{Lockfile: data, Changed: string(data) != string(in.Lockfile)}, nil
		}
	}
	// The builder works on the lockfile without its peers; the peer pass
	// resolves them again at the end, as pnpm does.
	unpeered, peers, err := selfCheckPeers(lf, in)
	if err != nil {
		return nil, err
	}
	for _, p := range projects {
		if im := unpeered.Get("importers").Get(p.id); im != nil {
			p.old = im
		}
	}
	b := &builder{
		ctx: ctx, reg: reg, in: in, lf: unpeered, peers: peers,
		snap: unpeered.Get("snapshots"), pkgs: unpeered.Get("packages"),
		packuments: map[string]*packumentResult{}, manifests: map[string]*manifestResult{},
		deprecated: map[string]*deprecationsResult{}, aheadSem: make(chan struct{}, maxAhead),
	}
	if b.snap == nil {
		b.snap = NewMap()
	}
	if b.pkgs == nil {
		b.pkgs = NewMap()
	}
	if err := b.readOverrides(); err != nil {
		return nil, err
	}
	if err := b.readPeersAgain(); err != nil {
		return nil, err
	}
	defer b.ahead.Wait()
	b.hoists = peers.hoisted
	out, err := b.build(projects)
	if err != nil {
		return nil, err
	}
	final, err := b.peerLockfile(out)
	for round := 0; errors.Is(err, errHoists) && round < 4; round++ {
		if out, err = b.build(projects); err != nil {
			return nil, err
		}
		final, err = b.peerLockfile(out)
	}
	if err != nil {
		return nil, err
	}
	out = final
	b.wholesale = len(b.changedOverrides) > 0 || !equalNodes(lf.Get("catalogs"), out.Get("catalogs"))
	data, err := Write(out)
	if err == nil && string(data) != string(in.Lockfile) {
		// pnpm reads every package's deprecation and libc from the
		// registry again when it writes the lockfile anew.
		if err := b.refreshDeprecations(out); err != nil {
			return nil, err
		}
		if err := b.refreshLibc(out); err != nil {
			return nil, err
		}
		Sort(out)
		data, err = Write(out)
	}
	if errors.Is(err, errUnwritable) {
		return nil, unsupported("a new entry has a value pnpm would escape")
	}
	if err != nil {
		return nil, err
	}
	if in.Major == 12 && !in.since(12, "12.20.0") || in.since(11, "11.18.0") && !in.since(11, "11.29.0") {
		// These edit more in place than later releases.
		if out := inPlace(lf, in, projects, true); out != nil {
			if other, err := Write(out); err != nil || string(other) != string(data) {
				return nil, unsupported("pnpm %s may keep what the lockfile has where later releases resolve it again", in.Version)
			}
		}
	}
	return &Result{Lockfile: data, Changed: string(data) != string(in.Lockfile), Rebuilt: b.rebuilt}, nil
}

// project is a workspace project read for the build.
type project struct {
	id  string
	m   *manifest
	old *Node // its importer in the lockfile read
}

// projectLabel names the project whose importer id is id in a message: its
// folder, or package.json for the one beside the lockfile, whose id is ".".
func projectLabel(id string) string {
	if id == "." {
		return "package.json"
	}
	return id
}

// readProjects reads the projects of in, and says what of them is left to
// pnpm.
func readProjects(lf *Node, in Input) ([]*project, error) {
	importers := lf.Get("importers")
	var projects []*project
	seen := map[string]bool{}
	for _, p := range in.Projects {
		m := &manifest{}
		if err := json.Unmarshal(p.Manifest, m); err != nil {
			return nil, fmt.Errorf("%s: %w", path.Join(p.Dir, "package.json"), err)
		}
		old := importers.Get(p.Dir)
		if old == nil {
			old = NewMap() // a new project
		}
		for i, k := range old.KeyList() {
			if !slices.Contains(sections, k) || old.Vals[i].Kind != Map {
				return nil, unsupported("the importer of %s has %s", projectLabel(p.Dir), k)
			}
		}
		if len(m.DependenciesMeta) > 0 && string(m.DependenciesMeta) != "{}" && string(m.DependenciesMeta) != "null" {
			return nil, unsupported("%s sets dependenciesMeta", projectLabel(p.Dir))
		}
		if m.PublishConfig.Directory != "" {
			return nil, unsupported("%s sets publishConfig.directory", projectLabel(p.Dir))
		}
		for name := range m.PeerDependencies {
			if !(has(m.Dependencies, name) || has(m.DevDependencies, name) || has(m.OptionalDependencies, name)) {
				return nil, unsupported("%s declares %s only as a peer", projectLabel(p.Dir), name)
			}
		}
		projects = append(projects, &project{id: p.Dir, m: m, old: old})
		seen[p.Dir] = true
	}
	if in.LinkWorkspace {
		names := map[string]bool{}
		for _, p := range projects {
			if p.m.Name != "" {
				names[p.m.Name] = true
			}
		}
		for _, p := range projects {
			for _, s := range sections {
				for name, spec := range p.m.section(s) {
					if names[name] && !strings.HasPrefix(spec, "workspace:") {
						return nil, unsupported("%s depends on %s, which link-workspace-packages links to the workspace", projectLabel(p.id), name)
					}
				}
			}
		}
	}
	// pnpm drops a project that is gone, unless another still links to it.
	for _, p := range projects {
		for _, s := range sections {
			sec := p.old.Get(s)
			for i, alias := range sec.KeyList() {
				link, ok := strings.CutPrefix(sec.Vals[i].Str("version"), "link:")
				if target := path.Join(p.id, link); ok && importers.Get(target) != nil && !seen[target] && has(p.m.section(s), alias) {
					return nil, unsupported("%s links to %s, which is not a workspace project", projectLabel(p.id), target)
				}
			}
		}
	}
	sort.Slice(projects, func(i, j int) bool { return projects[i].id < projects[j].id })
	return projects, nil
}

func (b *builder) build(projects []*project) (*Node, error) {
	b.static, b.scoped = b.staticPrefs(projects), map[string]bool{}
	b.own, b.ids = map[string]map[string]*prefs{}, nil
	for _, p := range projects {
		b.ids = append(b.ids, p.id)
		if b.in.Major >= 12 && len(projects) > 1 {
			b.own[p.id] = b.staticPrefs([]*project{p})
		}
	}

	// The fixed point: pnpm resolves again, wherever it meets them, the
	// names it resolved afresh; which those are depends on what it
	// resolves.
	var updated map[string]bool
	var keyNames []string
	b.exact, b.several, b.often = map[string]bool{}, map[string]bool{}, map[string]bool{}
	for round := 0; ; round++ {
		if round > 8 {
			return nil, unsupported("its resolution does not settle")
		}
		b.nodes, b.visits, b.scopedMore = map[string]*gnode{}, map[visited][]visited{}, false
		direct, next, picked, err := b.round(projects, updated, keyNames)
		if err != nil {
			return nil, err
		}
		names := slices.Sorted(maps.Keys(picked))
		more := false
		for n := range b.often {
			if b.several[n] && !b.exact[n] {
				b.exact[n], more = true, true
			}
		}
		if updated != nil && !more && !b.scopedMore && maps.Equal(next, updated) && slices.Equal(names, keyNames) {
			for _, dp := range slices.Sorted(maps.Keys(b.nodes)) {
				if n := b.nodes[dp]; n.unsure != "" && !b.keptFirst(dp) {
					return nil, unsupported("pnpm 12 may resolve %s's %s again", dp, n.unsure)
				}
			}
			b.resolves = b.resolvesDirect(projects, direct)
			b.markReread(projects, direct)
			return b.lockfile(projects, direct)
		}
		updated, keyNames = next, names
	}
}

func has(m map[string]string, k string) bool { _, ok := m[k]; return ok }

// staticPrefs are pnpm's preferred versions before it resolves anything:
// every project's specs, weighted as direct dependencies, then each
// version the lockfile has.
func (b *builder) staticPrefs(projects []*project) map[string]*prefs {
	out := map[string]*prefs{}
	get := func(name string) *prefs {
		if out[name] == nil {
			out[name] = &prefs{}
		}
		return out[name]
	}
	for _, p := range projects {
		all := map[string]string{}
		maps.Copy(all, p.m.DevDependencies)
		maps.Copy(all, p.m.Dependencies)
		maps.Copy(all, p.m.OptionalDependencies)
		for _, name := range slices.Sorted(maps.Keys(all)) {
			spec := b.override(name, all[name])
			if entry, err := b.effectiveSpec(name, spec); err == nil && b.in.since(11, "11.28.3") {
				spec = entry
			}
			kind, _ := selectorKind(spec)
			if kind == "" {
				continue
			}
			p := get(name)
			if p.sel == nil {
				p.sel = map[string]selector{}
			}
			if _, ok := p.sel[spec]; !ok {
				p.keys = append(p.keys, spec)
			}
			p.sel[spec] = selector{kind, b.directWeight()}
		}
	}
	for _, dp := range b.snap.Keys {
		name, version, _ := splitDepPath(dp)
		if name == "" {
			continue
		}
		if _, now := b.overrides[name]; b.changedOverrides[name] && !now && (b.in.since(11, "11.28.0") || b.in.Major >= 12) {
			// pnpm forgets what an override that is gone had it lock.
			continue
		}
		if p := get(name); b.in.Major == 11 {
			p.raise(version, selector{kindVersion, b.lockWeight()})
		} else {
			p.add(version, selector{kindVersion, 1})
		}
	}
	return out
}

// staticFor is the static preferred versions of name for project id: since
// pnpm 12 only its own specs steer it, not the other projects'.
func (b *builder) staticFor(id, name string) *prefs {
	if own := b.own[id]; own != nil {
		return own[name]
	}
	return b.static[name]
}

// prefsFor is the preferred versions of name in sc under project imp, or
// under any project where imp is -1: pnpm raises a dependency the lockfile
// has to a version another project moves to.
func (b *builder) prefsFor(name string, sc *scope, imp int) *prefs {
	p := b.static[name].clone()
	if imp >= 0 {
		p = b.staticFor(b.ids[imp], name).clone()
	}
	var chain []*scope
	for s := sc; s != nil; s = s.parent {
		chain = append(chain, s)
	}
	for i := len(chain) - 1; i >= 0; i-- {
		s := chain[i]
		for _, v := range s.order[name] {
			b.prefer(p, v, s.adds[name][v])
		}
	}
	return p
}

// preferResolved has p prefer the versions of name resolved above, in sc,
// to those only the lockfile has, as pnpm does since 11 for a package it
// does not take from the lockfile. A project's spec still comes first.
func (b *builder) preferResolved(p *prefs, name string, sc *scope) {
	for s := sc; s != nil; s = s.parent {
		for _, v := range s.order[name] {
			if sel := p.sel[v]; sel.weight == 1 {
				p.sel[v] = selector{sel.kind, 2}
			}
		}
	}
}

// prefsKey is a text form of the preferred versions of names in sc, to
// tell apart scopes that pick differently. Where a version adds up what it
// weighs (prefer), how often it did only counts against another one that
// does: until a name has two of those on one path (b.exact), once is as
// good as often.
func (b *builder) prefsKey(names []string, sc *scope, imp int) string {
	var sb strings.Builder
	adds := b.in.since(11, "11.28.0")
	for _, n := range names {
		p := b.prefsFor(n, sc, imp)
		if b.in.Major >= 12 {
			b.preferResolved(p, n, sc)
		}
		once := ""
		if adds && !b.exact[n] {
			var versions []string
			times := 0
			for s := sc; s != nil; s = s.parent {
				for _, v := range s.order[n] {
					times++
					if !slices.Contains(versions, v) {
						versions = append(versions, v)
					}
				}
			}
			switch {
			case len(versions) > 1:
				b.several[n] = true
			case times > 1:
				b.often[n] = true
				once = versions[0]
			case times == 1:
				once = versions[0]
			}
		}
		sb.WriteString(n)
		sb.WriteByte('{')
		for _, k := range p.keys {
			if k == once {
				fmt.Fprintf(&sb, "%s=%s/+,", k, p.sel[k].kind)
				continue
			}
			fmt.Fprintf(&sb, "%s=%s/%d,", k, p.sel[k].kind, p.sel[k].weight)
		}
		sb.WriteByte('}')
	}
	return sb.String()
}

// splitDepPath splits "name@version(peers)" into its parts.
func splitDepPath(dp string) (name, version, suffix string) {
	at := strings.Index(dp[min(1, len(dp)):], "@")
	if at < 0 {
		return "", "", ""
	}
	at++
	name, version = dp[:at], dp[at+1:]
	if i := strings.IndexByte(version, '('); i >= 0 {
		version, suffix = version[:i], version[i:]
	}
	return name, version, suffix
}

// refDepPath is the dependency path a reference names for alias.
func refDepPath(ref, alias string) string {
	if strings.HasPrefix(ref, "link:") {
		return ""
	}
	if strings.HasPrefix(ref, "@") {
		return ref
	}
	at := strings.IndexByte(ref, '@')
	if at < 0 {
		return alias + "@" + ref
	}
	colon, paren := strings.IndexByte(ref, ':'), strings.IndexByte(ref, '(')
	if (colon < 0 || at < colon) && (paren < 0 || at < paren) {
		return ref
	}
	return alias + "@" + ref
}

// depPathRef is the reference to depPath that a dependency named alias
// records.
func depPathRef(depPath, alias string) string {
	name, version, suffix := splitDepPath(depPath)
	if name == alias {
		return version + suffix
	}
	return depPath
}

func (b *builder) packument(name string) (*Packument, error) {
	b.mu.Lock()
	r := b.packuments[name]
	if r == nil {
		r = &packumentResult{}
		b.packuments[name] = r
	}
	b.mu.Unlock()
	r.once.Do(func() { r.doc, r.err = b.reg.Packument(b.ctx, name) })
	return r.doc, r.err
}

func (b *builder) manifest(name, version string) (*Manifest, error) {
	key := name + "@" + version
	b.mu.Lock()
	r := b.manifests[key]
	if r == nil {
		r = &manifestResult{}
		b.manifests[key] = r
	}
	b.mu.Unlock()
	r.once.Do(func() {
		if r.m, r.err = b.reg.Manifest(b.ctx, name, version); r.err == nil {
			r.m, r.err = b.in.extend(r.m)
		}
		if r.err == nil {
			r.m, r.err = b.overridePeers(r.m)
		}
	})
	return r.m, r.err
}

// prefetch asks the registry for the documents of names, 16 at a time,
// as arbor does.
func (b *builder) prefetch(names []string) {
	fanOut(names, func(n string) { b.packument(n) })
}

func (b *builder) prefetchManifests(ids [][2]string) {
	fanOut(ids, func(id [2]string) { b.manifest(id[0], id[1]) })
}

// fanOut runs f on each of items, 16 at a time, and waits.
func fanOut[T any](items []T, f func(T)) {
	sem := make(chan struct{}, 16)
	var wg sync.WaitGroup
	for _, it := range items {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			f(it)
		})
	}
	wg.Wait()
}

// pick is the version pnpm picks for spec of name, preferring p.
func (b *builder) pick(name, spec string, p *prefs) (string, error) {
	kind, normalized := selectorKind(spec)
	if kind == "" {
		return "", unsupported("%s@%s is not a registry spec", name, spec)
	}
	doc, err := b.packument(name)
	if err != nil {
		return "", fetchError(name, err)
	}
	var versions []string
	deprecated := map[string]bool{}
	for _, v := range doc.Versions {
		if v.Hidden {
			continue
		}
		versions = append(versions, v.Version)
		// pnpm 12 reads an empty message as a deprecation.
		deprecated[v.Version] = v.Deprecated || v.Undeprecated && b.in.Major > 11
	}
	exists := func(v string) bool { _, ok := deprecated[v]; return ok }
	// held is set when the gate holds back a version spec allows, which pnpm
	// takes where nothing older fits, naming it in minimumReleaseAgeExclude.
	held := slices.ContainsFunc(doc.Versions, func(v PackumentVersion) bool {
		return v.Hidden && (kind == kindVersion && v.Version == normalized || kind == kindRange && satisfies(v.Version, normalized))
	})
	none := func(format string, args ...any) error {
		if held {
			return unsupported("the release-age gate holds back every version of %s that %s allows", name, spec)
		}
		return unsupported(format, args...)
	}
	latest, err := b.tagged(doc, name, "latest")
	if err != nil {
		return "", err
	}
	switch kind {
	case kindVersion:
		if !exists(normalized) {
			return "", none("%s has no version %s", name, normalized)
		}
		return normalized, nil
	case kindTag:
		v, err := b.tagged(doc, name, spec)
		if err != nil {
			return "", err
		}
		if v == "" || !exists(v) {
			return "", unsupported("%s has no %s version", name, spec)
		}
		return v, nil
	}
	// live is the pick from versions instead of a deprecated best one.
	live := func(best string, versions []string) string {
		if !deprecated[best] || len(versions) < 2 {
			return best
		}
		v := maxSatisfying(slices.DeleteFunc(slices.Clone(versions), func(v string) bool { return deprecated[v] }), normalized)
		return cmp.Or(v, best)
	}
	avoids := b.in.avoidsDeprecated()
	if p != nil && len(p.keys) > 0 {
		groups, err := b.prioritize(doc, name, versions, exists, normalized, p)
		if err != nil {
			return "", err
		}
		for _, group := range groups {
			best := latest
			if !slices.Contains(group, latest) || !satisfies(latest, normalized) {
				best = maxSatisfying(group, normalized)
			}
			if best != "" && avoids {
				best = live(best, group)
			}
			if best != "" {
				return best, nil
			}
		}
	}
	if latest != "" && exists(latest) && (normalized == "*" || satisfies(latest, normalized)) {
		if avoids {
			return live(latest, versions), nil
		}
		return latest, nil
	}
	best := maxSatisfying(versions, normalized)
	if best == "" {
		return "", none("no version of %s satisfies %s", name, spec)
	}
	return live(best, versions), nil
}

// avoidsDeprecated reports whether pnpm passes over a deprecated version it
// prefers, latest too, where another one it prefers as much fits.
func (in Input) avoidsDeprecated() bool {
	return in.Major > 11 || in.since(11, "11.28.0")
}

// prioritize groups the preferred versions of name by weight, heaviest
// first.
func (b *builder) prioritize(doc *Packument, name string, versions []string, exists func(string) bool, rng string, p *prefs) ([][]string, error) {
	weight := map[string]int{}
	var order []string
	add := func(v string, w int) {
		if _, ok := weight[v]; !ok {
			order = append(order, v)
		}
		weight[v] += w
	}
	for _, key := range p.keys {
		s := p.sel[key]
		if key == rng {
			continue
		}
		switch s.kind {
		case kindTag:
			v, err := b.tagged(doc, name, key)
			if err != nil {
				return nil, err
			}
			add(v, s.weight)
		case kindRange:
			for _, v := range versions {
				if satisfies(v, key) {
					add(v, s.weight)
				}
			}
		case kindVersion:
			if exists(key) {
				add(key, s.weight)
			}
		}
	}
	byWeight := map[int][]string{}
	var weights []int
	for _, v := range order {
		w := weight[v]
		if _, ok := byWeight[w]; !ok {
			weights = append(weights, w)
		}
		byWeight[w] = append(byWeight[w], v)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(weights)))
	groups := make([][]string, len(weights))
	for i, w := range weights {
		groups[i] = byWeight[w]
	}
	return groups, nil
}
