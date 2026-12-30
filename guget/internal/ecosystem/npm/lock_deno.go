package npm

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm/arbor"
	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
	"github.com/nulifyer/guget/internal/logging"
)

func init() { lockFormats["deno.lock"] = writeDenoLock }

// denoPackage is one npm package of a deno.lock.
type denoPackage struct {
	name, version string
	fields        *arbor.Object // as locked; nil for a new one
	manifest      *arbor.Object
	deps          []denoEdge
	optPeers      []denoEdge // optional peers deno found, also in deps
	deprecated    *bool      // a locked package's, as the registry has it now
	peers         map[string]bool
}

// denoBase is a version without the peers deno appends to it.
func denoBase(version string) string {
	v, _, _ := strings.Cut(version, "_")
	return v
}

type denoEdge struct {
	name, rng string // rng is "" for a locked edge whose range is not known yet
	req       string // the range of an edge that stays where it is, a peer's
	alias     string // the parent's name for it, when that is not name
	optional  bool
	to        string // version
}

func (p *denoPackage) id() string { return p.name + "@" + p.version }

// writeDenoLock writes deno.lock (version 5) as deno install (2.9) writes
// it after package.json changed. Deno keeps one version of a package
// where it can: a requirement takes the newest version the graph already
// has that allows it, and a new version, the latest dist-tag when it fits,
// else the newest, joins only when none does; then every requirement
// moves to the newest version in the graph that all of the package's
// requirements allow, or else that it allows itself, and what nothing
// reaches is dropped. It asks the registries .npmrc names, and runs no
// deno. deno.json, jsr and remote modules, workspaces and peer dependencies
// are left to deno.
func writeDenoLock(ctx context.Context, a *Adapter, lockfile string, read func(string) ([]byte, error), moves []ecosystem.LockMove) ([]byte, []string, bool, string, error) {
	out, held, err := buildDenoLock(ctx, a, lockfile, read, moves)
	if err != nil {
		why, err := refusal(err)
		return nil, nil, false, why, err
	}
	return out, held, true, "", nil
}

