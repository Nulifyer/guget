package bunlock

import (
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/npm/arbor"
)

// manifestCatalogs reads the catalogs bun takes from the root
// package.json: those under an object "workspaces", else the top-level
// ones of a project with workspaces. Each is sorted by name, as bun.lock
// lists them.
func manifestCatalogs(o *arbor.Object) (Catalogs, error) {
	var c Catalogs
	src := o.Obj("workspaces")
	if src == nil || !src.Has("catalog") && !src.Has("catalogs") {
		src = o
	}
	if !o.Has("workspaces") {
		if o.Has("catalog") || o.Has("catalogs") {
			return c, unsupported("package.json has catalogs and no workspaces")
		}
		return c, nil
	}
	if src.Has("catalog") {
		e, err := catalogEntries(src.Get("catalog"), "package.json catalog")
		if err != nil {
			return c, err
		}
		c.Default = e
	}
	if src.Has("catalogs") {
		g := src.Obj("catalogs")
		if g == nil {
			return c, unsupported("package.json catalogs is not an object")
		}
		for _, k := range g.Keys() {
			if k == "" || k == "default" || !plain(k) {
				return c, unsupported("package.json has a catalog named %q", k)
			}
			e, err := catalogEntries(g.Get(k), "package.json catalogs."+k)
			if err != nil {
				return c, err
			}
			c.Groups = append(c.Groups, CatalogGroup{Name: k, Entries: e})
		}
	}
	for _, e := range c.all() {
		if !plain(e.Name) || !plain(e.Range) {
			return c, unsupported("%s needs escaping", e.Name)
		}
		if _, ok := parseRange(e.Range); !ok {
			return c, unsupported("catalog entry %s is %q, not a version range", e.Name, e.Range)
		}
	}
	byName := func(a, b Dep) int { return strings.Compare(a.Name, b.Name) }
	slices.SortFunc(c.Default, byName)
	for _, g := range c.Groups {
		slices.SortFunc(g.Entries, byName)
	}
	slices.SortFunc(c.Groups, func(a, b CatalogGroup) int { return strings.Compare(a.Name, b.Name) })
	return c, nil
}

// setCatalog sets name's range in the root package.json's catalog called
// catalog ("" for the default one) where manifestCatalogs reads it.
func setCatalog(root *arbor.Object, catalog, name, rng string) {
	src := root.Obj("workspaces")
	if !src.Has("catalog") && !src.Has("catalogs") {
		src = root
	}
	entries := src.Obj("catalog")
	if catalog != "" {
		entries = src.Obj("catalogs").Obj(catalog)
	}
	if entries.Has(name) {
		entries.Set(name, rng)
	}
}

func (c Catalogs) all() []Dep {
	out := slices.Clone(c.Default)
	for _, g := range c.Groups {
		out = append(out, g.Entries...)
	}
	return out
}

// equal reports whether c and o have the same entries.
func (c Catalogs) equal(o Catalogs) bool {
	return slices.Equal(c.Default, o.Default) && slices.EqualFunc(c.Groups, o.Groups, func(a, b CatalogGroup) bool {
		return a.Name == b.Name && slices.Equal(a.Entries, b.Entries)
	})
}

// apply gives each "catalog:" dependency its catalog entry's range.
func (c Catalogs) apply(deps []Dep, what string) ([]Dep, error) {
	var out []Dep
	for _, d := range deps {
		name, ok := strings.CutPrefix(d.Range, "catalog:")
		if !ok {
			out = append(out, d)
			continue
		}
		// bun 1.3 reads "catalog:default" as a group of that name, bun
		// 1.4 also as the default catalog.
		if name == "default" || strings.TrimSpace(name) != name || !plain(name) {
			return nil, unsupported("%s names catalog %q for %s", what, name, d.Name)
		}
		entries := c.Default
		if name != "" {
			entries = nil
			for _, g := range c.Groups {
				if g.Name == name {
					entries = g.Entries
				}
			}
		}
		i := slices.IndexFunc(entries, func(e Dep) bool { return e.Name == d.Name })
		if i < 0 {
			return nil, unsupported("%s's catalog has no %s", what, d.Name)
		}
		d.Catalog, d.Range = d.Range, entries[i].Range
		out = append(out, d)
	}
	return out, nil
}
