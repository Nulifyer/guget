package npm

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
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
	name, version string
	fields        *arbor.Object // as locked; nil for a new one
	manifest      *arbor.Object
	deps          []denoEdge
}

type denoEdge struct {
	name, rng string // rng is "" for a locked edge whose range is not known yet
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
// moves to the newest version in the graph it allows, and what nothing
// reaches is dropped. It asks the registries .npmrc names, and runs no
// deno. deno.json, jsr and remote modules, workspaces, peer dependencies,
// and a requirement whose version depends on the order deno resolves in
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
		if k != "version" && k != "specifiers" && k != "npm" && k != "workspace" {
			return nil, nil, refuse("deno.lock has %s", k)
		}
	}
	if ws := lock.Obj("workspace"); ws != nil {
		for _, k := range ws.Keys() {
			if k != "packageJson" {
				return nil, nil, refuse("deno.lock has workspace %s", k)
			}
		}
	}
	dir := filepath.Dir(lockfile)
	for _, name := range []string{"deno.json", "deno.jsonc"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			return nil, nil, refuse("%s", name)
		}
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
	pins := map[string]string{}
	for _, mv := range moves {
		if mv.Refresh {
			return nil, nil, refuse("deno moves only what package.json asks for")
		}
		pins[mv.Name] = mv.Version
	}

	// The root's requirements, as deno writes them.
	type rootReq struct{ name, rng, pin string }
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
			if prev, ok := roots[req]; ok {
				if prev.pin == "" {
					prev.pin = pins[dep]
					roots[req] = prev
				}
				continue
			}
			roots[req] = rootReq{name: spec.name, rng: spec.rng, pin: pins[dep]}
		}
	}

	// The lockfile's packages, and what its requirements still reach.
	locked := map[string]*denoPackage{}
	byName := map[string][]string{}
	npm := lock.Obj("npm")
	for _, id := range npm.Keys() {
		if strings.Contains(id, "_") {
			return nil, nil, refuse("deno.lock has peer dependencies")
		}
		name, version := splitDescriptor(id)
		locked[id] = &denoPackage{name: name, version: version, fields: npm.Obj(id)}
		byName[name] = append(byName[name], id)
	}
	for _, p := range locked {
		for _, field := range []string{"dependencies", "optionalDependencies"} {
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
				p.deps = append(p.deps, denoEdge{name: name, alias: alias, optional: field == "optionalDependencies", to: version})
			}
		}
	}
	specs := lock.Obj("specifiers")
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
		if v := specs.String(req); v != "" {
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
	type need struct {
		name, rng, pin string
	}
	var queue []need
	for _, req := range slices.Sorted(maps.Keys(roots)) {
		r := roots[req]
		if specs.String(req) == "" {
			queue = append(queue, need{name: r.name, rng: r.rng, pin: r.pin})
		}
	}
	fresh := map[string]*denoPackage{}
	type addition struct {
		n need
		v string
	}
	var additions []addition
	docs := map[string]*arbor.Packument{}
	for len(queue) > 0 {
		var round []need
		for _, n := range queue {
			if !satisfiedBy(base[n.name], n.rng) {
				round = append(round, n)
			}
		}
		queue = nil
		if len(round) == 0 {
			break
		}
		var names []string
		for _, n := range round {
			if docs[n.name] == nil && !slices.Contains(names, n.name) {
				names = append(names, n.name)
			}
		}
		got, err := reg.packuments(ctx, names)
		if err != nil {
			return nil, nil, err
		}
		maps.Copy(docs, got)
		var keys []string
		var adds []addition
		for _, n := range round {
			v, ok := yarnPick(docs[n.name], n.rng)
			if !ok {
				return nil, nil, fmt.Errorf("no version of %s matches %q", n.name, n.rng)
			}
			if n.pin != "" && n.pin != v && satisfiesRange(n.rng, n.pin) && hasVersion(docs[n.name], n.pin) {
				v = n.pin
			}
			if denoDeprecatedChoice(docs[n.name], n.rng, v) {
				return nil, nil, refuse("guget does not know whether deno takes deprecated %s@%s", n.name, v)
			}
			adds = append(adds, addition{n, v})
			id := n.name + "@" + v
			if fresh[id] == nil && locked[id] == nil && !slices.Contains(keys, id) {
				keys = append(keys, id)
			}
		}
		additions = append(additions, adds...)
		mans, err := reg.manifests(ctx, keys)
		if err != nil {
			return nil, nil, err
		}
		for _, ad := range adds {
			id := ad.n.name + "@" + ad.v
			have(ad.n.name, ad.v)
			if fresh[id] != nil || inGraph[id] != nil {
				continue
			}
			if p := locked[id]; p != nil {
				// A version the lockfile had, no longer reached until now.
				reach(id)
				continue
			}
			p, err := denoFreshPackage(mans[id])
			if err != nil {
				return nil, nil, err
			}
			fresh[id] = p
			inGraph[id] = p
			for _, e := range p.deps {
				queue = append(queue, need{name: e.name, rng: e.rng})
			}
		}
	}
	// A requirement that no locked version allows gets its own pick
	// whatever order deno takes them in only when no other new version
	// allows it.
	for _, ad := range additions {
		for v := range versions[ad.n.name] {
			if v != ad.v && !slices.Contains(base[ad.n.name], v) && satisfiesRange(ad.n.rng, v) {
				return nil, nil, refuse("deno's order decides which %s it takes", ad.n.name)
			}
		}
	}

	// Every requirement takes the newest version in the graph it allows.
	newest := func(name, rng string) (string, bool) {
		var best npmsemver.Version
		found := ""
		for v := range versions[name] {
			sv, err := npmsemver.Parse(v)
			if err != nil || !satisfiesRange(rng, v) {
				continue
			}
			if found == "" || npmsemver.Compare(sv, best) > 0 {
				best, found = sv, v
			}
		}
		return found, found != ""
	}
	var manifestNeeded []string
	for id, p := range inGraph {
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
	mans, err := reg.manifests(ctx, manifestNeeded)
	if err != nil {
		return nil, nil, err
	}
	for _, id := range manifestNeeded {
		p := inGraph[id]
		deps, err := stringMap(mans[id], "dependencies")
		if err != nil {
			return nil, nil, err
		}
		opt, err := stringMap(mans[id], "optionalDependencies")
		if err != nil {
			return nil, nil, err
		}
		maps.Copy(deps, opt)
		for i := range p.deps {
			e := &p.deps[i]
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
	final := map[string]*denoPackage{}
	var visit func(name, rng, fixed string) (string, error)
	visit = func(name, rng, fixed string) (string, error) {
		v := fixed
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
	for req, r := range roots {
		v, err := visit(r.name, r.rng, "")
		if err != nil {
			return nil, nil, err
		}
		resolved[req] = v
		if r.pin != "" && r.pin != v && satisfiesRange(r.rng, r.pin) {
			held = append(held, fmt.Sprintf("%s stays at %s: deno keeps one version where it can", r.name, v))
		}
	}
	text, err := denoStringify(resolved, final, slices.Sorted(maps.Keys(roots)), reg.reg.cfg)
	if err != nil {
		return nil, nil, err
	}
	if text == string(data) {
		return data, held, nil
	}
	return []byte(text), held, nil
}

func satisfiedBy(versions []string, rng string) bool {
	for _, v := range versions {
		if satisfiesRange(rng, v) {
			return true
		}
	}
	return false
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
func denoStringify(specifiers map[string]string, pkgs map[string]*denoPackage, roots []string, cfg *registryConfig) (string, error) {
	var b strings.Builder
	b.WriteString("{\n  \"version\": \"5\"")
	if len(specifiers) > 0 {
		b.WriteString(",\n  \"specifiers\": {\n")
		for i, req := range slices.Sorted(maps.Keys(specifiers)) {
			if i > 0 {
				b.WriteString(",\n")
			}
			b.WriteString("    " + jsonString(req) + ": " + jsonString(specifiers[req]))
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
	b.WriteString(",\n  \"workspace\": {\n    \"packageJson\": {\n      \"dependencies\": [\n")
	for i, r := range roots {
		if i > 0 {
			b.WriteString(",\n")
		}
		b.WriteString("        " + jsonString(r))
	}
	b.WriteString("\n      ]\n    }\n  }\n}\n")
	return b.String(), nil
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
	var deps, opt []string
	for _, e := range p.deps {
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
	slices.Sort(deps)
	slices.Sort(opt)
	var out []string
	if p.fields != nil {
		// A locked package keeps its fields; its dependencies are written
		// again, since how they are named depends on the graph.
		for _, k := range p.fields.Keys() {
			switch k {
			case "dependencies":
				out = append(out, list(k, deps))
			case "optionalDependencies":
				out = append(out, list(k, opt))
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
