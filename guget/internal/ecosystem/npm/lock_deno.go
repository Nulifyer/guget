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
)

func init() { lockFormats["deno.lock"] = writeDenoLock }

// denoPackage is one npm package of a deno.lock.
type denoPackage struct {
	nv         denoNV
	id         string        // name@version and the peers deno names it with
	fields     *arbor.Object // as locked; nil for a new one
	manifest   *arbor.Object // a new one's
	deps       []denoEdge
	deprecated bool // as the registry has it now
}

// denoBase is a version without the peers deno appends to it.
func denoBase(version string) string {
	v, _, _ := strings.Cut(version, "_")
	return v
}

type denoEdge struct {
	key      string // the package's name for it
	to       *denoID
	optional bool
	optPeer  bool
}

// writeDenoLock writes deno.lock (version 5) as deno install (2.9) writes
// it after package.json changed. Deno keeps one version of a package
// where it can: a requirement takes the newest version the graph already
// has that allows it, and a new version, the latest dist-tag when it fits,
// else the newest, joins only when none does; then every requirement
// moves to the newest version in the graph that all of the package's
// requirements allow, or else that it allows itself, and what nothing
// reaches is dropped. A package with peers is locked under the peers it
// has (resolveDeno). It asks the registries .npmrc names, and runs no
// deno. A change to deno.json and one that makes deno resolve jsr
// packages again are left to deno.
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
	var order []string // as deno takes them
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
			order = append(order, req)
			roots[req] = rootReq{name: spec.name, rng: spec.rng, dep: dep, pin: pins[dep], pick: pick}
		}
	}

	pkgReqs := slices.Sorted(maps.Keys(roots))
	slices.SortStableFunc(order, func(a, b string) int { return cmp.Compare(roots[a].dep, roots[b].dep) })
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

	// The lockfile's packages, by id.
	entries := map[string]*arbor.Object{}
	locked := map[string]*denoLocked{}
	byName := map[string][]string{}
	npm := lock.Obj("npm")
	for _, id := range npm.Keys() {
		parsed, ok := parseDenoID(id)
		if !ok {
			return nil, nil, refuse("guget does not read %s in deno.lock", id)
		}
		entries[id] = npm.Obj(id)
		locked[id] = &denoLocked{id: parsed, deps: map[string]string{}}
		byName[parsed.nv.name] = append(byName[parsed.nv.name], id)
	}
	for id, p := range locked {
		var alike []string
		for _, field := range []string{"dependencies", "optionalDependencies", "optionalPeers"} {
			for _, s := range lockStrings(entries[id].Get(field)) {
				key, to := s, s
				if a, target, ok := strings.Cut(s, "@npm:"); ok && a != "" {
					key, to = a, target // an alias: alias@npm:name@version
				} else if name, version := splitDescriptor(s); version != "" {
					key = name
				} else if ids := byName[s]; len(ids) == 1 {
					to = ids[0]
				}
				if locked[to] == nil {
					return nil, nil, fmt.Errorf("deno.lock: %s needs %s, which it does not lock", id, s)
				}
				if field != "dependencies" {
					alike = append(alike, field+" "+key)
				}
				p.deps[key] = to
			}
		}
		for _, field := range []string{"os", "cpu"} {
			alike = append(alike, field+" "+strings.Join(lockStrings(entries[id].Get(field)), " "))
		}
		p.alike = strings.Join(alike, "\n")
	}

	if !repicked && slices.Equal(pkgReqs, lockStrings(ws.Obj("packageJson").Get("dependencies"))) {
		// What deno resolves is as it was.
		return data, nil, nil
	}
	reqs := slices.Clone(order)
	for _, req := range slices.Sorted(maps.Keys(roots)) {
		if !slices.Contains(reqs, req) {
			reqs = append(reqs, req)
		}
	}
	ask := make([]denoRoot, len(reqs))
	reached := map[denoNV]bool{}
	var reach func(id string)
	reach = func(id string) {
		p := locked[id]
		if reached[p.id.nv] {
			return
		}
		reached[p.id.nv] = true
		for _, to := range p.deps {
			reach(to)
		}
	}
	for i, req := range reqs {
		r := roots[req]
		rng, ok := parseDenoReq(cmp.Or(r.pick, r.rng))
		if !ok {
			return nil, nil, refuse("guget does not read %s in deno.lock", req)
		}
		ask[i] = denoRoot{name: r.name, req: rng, pin: r.pin}
		if v := lockedTo(req, r.name); v != "" {
			ask[i].id = r.name + "@" + v
			if locked[ask[i].id] == nil {
				return nil, nil, fmt.Errorf("deno.lock: %s is %s, which it does not lock", req, v)
			}
			reach(ask[i].id)
		}
	}
	fetcher := &lockFetcher{reg: &lockRegistry{c: a.client, cfg: a.client.config(dir, "deno")}}
	reg := &denoRegistry{fetch: fetcher, docs: map[string]*denoDoc{}, errs: map[string]error{}, deps: map[denoNV][]denoEntry{}}
	// Deno reads every package again after a change: all but the new ones
	// are known now.
	if err := reg.load(ctx, slices.Collect(maps.Keys(byName))); err != nil {
		return nil, nil, err
	}
	for _, r := range roots {
		if r.pick == "" {
			continue
		}
		if err := reg.load(ctx, []string{r.name}); err != nil {
			return nil, nil, err
		}
		doc, err := reg.doc(r.name)
		if err != nil {
			return nil, nil, err
		}
		if _, ok := doc.versions[r.pick]; !ok {
			return nil, nil, refuse("the registry has no %s@%s", r.name, r.pick)
		}
		if !doc.allowed(r.pick) {
			return nil, nil, refuse("deno holds %s@%s back: too new", r.name, r.pick)
		}
	}
	got, err := resolveDeno(ctx, reg, locked, ask)
	if err != nil {
		return nil, nil, err
	}

	resolved := map[string]string{}
	var held []string
	for i, req := range reqs {
		r, id := roots[req], got.roots[i]
		resolved[req] = id.suffixed()
		if r.pin != "" && r.pin != id.nv.version && satisfiesRange(r.rng, r.pin) {
			held = append(held, fmt.Sprintf("%s stays at %s: deno keeps one version where it can", r.name, id.nv.version))
		}
	}
	slices.Sort(held)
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

	lockedAs := map[denoNV]*arbor.Object{}
	for id, p := range locked {
		lockedAs[p.id.nv] = entries[id]
	}
	final := map[string]*denoPackage{}
	has := map[denoNV]bool{}
	named := map[string]bool{}
	var added []string
	for _, id := range slices.Sorted(maps.Keys(got.packages)) {
		out := got.packages[id]
		nv := out.id.nv
		doc, err := reg.doc(nv.name)
		if err != nil {
			return nil, nil, err
		}
		meta, ok := doc.Versions[nv.version]
		if !ok {
			return nil, nil, refuse("%s is no longer in the registry", nv)
		}
		p := &denoPackage{nv: nv, id: id, fields: lockedAs[nv], deprecated: meta.denoDeprecated()}
		if p.fields == nil && !has[nv] {
			added = append(added, nv.String())
		}
		has[nv], named[nv.name] = true, true
		optional := meta.OptionalDependencies.strings()
		for _, key := range slices.Sorted(maps.Keys(out.deps)) {
			_, opt := optional[key]
			p.deps = append(p.deps, denoEdge{key: key, to: out.deps[key], optional: opt, optPeer: meta.PeerDependenciesMeta[key].Optional})
		}
		final[id] = p
	}
	mans, err := fetcher.manifests(ctx, added)
	if err != nil {
		return nil, nil, err
	}
	for _, p := range final {
		p.manifest = mans[p.nv.String()]
	}
	var rebuilt []string
	for nv := range reached {
		if !has[nv] && named[nv.name] && !slices.Contains(rebuilt, nv.name) {
			rebuilt = append(rebuilt, nv.name)
		}
	}
	slices.Sort(rebuilt)
	ecosystem.NoteRebuilt(ctx, lockfile, rebuilt)
	text, err := denoStringify(resolved, final, pkgReqs, configDeps, extra)
	if err != nil {
		return nil, nil, err
	}
	if text == string(data) {
		return data, held, nil
	}
	return []byte(text), held, nil
}

