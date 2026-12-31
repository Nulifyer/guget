package pnpmlock

import "strings"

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

// checkOverriddenPeers refuses where pnpm writes an override into the range
// a package of out asks its peer for, or takes a removed one out of it.
func (b *builder) checkOverriddenPeers(out *Node) error {
	pkgs := out.Get("packages")
	for i, id := range pkgs.KeyList() {
		peers := pkgs.Vals[i].Get("peerDependencies")
		same := Equal(peers, b.pkgs.Get(id).Get("peerDependencies"))
		for _, name := range peers.KeyList() {
			spec, overridden := b.overrides[name]
			if overridden && peers.Str(name) == spec || same && !b.changedOverrides[name] {
				continue
			}
			if overridden || b.changedOverrides[name] {
				return unsupported("the override of %s changes the peer range pnpm records for %s", name, id)
			}
		}
	}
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
