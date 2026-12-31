package pnpmlock

import (
	"maps"
	"strings"
)

// Overrides: a plain "name": spec entry sets the spec of every dependency
// on name, a project's own included, and the importer records the spec it
// set. When overrides change, pnpm 10 and 11 agree on the dependencies an
// exact version now overrides; a range or a removed override they resolve
// differently, so those are refused.

// plainName reports whether key names a package alone, without a parent
// or a version selector.
func plainName(key string) bool {
	name := key
	if strings.HasPrefix(name, "@") {
		slash := strings.IndexByte(name, '/')
		if slash < 2 {
			return false
		}
		name = name[slash+1:]
	}
	return name != "" && !strings.ContainsAny(name, "@>/ \t") && !strings.HasPrefix(key, "$")
}

func (b *builder) readOverrides() error {
	b.overrides = map[string]string{}
	for _, o := range b.in.Overrides {
		if !plainName(o.Key) {
			return unsupported("the override %s is not a plain package name", o.Key)
		}
		if kind, _ := selectorKind(o.Spec); kind == "" {
			return unsupported("the override of %s is not a registry version", o.Key)
		}
		if _, ok := b.overrides[o.Key]; ok {
			return unsupported("%s is overridden twice", o.Key)
		}
		b.overrides[o.Key] = o.Spec
	}
	b.oldOverrides = map[string]string{}
	old := b.lf.Get("overrides")
	for i, k := range old.KeyList() {
		v := old.Vals[i]
		if v.Kind != Str || !plainName(k) {
			return unsupported("the lockfile's override %s is not a plain package name", k)
		}
		b.oldOverrides[k] = v.S
	}
	b.changedOverrides = map[string]bool{}
	for k, v := range b.overrides {
		if old, ok := b.oldOverrides[k]; !ok || old != v {
			b.changedOverrides[k] = true
		}
	}
	for k := range b.oldOverrides {
		if _, ok := b.overrides[k]; !ok {
			b.changedOverrides[k] = true
		}
	}
	if len(b.changedOverrides) == 0 && len(b.overrides) > 0 {
		keys := old.KeyList()
		for i, o := range b.in.Overrides {
			if keys[i] != o.Key {
				return unsupported("its overrides are in another order")
			}
		}
	}
	return nil
}

// override is the spec pnpm resolves for a dependency on alias with spec.
func (b *builder) override(alias, spec string) string {
	if o, ok := b.overrides[alias]; ok {
		return o
	}
	return spec
}

// overrideMove is what a change of overrides does to a dependency the
// lockfile keeps, on alias with spec, now locked at version: the version
// it moves to, or "" when it stays.
func (b *builder) overrideMove(alias, spec, version string) (string, error) {
	if !b.changedOverrides[alias] {
		return "", nil
	}
	before := spec
	if o, ok := b.oldOverrides[alias]; ok {
		before = o
	}
	after := b.override(alias, spec)
	if before == after {
		return "", nil
	}
	if _, ok := b.overrides[alias]; !ok {
		return "", unsupported("the override of %s is removed", alias)
	}
	if kind, v := selectorKind(after); kind != kindVersion {
		return "", unsupported("the override of %s is not an exact version", alias)
	} else if v == version {
		return "", nil
	}
	return b.pick(alias, after, nil)
}

// overridePeers is m with each peer that is overridden in the override's
// range, which pnpm writes in place of the package's own.
func (b *builder) overridePeers(m *Manifest) (*Manifest, error) {
	out := m
	for name := range m.PeerDependencies {
		spec, ok := b.overrides[name]
		if !ok {
			continue
		}
		if kind, _ := selectorKind(spec); kind != kindVersion && kind != kindRange {
			// pnpm makes it a dependency then.
			return nil, unsupported("the override of %s is not a version, and %s@%s takes it as a peer", name, m.Name, m.Version)
		}
		if out == m {
			c := *m
			c.PeerDependencies = maps.Clone(m.PeerDependencies)
			out = &c
		}
		out.PeerDependencies[name] = spec
	}
	return out, nil
}

// readPeersAgain gives the lockfile's packages the peer ranges they have
// under the overrides that changed.
func (b *builder) readPeersAgain() error {
	if len(b.changedOverrides) == 0 {
		return nil
	}
	pkgs := b.pkgs.Clone()
	for i, id := range pkgs.KeyList() {
		peers := pkgs.Vals[i].Get("peerDependencies")
		changed := false
		for _, name := range peers.KeyList() {
			if !b.changedOverrides[name] {
				continue
			}
			changed = true
			// pnpm 11, and 12 before 12.21.0, may change the lockfile in
			// place then, and later 12 picks a peer again whose override
			// is gone.
			if _, stays := b.overrides[name]; b.in.Major == 11 || b.in.Major == 12 && (!stays || !b.in.since(12, "12.21.0")) {
				return unsupported("the override of %s changes the peer range pnpm records for %s", name, id)
			}
		}
		if !changed {
			continue
		}
		name, version, _ := splitDepPath(id)
		m, err := b.manifest(name, version)
		if err != nil {
			return fetchError(name, err)
		}
		pkgs.Vals[i].Delete("peerDependencies")
		pkgs.Vals[i].Delete("peerDependenciesMeta")
		setPeers(pkgs.Vals[i], name, m)
	}
	b.pkgs = pkgs
	return nil
}

// overridesNode is the overrides section pnpm writes, in the order it
// reads them.
func (b *builder) overridesNode() *Node {
	if len(b.in.Overrides) == 0 {
		return nil
	}
	n := NewMap()
	for _, o := range b.in.Overrides {
		n.Set(o.Key, NewStr(o.Spec))
	}
	return n
}
