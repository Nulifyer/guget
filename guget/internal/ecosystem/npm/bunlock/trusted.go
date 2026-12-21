package bunlock

import (
	"maps"

	"github.com/nulifyer/guget/internal/ecosystem/npm/arbor"
)

// trusted is the trustedDependencies the project's package.json files
// declare, by the low 32 bits of each name's hash, as bun keeps them.
type trusted struct {
	declared bool
	names    map[uint32]string
}

func (t *trusted) add(o *arbor.Object, what string) error {
	if !o.Has("trustedDependencies") {
		return nil
	}
	names, err := stringList(o.Get("trustedDependencies"))
	if err != nil {
		return unsupported("%s's trustedDependencies is not a list of names", what)
	}
	t.declared = true
	if t.names == nil {
		t.names = map[uint32]string{}
	}
	for _, n := range names {
		if !plain(n) {
			return unsupported("%s needs escaping", n)
		}
		k := uint32(nameHash(n))
		if o, ok := t.names[k]; ok && o != n {
			return unsupported("trustedDependencies %s and %s share a hash", o, n)
		}
		t.names[k] = n
	}
	return nil
}

// found is the trustedDependencies bun writes: the declared names of
// packages the tree places, in the order of bun's hash map of them, or
// [] when the project declares an empty list (bun 1.4).
func (t *trusted) found(h *hoister, rel release) []string {
	if !t.declared {
		return nil
	}
	if len(t.names) == 0 {
		if rel == bun13 {
			return nil
		}
		return []string{}
	}
	m := &slotMap{}
	m.reserve(len(t.names))
	for _, tr := range h.trees {
		for _, r := range tr.rows {
			n := r.target()
			if n == nil || n.pkg == nil {
				continue
			}
			// A registry package goes by its own name, a workspace by
			// the name its dependent gives it.
			name := n.pkg.Name
			if n.pkg.Workspace {
				name = r.dep().Name
			}
			k := nameHash(name)
			if t.names[uint32(k)] == name {
				m.put(k, name)
			}
		}
	}
	return m.values()
}

// patches is the root package.json's patchedDependencies, by the hash
// of each name@version key, as bun keeps them.
type patches struct {
	keys  map[uint64]string
	paths map[string]string
}

func readPatches(o *arbor.Object) (*patches, error) {
	p := &patches{keys: map[uint64]string{}, paths: map[string]string{}}
	if !o.Has("patchedDependencies") {
		return p, nil
	}
	m := o.Obj("patchedDependencies")
	if m == nil {
		return nil, unsupported("package.json's patchedDependencies is not an object")
	}
	for _, k := range m.Keys() {
		v, ok := m.Get(k).(string)
		if !ok {
			return nil, unsupported("package.json's patch for %s is not a path", k)
		}
		if !plain(k) || !plain(v) {
			return nil, unsupported("%s needs escaping", k)
		}
		h := nameHash(k)
		if o, ok := p.keys[h]; ok && o != k {
			return nil, unsupported("patchedDependencies %s and %s share a hash", o, k)
		}
		p.keys[h] = k
		p.paths[k] = v
	}
	return p, nil
}

// found is the patchedDependencies bun writes: the declared patches of
// packages the tree places, in the order of bun's hash map of them.
func (p *patches) found(h *hoister) []Dep {
	if len(p.keys) == 0 {
		return nil
	}
	m := &slotMap{}
	m.reserve(len(p.keys))
	for _, tr := range h.trees {
		for _, r := range tr.rows {
			n := r.target()
			if n == nil || n.pkg == nil || n.pkg.Workspace {
				continue
			}
			k := n.pkg.Name + "@" + n.pkg.Version
			if h := nameHash(k); p.keys[h] == k {
				m.put(h, k)
			}
		}
	}
	var out []Dep
	for _, k := range m.values() {
		out = append(out, Dep{Name: k, Range: p.paths[k]})
	}
	return out
}

// check refuses what bun would not keep as the lockfile has it: a patch
// of a workspace, and patchedDependencies that differ from the ones the
// lockfile's packages would get.
func (p *patches) check(l *Lockfile) error {
	placed := map[string]bool{}
	for _, key := range l.Keys {
		pk := l.Packages[key]
		if pk.Workspace {
			if _, ok := p.paths[pk.Name+"@"+pk.Version]; ok {
				return unsupported("package.json patches workspace %s", pk.Name)
			}
			continue
		}
		placed[pk.Name+"@"+pk.Version] = true
	}
	for _, w := range l.Workspaces {
		if _, ok := p.paths[w.Name+"@"+w.Version]; ok && w.Name != "" {
			return unsupported("package.json patches workspace %s", w.Name)
		}
	}
	want := map[string]string{}
	for k, v := range p.paths {
		if placed[k] {
			want[k] = v
		}
	}
	got := map[string]string{}
	for _, d := range l.Patched {
		got[d.Name] = d.Range
	}
	if !maps.Equal(want, got) {
		return unsupported("package.json's patchedDependencies differ from bun.lock's")
	}
	return nil
}
