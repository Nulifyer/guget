package bunlock

import (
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
