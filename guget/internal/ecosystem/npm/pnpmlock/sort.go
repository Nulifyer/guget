package pnpmlock

import (
	"regexp"
	"sort"
)

// pnpm sorts the lockfile's keys before it writes it: the top-level keys
// in a fixed order, importers, packages, and snapshots by name, and the
// fields of each entry in a fixed order, then by name.

var packageFieldOrder = map[string]int{
	"resolution": 1, "id": 2, "name": 3, "version": 4, "engines": 5, "cpu": 6, "os": 7, "libc": 8,
	"deprecated": 9, "hasBin": 10, "prepare": 11, "requiresBuild": 12, "bundleDependencies": 13,
	"peerDependencies": 14, "peerDependenciesMeta": 15, "dependencies": 16, "optionalDependencies": 17,
	"transitivePeerDependencies": 18, "dev": 19, "optional": 20,
}

var rootOrder = map[string]int{
	"lockfileVersion": 0, "settings": 1, "catalogs": 2, "overrides": 3, "packageExtensionsChecksum": 4,
	"pnpmfileChecksum": 5, "patchedDependencies": 6, "importers": 7, "packages": 8,
}

func lexLess(a, b string) bool { return a < b }

func priorityLess(order map[string]int) func(a, b string) bool {
	return func(a, b string) bool {
		pa, oka := order[a]
		pb, okb := order[b]
		switch {
		case oka && okb:
			return pa < pb
		case oka:
			return true
		case okb:
			return false
		}
		return a < b
	}
}

func sortDirect(n *Node, less func(a, b string) bool) {
	if n == nil || n.Kind != Map {
		return
	}
	idx := make([]int, len(n.Keys))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(i, j int) bool { return less(n.Keys[idx[i]], n.Keys[idx[j]]) })
	keys := make([]string, len(idx))
	vals := make([]*Node, len(idx))
	for i, j := range idx {
		keys[i], vals[i] = n.Keys[j], n.Vals[j]
	}
	n.Keys, n.Vals = keys, vals
}

func sortDeep(n *Node, less func(a, b string) bool) {
	if n == nil {
		return
	}
	switch n.Kind {
	case Map:
		sortDirect(n, less)
		for _, v := range n.Vals {
			sortDeep(v, less)
		}
	case Seq:
		for _, v := range n.Items {
			sortDeep(v, less)
		}
	}
}

// Sort puts lf's keys in the order pnpm writes them.
func Sort(lf *Node) {
	if im := lf.Get("importers"); im != nil {
		sortDirect(im, lexLess)
		for _, v := range im.Vals {
			sortDeep(v, priorityLess(rootOrder))
		}
	}
	for _, key := range []string{"packages", "snapshots"} {
		if m := lf.Get(key); m != nil {
			sortDirect(m, lexLess)
			for _, v := range m.Vals {
				sortDeep(v, priorityLess(packageFieldOrder))
			}
		}
	}
	if c := lf.Get("catalogs"); c != nil {
		sortDirect(c, lexLess)
		for _, v := range c.Vals {
			sortDeep(v, lexLess)
		}
	}
	for _, key := range []string{"time", "patchedDependencies"} {
		sortDirect(lf.Get(key), lexLess)
	}
	sortDirect(lf, priorityLess(rootOrder))
}

var arrayIndex = regexp.MustCompile(`^(?:0|[1-9][0-9]{0,8})$`)

// numericKey reports whether n holds a key JavaScript would order before
// the others whatever pnpm sorts (an array index such as "1"), which the
// writer does not reproduce.
func numericKey(n *Node) bool {
	if n == nil {
		return false
	}
	for i, k := range n.Keys {
		if arrayIndex.MatchString(k) || numericKey(n.Vals[i]) {
			return true
		}
	}
	for _, v := range n.Items {
		if numericKey(v) {
			return true
		}
	}
	return false
}