// denoStringify writes deno.lock version 5 as deno does.
func denoStringify(specifiers map[string]string, pkgs map[string]*denoPackage, pkgReqs, configDeps []string, extra *denoExtra) (string, error) {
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
		versionsOf[p.nv.name]++
	}
	ids := slices.Sorted(maps.Keys(pkgs))
	if len(ids) > 0 {
		b.WriteString(",\n  \"npm\": {\n")
		for i, id := range ids {
			if i > 0 {
				b.WriteString(",\n")
			}
			fields, err := denoFields(pkgs[id], versionsOf)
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

// denoImportRange is the versions deno reads in an import: one partial
// version, with ~ or ^ or neither, or a dist-tag. It allows no range that
// only package.json may have.
var denoImportRange = regexp.MustCompile(`^(?:[~^]?(?:[xX*]|0|[1-9]\d*)(?:\.(?:[xX*]|0|[1-9]\d*)){0,2}|[~^]?(?:(?:[xX*]|0|[1-9]\d*)\.){2}(?:[xX*]|0|[1-9]\d*)(?:-[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?|[a-zA-Z][a-zA-Z-]*)$`)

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
	if !ok || name == "" || rng != "" && !denoImportRange.MatchString(rng) {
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
func denoFields(p *denoPackage, versionsOf map[string]int) ([]string, error) {
	const in = "      "
	var out []string
	field := func(key, value string) { out = append(out, in+jsonString(key)+": "+value) }
	list := func(key string, items []string) {
		if len(items) == 0 {
			return
		}
		var b strings.Builder
		for i, s := range items {
			if i > 0 {
				b.WriteString(",\n")
			}
			b.WriteString(in + "  " + jsonString(s))
		}
		field(key, "[\n"+b.String()+"\n"+in+"]")
	}
	inline := func(key string, items []string) {
		if len(items) == 0 {
			return
		}
		quoted := make([]string, len(items))
		for i, s := range items {
			quoted[i] = jsonString(s)
		}
		field(key, "["+strings.Join(quoted, ", ")+"]")
	}
	// Dependencies are in the order of the names the package gives them.
	var deps, optional, optPeers []string
	for _, e := range p.deps {
		s := e.to.nv.name
		switch {
		case e.key != s:
			s = e.key + "@npm:" + e.to.String()
		case versionsOf[s] > 1:
			s = e.to.String()
		}
		if e.optional {
			optional = append(optional, s)
		} else {
			deps = append(deps, s)
		}
		if e.optPeer {
			optPeers = append(optPeers, s)
		}
	}
	lists := func() {
		list("dependencies", deps)
		list("optionalDependencies", optional)
		list("optionalPeers", optPeers)
	}
	if p.fields != nil {
		// A locked version keeps its fields, in deno's order. How its
		// dependencies are named depends on the graph, and the registry may
		// have deprecated it since.
		known := []string{"integrity", "dependencies", "optionalDependencies", "optionalPeers", "os", "cpu", "deprecated", "scripts", "bin", "tarball"}
		for _, k := range p.fields.Keys() {
			if !slices.Contains(known, k) {
				return nil, refuse("deno.lock has a %s field guget does not write", k)
			}
		}
		keep := func(keys ...string) error {
			for _, k := range keys {
				if p.fields.Has(k) {
					v, err := json.Marshal(p.fields.Get(k))
					if err != nil {
						return err
					}
					field(k, string(v))
				}
			}
			return nil
		}
		if err := keep("integrity"); err != nil {
			return nil, err
		}
		lists()
		inline("os", lockStrings(p.fields.Get("os")))
		inline("cpu", lockStrings(p.fields.Get("cpu")))
		if p.deprecated {
			field("deprecated", "true")
		}
		return out, keep("scripts", "bin", "tarball")
	}
	m := p.manifest
	dist := m.Obj("dist")
	integrity := cmp.Or(dist.String("integrity"), dist.String("shasum"))
	if integrity == "" {
		return nil, refuse("%s has no integrity", p.nv)
	}
	field("integrity", jsonString(integrity))
	lists()
	for _, k := range []string{"os", "cpu"} {
		if v := m.Get(k); v != nil {
			items, ok := v.([]any)
			if ss := lockStrings(v); ok && len(ss) == len(items) {
				inline(k, ss)
			} else {
				return nil, refuse("%s has %s that is not a list", p.nv, k)
			}
		}
	}
	if p.deprecated {
		field("deprecated", "true")
	}
	if scripts := m.Obj("scripts"); scripts.String("preinstall") != "" || scripts.String("install") != "" || scripts.String("postinstall") != "" {
		field("scripts", "true")
	}
	if m.Get("bin") != nil {
		field("bin", "true")
	}
	_, base := splitScope(p.nv.name)
	if tarball := dist.String("tarball"); tarball != DefaultRegistry+p.nv.name+"/-/"+base+"-"+p.nv.version+".tgz" {
		field("tarball", jsonString(tarball))
	}
	return out, nil
}