func buildDenoLock(ctx context.Context, a *Adapter, lockfile string, read func(string) ([]byte, error), moves []ecosystem.LockMove) ([]byte, []string, error) {
	data, err := read(lockfile)
	if err != nil {
		return nil, nil, err
	}
	lock, err := arbor.ParseObject(data)
	if err != nil {
		return nil, nil, fmt.Errorf("deno.lock: %w", err)
	}
	if v := lock.String("version"); v != "5" {
		return nil, nil, refuse("deno.lock version %s; guget writes 5", v)
	}
	for _, k := range lock.Keys() {
		if !slices.Contains([]string{"version", "specifiers", "jsr", "npm", "redirects", "remote", "workspace"}, k) {
			return nil, nil, refuse("deno.lock has %s", k)
		}
	}
	ws := lock.Obj("workspace")
	var configDeps []string // deno.json's, as deno.lock has them
	if ws != nil {
		for _, k := range ws.Keys() {
			switch k {
			case "packageJson":
				for _, k := range ws.Obj(k).Keys() {
					if k != "dependencies" {
						return nil, nil, refuse("deno.lock has workspace packageJson %s", k)
					}
				}
			case "dependencies":
				configDeps = lockStrings(ws.Get(k))
			default:
				return nil, nil, refuse("deno.lock has workspace %s", k)
			}
		}
	}
	dir := filepath.Dir(lockfile)
	if err := denoConfigMatches(dir, read, configDeps); err != nil {
		return nil, nil, err
	}
	extra, err := denoExtras(lock)
	if err != nil {
		return nil, nil, err
	}
	pkgPath := filepath.Join(dir, "package.json")
	pkgData, err := read(pkgPath)
	if err != nil {
		return nil, nil, err
	}
	m, err := parseManifest(pkgPath, pkgData)
	if err != nil {
		return nil, nil, err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(pkgData, &raw); err != nil {
		return nil, nil, err
	}
	for _, field := range []string{"workspaces", "optionalDependencies", "peerDependencies", "overrides", "resolutions"} {
		if _, ok := raw[field]; ok {
			return nil, nil, refuse("package.json has %s", field)
		}
	}
	for _, mv := range moves {
		if mv.Refresh {
			return nil, nil, refuse("deno moves only what package.json asks for")
		}
	}
	all := lockPinsOf(dir, moves)
	pins, picks := all.any, all.picked[""]

	// The root's requirements, as deno writes them.
	type rootReq struct {
		name, rng, pin string
		dep            string // the first package.json name for it
		pick           string // the version the user picked, which rng allows
		extra          bool   // from deno.json, a jsr package or the code
	}
	roots := map[string]rootReq{}
	for _, section := range []string{"dependencies", "devDependencies"} {
		for _, dep := range m.order[section] {
			spec, ok := parseYarnSpec(dep, m.sections[section][dep])
			if !ok {
				return nil, nil, refuse("%s@%s is not from the registry", dep, m.sections[section][dep])
			}
			norm, ok := denoRange(spec.rng)
			if !ok {
				return nil, nil, refuse("guget does not know how deno writes %q", spec.rng)
			}
			req := "npm:" + spec.name + "@" + norm
			pick := picks[dep]
			if pick != "" && !satisfiesRange(spec.rng, pick) {
				pick = ""
			}
			if prev, ok := roots[req]; ok {
				if prev.pin == "" {
					prev.pin = pins[dep]
				}
				if prev.pick == "" {
					prev.pick = pick
				}
				prev.dep = min(prev.dep, dep)
				roots[req] = prev
				continue
			}
			roots[req] = rootReq{name: spec.name, rng: spec.rng, dep: dep, pin: pins[dep], pick: pick}
		}
	}

	pkgReqs := slices.Sorted(maps.Keys(roots))
	specs := lock.Obj("specifiers")

	// A requirement package.json no longer has unlocks the version it had,
	// and with it every requirement locked to that version: deno resolves
	// those again.
	removed := map[string]bool{}
	for _, req := range lockStrings(ws.Obj("packageJson").Get("dependencies")) {
		if _, ok := roots[req]; !ok && !slices.Contains(configDeps, req) {
			removed[req] = true
		}
	}
	// So does one locked at another version than the one picked for it.
	repicked := false
	for req, r := range roots {
		if v := specs.String(req); r.pick != "" && v != "" && v != r.pick {
			removed[req], repicked = true, true
		}
	}
	unlocked := map[string]bool{}
	for req := range removed {
		if v := specs.String(req); v != "" {
			name, _ := splitDescriptor(strings.TrimPrefix(req, "npm:"))
			unlocked[name+"@"+v] = true
		}
	}
	lockedTo := func(req, name string) string {
		if v := specs.String(req); v != "" && !unlocked[name+"@"+v] {
			return v
		}
		return ""
	}
	// npm requirements package.json does not have stay as they are.
	for _, req := range specs.Keys() {
		rest, ok := strings.CutPrefix(req, "npm:")
		if _, root := roots[req]; !ok || root || removed[req] {
			continue
		}
		name, rng := splitDescriptor(rest)
		if lockedTo(req, name) == "" {
			return nil, nil, refuse("deno resolves %s again, which package.json does not name", req)
		}
		if _, err := npmsemver.ParseRangeLoose(rng); err != nil {
			return nil, nil, refuse("guget does not read %s in deno.lock", req)
		}
		roots[req] = rootReq{name: name, rng: rng, extra: true}
	}

	// The lockfile's packages, and what its requirements still reach.
	locked := map[string]*denoPackage{}
	byName := map[string][]string{}
	npm := lock.Obj("npm")
	for _, id := range npm.Keys() {
		name, version := splitDescriptor(id)
		locked[id] = &denoPackage{name: name, version: version, fields: npm.Obj(id)}
		byName[name] = append(byName[name], id)
	}
	for _, id := range slices.Sorted(maps.Keys(locked)) {
		p := locked[id]
		for _, field := range []string{"dependencies", "optionalDependencies", "optionalPeers"} {
			list, _ := p.fields.Get(field).([]any)
			for _, x := range list {
				s, _ := x.(string)
				name, version, alias := s, "", ""
				if a, target, ok := strings.Cut(s, "@npm:"); ok && a != "" {
					// An alias: deno writes alias@npm:name@version.
					alias = a
					if name, version = splitDescriptor(target); version == "" {
						return nil, nil, refuse("guget does not read %s in deno.lock", s)
					}
				} else if n, v := splitDescriptor(s); v != "" {
					name, version = n, v
				} else if ids := byName[s]; len(ids) == 1 {
					_, version = splitDescriptor(ids[0])
				}
				if locked[name+"@"+version] == nil {
					return nil, nil, fmt.Errorf("deno.lock: %s needs %s, which it does not lock", p.id(), s)
				}
				e := denoEdge{name: name, alias: alias, optional: field == "optionalDependencies", to: version}
				if field == "optionalPeers" {
					p.optPeers = append(p.optPeers, e)
				} else {
					p.deps = append(p.deps, e)
				}
			}
		}
	}
	versions := map[string]map[string]bool{} // name -> versions in the graph
	have := func(name, version string) {
		if versions[name] == nil {
			versions[name] = map[string]bool{}
		}
		versions[name][version] = true
	}
	inGraph := map[string]*denoPackage{}
	var reach func(id string)
	reach = func(id string) {
		if inGraph[id] != nil {
			return
		}
		p := locked[id]
		inGraph[id] = p
		have(p.name, p.version)
		for _, e := range p.deps {
			reach(e.name + "@" + e.to)
		}
	}
	for req, r := range roots {
		if v := lockedTo(req, r.name); v != "" {
			if locked[r.name+"@"+v] == nil {
				return nil, nil, fmt.Errorf("deno.lock: %s is %s, which it does not lock", req, v)
			}
			reach(r.name + "@" + v)
		}
	}
	base := map[string][]string{} // the versions locked and still reached, by name
	for n, vs := range versions {
		base[n] = slices.Collect(maps.Keys(vs))
	}

	reg := &lockFetcher{reg: &lockRegistry{c: a.client, cfg: a.client.config(dir, "deno")}}
	if !repicked && slices.Equal(pkgReqs, lockStrings(ws.Obj("packageJson").Get("dependencies"))) {
		// What deno resolves is as it was.
		return data, nil, nil
	}
	// After a change deno reads every package again: guget reads their
	// documents for deprecated and peer dependencies.
	docs := map[string]*arbor.Packument{}
	var lockedNames []string
	for _, p := range inGraph {
		if !slices.Contains(lockedNames, p.name) {
			lockedNames = append(lockedNames, p.name)
		}
	}
	got, err := reg.packuments(ctx, lockedNames)
	if err != nil {
		return nil, nil, err
	}
	maps.Copy(docs, got)
	// A package with peers keeps the versions deno resolved them to, and
	// so does every package such a package is locked with: deno resolves
	// peers again when one of those changes, which guget leaves to deno.
	peerFixed := map[string]bool{}
	peerPkgs := map[string]bool{}    // names of packages with peers
	peerIDs := map[string][]string{} // name -> its ids, as locked
	for _, id := range slices.Sorted(maps.Keys(inGraph)) {
		p := inGraph[id]
		peers, err := reg.reg.peers(ctx, p.name, denoBase(p.version))
		if err != nil {
			return nil, nil, err
		}
		if len(peers) == 0 && !strings.Contains(p.version, "_") {
			continue
		}
		p.peers = peers
		peerFixed[p.name], peerPkgs[p.name] = true, true
		for n := range peers {
			peerFixed[n] = true
		}
		for _, e := range p.deps {
			if peers[e.alias] {
				peerFixed[e.name] = true // an aliased peer
			}
		}
	}
	for id, p := range inGraph {
		if peerFixed[p.name] {
			peerIDs[p.name] = append(peerIDs[p.name], id)
		}
	}
	type need struct {
		name, rng, pin, pick string
	}
	var queue []need
	byDep := func(a, b string) int { return cmp.Or(cmp.Compare(roots[a].dep, roots[b].dep), cmp.Compare(a, b)) }
	for _, req := range slices.SortedFunc(maps.Keys(roots), byDep) {
		r := roots[req]
		if lockedTo(req, r.name) == "" {
			queue = append(queue, need{name: r.name, rng: r.rng, pin: r.pin, pick: r.pick})
		}
	}
	for _, n := range queue {
		if peerFixed[n.name] {
			return nil, nil, refuse("deno resolves the peers of %s again", n.name)
		}
	}
	allows := func(name, rng, v string) bool {
		if doc := docs[name]; doc != nil && doc.DistTags[rng] != "" {
			return doc.DistTags[rng] == v
		}
		return satisfiesRange(rng, v)
	}
	// deno goes breadth first: root requirements by their package.json
	// names, then the dependencies of each new package by name. Each takes
	// the newest version already in the graph it allows, else the
	// registry's.
	for len(queue) > 0 {
		var names []string
		for _, n := range queue {
			if docs[n.name] == nil && !slices.Contains(names, n.name) {
				names = append(names, n.name)
			}
		}
		got, err := reg.packuments(ctx, names)
		if err != nil {
			return nil, nil, err
		}
		maps.Copy(docs, got)
		var ids []string // the new packages, in the order deno meets them
		for _, n := range queue {
			fits := func(v string) bool { return v == n.pick || n.pick == "" && allows(n.name, n.rng, v) }
			if slices.ContainsFunc(slices.Collect(maps.Keys(versions[n.name])), fits) {
				continue
			}
			v, ok := yarnPick(docs[n.name], n.rng)
			if !ok {
				return nil, nil, fmt.Errorf("no version of %s matches %q", n.name, n.rng)
			}
			if n.pin != "" && n.pin != v && satisfiesRange(n.rng, n.pin) && hasVersion(docs[n.name], n.pin) {
				v = n.pin
			}
			if n.pick != "" {
				if v = n.pick; !hasVersion(docs[n.name], v) {
					return nil, nil, refuse("the registry has no %s@%s", n.name, v)
				}
			}
			if n.pick == "" && denoDeprecatedChoice(docs[n.name], n.rng, v) {
				return nil, nil, refuse("guget does not know whether deno takes deprecated %s@%s", n.name, v)
			}
			have(n.name, v)
			ids = append(ids, n.name+"@"+v)
		}
		mans, err := reg.manifests(ctx, ids)
		if err != nil {
			return nil, nil, err
		}
		queue = nil
		for _, id := range ids {
			// deno forgets a locked version nothing reaches: one that
			// returns is resolved as a new one, its dependencies too.
			p, err := denoFreshPackage(mans[id])
			if err != nil {
				return nil, nil, err
			}
			inGraph[id] = p
			var deps []need
			for _, e := range p.deps {
				if peerPkgs[e.name] {
					return nil, nil, refuse("deno resolves the peers of %s again", e.name)
				}
				deps = append(deps, need{name: e.name, rng: e.rng})
			}
			slices.SortFunc(deps, func(a, b need) int { return cmp.Compare(a.name, b.name) })
			queue = append(queue, deps...)
		}
	}

	// Every requirement takes the package's one version that all of them
	// allow, else the newest version in the graph it allows.
	shared := map[string]string{}
	newest := func(name, rng string) (string, bool) {
		if v := shared[name]; v != "" {
			return v, true
		}
		var best npmsemver.Version
		found := ""
		for v := range versions[name] {
			sv, err := npmsemver.Parse(v)
			if err != nil || !allows(name, rng, v) {
				continue
			}
			if found == "" || npmsemver.Compare(sv, best) > 0 {
				best, found = sv, v
			}
		}
		return found, found != ""
	}
	var manifestNeeded []string
	for _, id := range slices.Sorted(maps.Keys(inGraph)) {
		p := inGraph[id]
		if p.fields == nil {
			continue
		}
		for _, e := range p.deps {
			if len(versions[e.name]) > 1 {
				manifestNeeded = append(manifestNeeded, id)
				break
			}
		}
	}
	manifestKey := func(id string) string { p := inGraph[id]; return p.name + "@" + denoBase(p.version) }
	var manifestKeys []string
	for _, id := range manifestNeeded {
		manifestKeys = append(manifestKeys, manifestKey(id))
	}
	mans, err := reg.manifests(ctx, manifestKeys)
	if err != nil {
		return nil, nil, err
	}
	for _, id := range manifestNeeded {
		p := inGraph[id]
		deps, err := stringMap(mans[manifestKey(id)], "dependencies")
		if err != nil {
			return nil, nil, err
		}
		opt, err := stringMap(mans[manifestKey(id)], "optionalDependencies")
		if err != nil {
			return nil, nil, err
		}
		peers, err := stringMap(mans[manifestKey(id)], "peerDependencies")
		if err != nil {
			return nil, nil, err
		}
		if deps == nil {
			deps = map[string]string{}
		}
		maps.Copy(deps, opt)
		for i := range p.deps {
			e := &p.deps[i]
			if p.peers[e.name] || p.peers[e.alias] || peerPkgs[e.name] {
				// A peer, or a package with peers, stays.
				key := cmp.Or(e.alias, e.name)
				if spec, ok := parseYarnSpec(key, cmp.Or(peers[key], deps[key])); ok {
					e.req = spec.rng
				}
				continue
			}
			if e.alias == "" {
				e.rng = deps[e.name]
			} else if spec, ok := parseYarnSpec(e.alias, deps[e.alias]); ok && spec.alias && spec.name == e.name {
				e.rng = spec.rng
			}
			if e.rng == "" {
				return nil, nil, refuse("%s's dependencies are not those deno.lock has", id)
			}
		}
	}
	reqs := map[string][]string{} // name -> the ranges asked for, "" for one guget does not know
	for _, r := range roots {
		reqs[r.name] = append(reqs[r.name], cmp.Or(r.pick, r.rng))
	}
	for _, p := range inGraph {
		for _, e := range p.deps {
			reqs[e.name] = append(reqs[e.name], cmp.Or(e.rng, e.req))
		}
	}
	for name, vs := range versions {
		if len(vs) > 1 && !peerPkgs[name] {
			shared[name] = denoShared(slices.Collect(maps.Keys(vs)), reqs[name], func(rng, v string) bool { return allows(name, rng, v) })
		}
	}
	final := map[string]*denoPackage{}
	var visit func(name, rng, fixed string) (string, error)
	visit = func(name, rng, fixed string) (string, error) {
		v := fixed
		if rng == "" && shared[name] != "" && shared[name] != fixed {
			return "", refuse("deno resolves the peers of %s again", name)
		}
		if rng != "" {
			var ok bool
			if v, ok = newest(name, rng); !ok {
				return "", fmt.Errorf("no version of %s in the graph matches %q", name, rng)
			}
		}
		id := name + "@" + v
		if final[id] != nil {
			return v, nil
		}
		p := inGraph[id]
		if p == nil {
			return "", fmt.Errorf("%s is not in the graph", id)
		}
		final[id] = p
		for i, e := range p.deps {
			to, err := visit(e.name, e.rng, e.to)
			if err != nil {
				return "", err
			}
			p.deps[i].to = to
		}
		return v, nil
	}
	resolved := map[string]string{}
	var held []string
	for _, req := range slices.Sorted(maps.Keys(roots)) {
		r := roots[req]
		rng, fixed := r.rng, ""
		if peerPkgs[r.name] {
			rng, fixed = "", lockedTo(req, r.name)
		} else if r.pick != "" {
			rng, fixed = "", r.pick
		}
		v, err := visit(r.name, rng, fixed)
		if err != nil {
			return nil, nil, err
		}
		resolved[req] = v
		if r.pin != "" && r.pin != v && satisfiesRange(r.rng, r.pin) {
			held = append(held, fmt.Sprintf("%s stays at %s: deno keeps one version where it can", r.name, v))
		}
	}
	for _, req := range specs.Keys() {
		if strings.HasPrefix(req, "jsr:") {
			resolved[req] = specs.String(req)
		}
	}
	for _, p := range extra.jsr {
		for _, dep := range p.deps {
			if _, ok := resolved[dep]; !ok {
				return nil, nil, refuse("deno resolves %s again, which a jsr package needs", dep)
			}
		}
	}
	// Packages with peers, and those they are locked with, keep their ids.
	for _, id := range slices.Sorted(maps.Keys(final)) {
		p := final[id]
		if peerFixed[p.name] && !slices.Contains(peerIDs[p.name], id) {
			return nil, nil, refuse("deno resolves the peers of %s again", p.name)
		}
	}
	// deprecated as the registry has it now.
	for _, id := range slices.Sorted(maps.Keys(final)) {
		p := final[id]
		if p.fields == nil {
			continue
		}
		doc := docs[p.name]
		if doc == nil {
			return nil, nil, refuse("guget did not read %s from the registry", p.name)
		}
		found := false
		for _, pv := range doc.Versions {
			if pv.Version == denoBase(p.version) {
				d := pv.Deprecated
				p.deprecated, found = &d, true
			}
		}
		if !found {
			return nil, nil, refuse("%s is no longer in the registry", p.id())
		}
	}
	var rebuilt []string
	for name, v := range shared {
		if v != "" && slices.ContainsFunc(base[name], func(old string) bool { return final[name+"@"+old] == nil }) {
			rebuilt = append(rebuilt, name)
		}
	}
	if len(rebuilt) > 0 {
		slices.Sort(rebuilt)
		logging.Info("deno.lock: old entries removed to resolve: %s", strings.Join(rebuilt, ", "))
	}
	text, err := denoStringify(resolved, final, pkgReqs, configDeps, extra, reg.reg.cfg)
	if err != nil {
		return nil, nil, err
	}
	if text == string(data) {
		return data, held, nil
	}
	return []byte(text), held, nil
}

// denoShared is the newest of versions that every one of ranges allows, or
// "".
func denoShared(versions, ranges []string, allows func(rng, v string) bool) string {
	best := ""
	for _, v := range versions {
		if slices.ContainsFunc(ranges, func(rng string) bool { return rng == "" || !allows(rng, v) }) {
			continue
		}
		if c, ok := (Versioning{}).Compare(v, best); best == "" || ok && c > 0 {
			best = v
		}
	}
	return best
}

// denoDeprecatedChoice reports a pick guget cannot be sure of: a
// deprecated version that is not the latest dist-tag, where another
// version fits.
func denoDeprecatedChoice(doc *arbor.Packument, rng, v string) bool {
	if doc.DistTags["latest"] == v {
		return false
	}
	deprecated := false
	others := false
	for _, pv := range doc.Versions {
		if pv.Version == v {
			deprecated = pv.Deprecated
		} else if !pv.Hidden && satisfiesRange(rng, pv.Version) {
			others = true
		}
	}
	return deprecated && others
}

// denoFreshPackage is a package deno adds, from its manifest.
func denoFreshPackage(m *arbor.Object) (*denoPackage, error) {
	name, version := m.String("name"), m.String("version")
	if peers, _ := m.Get("peerDependencies").(*arbor.Object); peers != nil && peers.Len() > 0 {
		return nil, refuse("%s@%s has peer dependencies", name, version)
	}
	deps, err := stringMap(m, "dependencies")
	if err != nil {
		return nil, err
	}
	opt, err := stringMap(m, "optionalDependencies")
	if err != nil {
		return nil, err
	}
	p := &denoPackage{name: name, version: version, manifest: m}
	for n := range opt {
		delete(deps, n)
	}
	for _, set := range []struct {
		deps     map[string]string
		optional bool
	}{{deps, false}, {opt, true}} {
		for _, n := range slices.Sorted(maps.Keys(set.deps)) {
			spec, ok := parseYarnSpec(n, set.deps[n])
			if !ok || spec.alias {
				return nil, refuse("%s@%s needs %s@%s, which guget does not resolve for deno", name, version, n, set.deps[n])
			}
			p.deps = append(p.deps, denoEdge{name: n, rng: spec.rng, optional: set.optional})
		}
	}
	return p, nil
}

var (
	denoPartial = regexp.MustCompile(`^v?(0|[1-9]\d*)(?:\.(0|[1-9]\d*|[xX*]))?(?:\.(0|[1-9]\d*|[xX*]))?$`)
	denoFull    = regexp.MustCompile(`^v?(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(-[0-9A-Za-z.-]+)?$`)
)

// denoRange is a package.json range as deno writes it in deno.lock: the
// forms guget has seen deno write, else ok is false.
func denoRange(rng string) (string, bool) {
	rng = strings.TrimSpace(rng)
	if rng == "" || rng == "*" || rng == "x" || rng == "X" {
		return "*", true
	}
	if berryTag.MatchString(rng) && !denoPartial.MatchString(rng) && !strings.HasPrefix(strings.ToLower(rng), "v") {
		return rng, true
	}
	if strings.Contains(rng, "||") {
		var parts []string
		for _, part := range strings.Split(rng, "||") {
			p, ok := denoRange(part)
			if !ok || p == "*" {
				return "", false
			}
			parts = append(parts, p)
		}
		return strings.Join(parts, " || "), true
	}
	if lo, hi, ok := strings.Cut(rng, " - "); ok {
		l, h := denoFull.FindStringSubmatch(strings.TrimSpace(lo)), denoFull.FindStringSubmatch(strings.TrimSpace(hi))
		if l == nil || h == nil || l[4] != "" || h[4] != "" {
			return "", false
		}
		return ">=" + strings.TrimPrefix(strings.TrimSpace(lo), "v") + " <=" + strings.TrimPrefix(strings.TrimSpace(hi), "v"), true
	}
	op := ""
	for _, o := range []string{">=", "<=", "^", "~", "=", "<", ">"} {
		if strings.HasPrefix(rng, o) {
			op, rng = o, strings.TrimSpace(rng[len(o):])
			break
		}
	}
	if strings.ContainsAny(rng, " <>=^~") {
		return "", false
	}
	if f := denoFull.FindStringSubmatch(rng); f != nil {
		v := strings.TrimPrefix(rng, "v")
		major, minor, patch, pre := f[1], f[2], f[3], f[4]
		switch op {
		case "", "=":
			return v, true
		case "<", "<=", ">":
			return op + v, true
		case "^":
			if pre != "" {
				return "^" + v, true
			}
			switch {
			case major != "0" && minor == "0" && patch == "0":
				return major, true
			case major != "0":
				return "^" + v, true
			case minor != "0" && patch == "0":
				return "0." + minor, true
			case minor != "0":
				return "~" + v, true
			}
			return "^" + v, true
		case "~":
			if pre != "" {
				return "", false
			}
			if patch == "0" {
				return major + "." + minor, true
			}
			return "~" + v, true
		}
		return "", false
	}
	p := denoPartial.FindStringSubmatch(rng)
	if p == nil {
		return "", false
	}
	major, minor := p[1], p[2]
	if strings.ContainsAny(minor, "xX*") {
		minor = ""
	}
	if p[3] != "" && !strings.ContainsAny(p[3], "xX*") {
		return "", false // a full version, handled above
	}
	switch op {
	case "", "~":
		if minor == "" {
			return major, true
		}
		return major + "." + minor, true
	case "^":
		if minor == "" {
			if major == "0" {
				return "", false
			}
			return major, true
		}
		if major == "0" {
			if minor == "0" {
				return "", false
			}
			return "0." + minor, true
		}
		return "^" + major + "." + minor + ".0", true
	}
	return "", false
}

// denoStringify writes deno.lock version 5 as deno does.
func denoStringify(specifiers map[string]string, pkgs map[string]*denoPackage, pkgReqs, configDeps []string, extra *denoExtra, cfg *registryConfig) (string, error) {
	var b strings.Builder
	b.WriteString("{\n  \"version\": \"5\"")
	specNames := map[string]int{}
	if len(specifiers) > 0 {
		b.WriteString(",\n  \"specifiers\": {\n")
		for i, req := range slices.Sorted(maps.Keys(specifiers)) {
			if i > 0 {
				b.WriteString(",\n")
			}
			b.WriteString("    " + jsonString(req) + ": " + jsonString(specifiers[req]))
			specNames[denoReqName(req)]++
		}
		b.WriteString("\n  }")
	}
	if len(extra.jsr) > 0 {
		b.WriteString(",\n  \"jsr\": {\n")
		for i, p := range extra.jsr {
			if i > 0 {
				b.WriteString(",\n")
			}
			b.WriteString("    " + jsonString(p.nv) + ": {\n      \"integrity\": " + jsonString(p.integrity))
			var deps []string
			for _, dep := range p.deps {
				if specNames[denoReqName(dep)] == 1 {
					kind, _, _ := strings.Cut(dep, ":")
					dep = kind + ":" + denoReqName(dep)
				}
				deps = append(deps, dep)
			}
			slices.Sort(deps)
			if len(deps) > 0 {
				b.WriteString(",\n      \"dependencies\": [\n")
				for j, dep := range deps {
					if j > 0 {
						b.WriteString(",\n")
					}
					b.WriteString("        " + jsonString(dep))
				}
				b.WriteString("\n      ]")
			}
			b.WriteString("\n    }")
		}
		b.WriteString("\n  }")
	}
	versionsOf := map[string]int{}
	for _, p := range pkgs {
		versionsOf[p.name]++
	}
	ids := slices.Sorted(maps.Keys(pkgs))
	if len(ids) > 0 {
		b.WriteString(",\n  \"npm\": {\n")
		for i, id := range ids {
			if i > 0 {
				b.WriteString(",\n")
			}
			fields, err := denoFields(pkgs[id], versionsOf, cfg)
			if err != nil {
				return "", err
			}
			b.WriteString("    " + jsonString(id) + ": {\n" + strings.Join(fields, ",\n") + "\n    }")
		}
		b.WriteString("\n  }")
	}
	for _, m := range []struct {
		key  string
		keys []string
		vals map[string]string
	}{{"redirects", extra.redirectKeys, extra.redirects}, {"remote", extra.remoteKeys, extra.remote}} {
		if len(m.keys) == 0 {
			continue
		}
		b.WriteString(",\n  " + jsonString(m.key) + ": {\n")
		for i, k := range m.keys {
			if i > 0 {
				b.WriteString(",\n")
			}
			b.WriteString("    " + jsonString(k) + ": " + jsonString(m.vals[k]))
		}
		b.WriteString("\n  }")
	}
	list := func(indent string, items []string) string {
		var b strings.Builder
		b.WriteString("[\n")
		for i, r := range items {
			if i > 0 {
				b.WriteString(",\n")
			}
			b.WriteString(indent + "  " + jsonString(r))
		}
		b.WriteString("\n" + indent + "]")
		return b.String()
	}
	var ws []string
	if len(configDeps) > 0 {
		ws = append(ws, "    \"dependencies\": "+list("    ", configDeps))
	}
	if len(pkgReqs) > 0 {
		ws = append(ws, "    \"packageJson\": {\n      \"dependencies\": "+list("      ", pkgReqs)+"\n    }")
	}
	if len(ws) > 0 {
		b.WriteString(",\n  \"workspace\": {\n" + strings.Join(ws, ",\n") + "\n  }")
	}
	b.WriteString("\n}\n")
	return b.String(), nil
}

// denoReqName is the package a deno.lock requirement (kind:name@range)
// names.
func denoReqName(req string) string {
	_, rest, _ := strings.Cut(req, ":")
	name, _ := splitDescriptor(rest)
	return name
}

// lockStrings is a JSON list's strings.
func lockStrings(v any) []string {
	list, _ := v.([]any)
	var out []string
	for _, x := range list {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// denoExtra is what deno.lock has besides npm packages, which an edit to
// package.json leaves as it is.
type denoExtra struct {
	jsr                      []denoJsrPackage
	redirectKeys, remoteKeys []string
	redirects, remote        map[string]string
}

type denoJsrPackage struct {
	nv, integrity string
	deps          []string // requirements in full, kind:name@range
}

// denoExtras reads deno.lock's jsr packages, redirects and remote modules.
func denoExtras(lock *arbor.Object) (*denoExtra, error) {
	specs := lock.Obj("specifiers")
	byName := map[string][]string{}
	for _, req := range specs.Keys() {
		if !strings.HasPrefix(req, "jsr:") && !strings.HasPrefix(req, "npm:") {
			return nil, refuse("guget does not read %s in deno.lock", req)
		}
		byName[denoReqName(req)] = append(byName[denoReqName(req)], req)
	}
	x := &denoExtra{}
	jsr := lock.Obj("jsr")
	if v := lock.Get("jsr"); v != nil && jsr == nil {
		return nil, fmt.Errorf("deno.lock: jsr is not an object")
	}
	for _, nv := range jsr.Keys() {
		p := jsr.Obj(nv)
		for _, k := range p.Keys() {
			if k != "integrity" && k != "dependencies" {
				return nil, refuse("deno.lock has a jsr %s field guget does not write", k)
			}
		}
		pkg := denoJsrPackage{nv: nv, integrity: p.String("integrity")}
		if pkg.integrity == "" {
			return nil, fmt.Errorf("deno.lock: %s has no integrity", nv)
		}
		for _, dep := range lockStrings(p.Get("dependencies")) {
			kind, rest, _ := strings.Cut(dep, ":")
			if kind != "jsr" && kind != "npm" {
				return nil, refuse("guget does not read %s in deno.lock", dep)
			}
			if _, rng := splitDescriptor(rest); rng == "" {
				// Written short: the one requirement of that name.
				reqs := byName[rest]
				if len(reqs) != 1 || !strings.HasPrefix(reqs[0], kind+":") {
					return nil, fmt.Errorf("deno.lock: %s needs %s, which it does not lock", nv, dep)
				}
				dep = reqs[0]
			}
			if specs.String(dep) == "" {
				return nil, fmt.Errorf("deno.lock: %s needs %s, which it does not lock", nv, dep)
			}
			pkg.deps = append(pkg.deps, dep)
		}
		x.jsr = append(x.jsr, pkg)
	}
	for _, m := range []struct {
		key  string
		keys *[]string
		vals *map[string]string
	}{{"redirects", &x.redirectKeys, &x.redirects}, {"remote", &x.remoteKeys, &x.remote}} {
		obj := lock.Obj(m.key)
		keys, vals := lock.Strings(m.key)
		if len(keys) != obj.Len() || lock.Has(m.key) && obj == nil {
			return nil, fmt.Errorf("deno.lock: %s is not a map of strings", m.key)
		}
		*m.keys, *m.vals = keys, vals
	}
	return x, nil
}

// denoConfigKeys are the deno.json fields that change what deno resolves
// or where it locks it; guget leaves such a project to deno.
var denoConfigKeys = []string{"workspace", "links", "patch", "scopes", "lock", "importMap"}

// denoConfigMatches checks that deno.json's imports are what deno.lock
// has as the workspace's dependencies, so an install changes nothing but
// what package.json asks for.
func denoConfigMatches(dir string, read func(string) ([]byte, error), locked []string) error {
	var deps []string
	found := false
	for _, name := range []string{"deno.json", "deno.jsonc"} {
		data, err := read(filepath.Join(dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if found {
			return refuse("deno.json and deno.jsonc")
		}
		found = true
		var cfg map[string]json.RawMessage
		if err := json.Unmarshal(stripJSONCTrailingCommas(stripJSONComments(data)), &cfg); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		for _, k := range denoConfigKeys {
			if _, ok := cfg[k]; ok {
				return refuse("%s has %s", name, k)
			}
		}
		var imports map[string]any
		if raw, ok := cfg["imports"]; ok {
			if err := json.Unmarshal(raw, &imports); err != nil {
				return fmt.Errorf("%s: imports: %w", name, err)
			}
		}
		for _, v := range imports {
			target, ok := v.(string)
			if !ok {
				return fmt.Errorf("%s: imports: %v is not a string", name, v)
			}
			req, ok, err := denoImportReq(target)
			if err != nil {
				return err
			}
			if ok && !slices.Contains(deps, req) {
				deps = append(deps, req)
			}
		}
	}
	slices.Sort(deps)
	if !slices.Equal(deps, locked) {
		return refuse("deno.lock does not match deno.json")
	}
	return nil
}

// denoImportReq is an import map target's requirement as deno.lock writes
// it; ok is false for a target that is not a jsr or npm package.
func denoImportReq(target string) (string, bool, error) {
	kind, rest, ok := strings.Cut(target, ":")
	if !ok || kind != "jsr" && kind != "npm" {
		return "", false, nil
	}
	rest = strings.TrimPrefix(rest, "/")
	// name[@range][/subpath]
	slash := strings.IndexByte(rest, '/')
	if strings.HasPrefix(rest, "@") && slash >= 0 {
		if next := strings.IndexByte(rest[slash+1:], '/'); next >= 0 {
			slash += 1 + next
		} else {
			slash = -1
		}
	}
	at := strings.IndexByte(rest[min(1, len(rest)):], '@')
	if at >= 0 {
		at++
	}
	name, rng := rest, ""
	switch {
	case at > 0 && (slash < 0 || at < slash):
		name, rng = rest[:at], rest[at+1:]
		if i := strings.IndexByte(rng, '/'); i >= 0 {
			rng = rng[:i]
		}
	case slash >= 0:
		name = rest[:slash]
	}
	norm, ok := denoRange(rng)
	if !ok || name == "" {
		return "", false, refuse("guget does not know how deno writes %s", target)
	}
	return kind + ":" + name + "@" + norm, true, nil
}

// stripJSONComments blanks // and /* */ comments outside strings.
func stripJSONComments(data []byte) []byte {
	out := make([]byte, 0, len(data))
	for i := 0; i < len(data); i++ {
		c := data[i]
		switch {
		case c == '"':
			j := i + 1
			for ; j < len(data) && data[j] != '"'; j++ {
				if data[j] == '\\' {
					j++
				}
			}
			end := min(j+1, len(data))
			out = append(out, data[i:end]...)
			i = end - 1
		case c == '/' && i+1 < len(data) && data[i+1] == '/':
			for i < len(data) && data[i] != '\n' {
				i++
			}
			out = append(out, '\n')
		case c == '/' && i+1 < len(data) && data[i+1] == '*':
			end := strings.Index(string(data[i+2:]), "*/")
			if end < 0 {
				return append(out, ' ')
			}
			i += 2 + end + 1
			out = append(out, ' ')
		default:
			out = append(out, c)
		}
	}
	return bytes.TrimPrefix(out, []byte("\xEF\xBB\xBF"))
}

// denoFields are a package's lines in deno.lock.
func denoFields(p *denoPackage, versionsOf map[string]int, cfg *registryConfig) ([]string, error) {
	const in = "      "
	list := func(key string, items []string) string {
		var b strings.Builder
		b.WriteString(in + jsonString(key) + ": [\n")
		for i, s := range items {
			if i > 0 {
				b.WriteString(",\n")
			}
			b.WriteString(in + "  " + jsonString(s))
		}
		b.WriteString("\n" + in + "]")
		return b.String()
	}
	inline := func(key string, items []string) string {
		quoted := make([]string, len(items))
		for i, s := range items {
			quoted[i] = jsonString(s)
		}
		return in + jsonString(key) + ": [" + strings.Join(quoted, ", ") + "]"
	}
	// Dependencies are in the order of the names the package gives them.
	edges := slices.Clone(p.deps)
	key := func(e denoEdge) string {
		if e.alias != "" {
			return e.alias
		}
		return e.name
	}
	slices.SortFunc(edges, func(a, b denoEdge) int { return strings.Compare(key(a), key(b)) })
	var deps, opt, optPeers []string
	peerEdges := slices.Clone(p.optPeers)
	slices.SortFunc(peerEdges, func(a, b denoEdge) int { return strings.Compare(key(a), key(b)) })
	for _, e := range peerEdges {
		s := e.name
		switch {
		case e.alias != "":
			s = e.alias + "@npm:" + e.name + "@" + e.to
		case versionsOf[e.name] > 1:
			s += "@" + e.to
		}
		optPeers = append(optPeers, s)
	}
	for _, e := range edges {
		s := e.name
		switch {
		case e.alias != "":
			s = e.alias + "@npm:" + e.name + "@" + e.to
		case versionsOf[e.name] > 1:
			s += "@" + e.to
		}
		if e.optional {
			opt = append(opt, s)
		} else {
			deps = append(deps, s)
		}
	}
	var out []string
	if p.fields != nil {
		// A locked package keeps its fields, in deno's order; its
		// dependencies are written again, since how they are named depends
		// on the graph, and deprecated as the registry has it now.
		order := []string{"integrity", "dependencies", "optionalDependencies", "optionalPeers", "os", "cpu", "deprecated", "scripts", "bin", "tarball"}
		var keys []string
		for _, k := range order {
			if k == "deprecated" && p.deprecated != nil {
				if *p.deprecated {
					keys = append(keys, k)
				}
			} else if p.fields.Has(k) {
				keys = append(keys, k)
			}
		}
		for _, k := range p.fields.Keys() {
			if !slices.Contains(order, k) {
				return nil, refuse("deno.lock has a %s field guget does not write", k)
			}
		}
		for _, k := range keys {
			switch k {
			case "deprecated":
				out = append(out, in+`"deprecated": true`)
			case "dependencies":
				out = append(out, list(k, deps))
			case "optionalDependencies":
				out = append(out, list(k, opt))
			case "optionalPeers":
				out = append(out, list(k, optPeers))
			default:
				v, err := json.Marshal(p.fields.Get(k))
				if err != nil {
					return nil, err
				}
				switch k {
				case "integrity", "deprecated", "scripts", "bin", "tarball":
					out = append(out, in+jsonString(k)+": "+string(v))
				case "os", "cpu":
					items, _ := p.fields.Get(k).([]any)
					var ss []string
					for _, x := range items {
						s, _ := x.(string)
						ss = append(ss, s)
					}
					out = append(out, inline(k, ss))
				default:
					return nil, refuse("deno.lock has a %s field guget does not write", k)
				}
			}
		}
		return out, nil
	}
	m := p.manifest
	dist := m.Obj("dist")
	integrity := dist.String("integrity")
	if integrity == "" {
		integrity = dist.String("shasum")
	}
	if integrity == "" {
		return nil, refuse("%s has no integrity", p.id())
	}
	out = append(out, in+`"integrity": `+jsonString(integrity))
	if len(deps) > 0 {
		out = append(out, list("dependencies", deps))
	}
	if len(opt) > 0 {
		out = append(out, list("optionalDependencies", opt))
	}
	for _, k := range []string{"os", "cpu"} {
		if v := m.Get(k); v != nil {
			items, ok := v.([]any)
			if !ok {
				return nil, refuse("%s has %s that is not a list", p.id(), k)
			}
			var ss []string
			for _, x := range items {
				s, ok := x.(string)
				if !ok {
					return nil, refuse("%s has %s that is not a list", p.id(), k)
				}
				ss = append(ss, s)
			}
			if len(ss) > 0 {
				out = append(out, inline(k, ss))
			}
		}
	}
	if d := m.Get("deprecated"); d != nil && d != "" && d != false {
		out = append(out, in+`"deprecated": true`)
	}
	if scripts := m.Obj("scripts"); scripts != nil {
		for _, s := range []string{"preinstall", "install", "postinstall"} {
			if scripts.String(s) != "" {
				out = append(out, in+`"scripts": true`)
				break
			}
		}
	}
	if m.Get("bin") != nil {
		out = append(out, in+`"bin": true`)
	}
	tarball := dist.String("tarball")
	_, base := splitScope(p.name)
	if tarball != DefaultRegistry+p.name+"/-/"+base+"-"+p.version+".tgz" {
		out = append(out, in+`"tarball": `+jsonString(tarball))
	}
	return out, nil
}
