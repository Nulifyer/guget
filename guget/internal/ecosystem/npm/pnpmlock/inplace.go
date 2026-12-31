package pnpmlock

import (
	"maps"
	"path"
	"slices"
	"strings"
)

// Since 11.29 pnpm edits the lockfile in place, without resolving, where
// versions it already holds serve every dependency an edit adds or
// changes. What stays keeps the dependencies the lockfile records, though
// resolving would move them to a project's new version.

// pkgIDs are the ids of a depPath's package and of the peers in its suffix.
func pkgIDs(dp string) []string {
	return strings.FieldsFunc(dp, func(r rune) bool { return r == '(' || r == ')' })
}

// inPlace is lf edited in place for the projects, or nil where pnpm
// resolves them. loose is what releases may do that check less of peers.
func inPlace(lf *Node, in Input, projects []*project, loose bool) *Node {
	out := lf.Clone()
	overrides := lf.Get("overrides")
	importers, snaps, pkgs := out.Get("importers"), index(out.Get("snapshots")), index(out.Get("packages"))
	moved, ok := settingsMoved(out, in)
	if len(snaps) == 0 || !ok {
		return nil
	}
	kids := func(dp string) []string {
		var to []string
		for _, sec := range []string{"dependencies", "optionalDependencies"} {
			m := snaps[dp].Get(sec)
			for i, alias := range m.KeyList() {
				if kid := refDepPath(m.Vals[i].S, alias); snaps[kid] != nil {
					to = append(to, kid)
				}
			}
		}
		return to
	}
	reach := func(from []string) map[string]bool {
		seen := map[string]bool{}
		for len(from) > 0 {
			dp := from[len(from)-1]
			from = from[:len(from)-1]
			if !seen[dp] {
				seen[dp] = true
				from = append(from, kids(dp)...)
			}
		}
		return seen
	}
	// peerNames are the peers any package names, or passes on.
	peerNames := map[string]bool{}
	for dp, s := range snaps {
		for name := range declaredPeers(pkgs[pkgID(dp)]) {
			peerNames[name] = true
		}
		if ts := s.Get("transitivePeerDependencies"); ts != nil {
			for _, n := range ts.Items {
				peerNames[n.S] = true
			}
		}
	}
	hasPeers := func(dp string) bool {
		for below := range reach([]string{dp}) {
			if pkgs[pkgID(below)].Get("peerDependencies").Len() > 0 {
				return true
			}
		}
		return false
	}
	// locked is the highest locked version of name that spec allows, or ""
	// where pnpm resolves it.
	locked := func(name, spec string) string {
		if kind, _ := selectorKind(spec); kind != kindRange && kind != kindVersion {
			return ""
		}
		var versions []string
		for dp := range snaps {
			n, v, suffix := splitDepPath(dp)
			if n != name {
				continue
			}
			if suffix != "" || strings.Contains(v, ":") {
				return ""
			}
			if satisfies(v, spec) {
				versions = append(versions, v)
			}
		}
		return maxSatisfying(versions, "*")
	}
	names, ids := map[string]bool{}, map[string]bool{}
	for _, p := range projects {
		names[p.m.Name], ids[p.id] = true, true
	}
	var dropped []string
	drop := func(name, ref string) {
		if dp := refDepPath(ref, name); dp != "" {
			dropped = append(dropped, dp)
		} else {
			dropped = append(dropped, name+"@")
		}
	}
	changed := moved
	for _, dir := range slices.Clone(importers.KeyList()) {
		if ids[dir] {
			continue
		}
		for i, other := range importers.Keys {
			for _, sec := range sections {
				for _, e := range index(importers.Vals[i].Get(sec)) {
					if link, ok := strings.CutPrefix(e.Str("version"), "link:"); ok && ids[other] && path.Join(other, link) == dir {
						return nil
					}
				}
			}
		}
		for _, sec := range sections {
			m := importers.Get(dir).Get(sec)
			for i, alias := range m.KeyList() {
				drop(alias, m.Vals[i].Str("version"))
			}
		}
		importers.Delete(dir)
		changed = true
	}
	for _, p := range projects {
		im := importers.Get(p.id)
		empty := im == nil || !slices.ContainsFunc(sections, func(s string) bool { return im.Get(s).Len() > 0 })
		if im == nil {
			im = NewMap()
			importers.Set(p.id, im)
		}
		was, wasIn := map[string]*Node{}, map[string]string{}
		for _, sec := range sections {
			for alias, e := range index(im.Get(sec)) {
				was[alias], wasIn[alias] = e, sec
			}
			im.Delete(sec)
		}
		for _, sec := range sections {
			now := NewMap()
			for _, alias := range slices.Sorted(maps.Keys(p.m.section(sec))) {
				spec, e := p.m.section(sec)[alias], was[alias]
				if o := overrides.Str(alias); o != "" {
					spec = o
				}
				pin := in.pinFor(p.id, alias, p.m.section(sec)[alias] != spec || strings.HasPrefix(spec, "catalog:"))
				if !satisfies(pin, spec) && !strings.HasPrefix(spec, "catalog:") {
					pin = ""
				}
				if e != nil && e.Str("specifier") == spec && (pin == "" || pin == removeSuffix(e.Str("version"))) {
					changed = changed || wasIn[alias] != sec
					now.Set(alias, e)
					delete(was, alias)
					continue
				}
				if e != nil && loose && pin == "" && satisfies(removeSuffix(e.Str("version")), spec) {
					entry := NewMap()
					entry.Set("specifier", NewStr(spec))
					entry.Set("version", e.Get("version"))
					now.Set(alias, entry)
					delete(was, alias)
					changed = true
					continue
				}
				v := locked(alias, spec)
				if e != nil && in.Major >= 12 && v != "" && satisfies(removeSuffix(e.Str("version")), spec) {
					// pnpm 12 keeps one that fits in some edits (directDeps).
					if v != removeSuffix(e.Str("version")) {
						return nil
					}
				}
				if v == "" || names[alias] && e == nil || pin != "" && snaps[alias+"@"+pin] == nil {
					return nil
				}
				if pin != "" {
					v = pin // as pnpm add takes it
				}
				if e == nil {
					if !loose && (!empty && peerNames[alias] || hasPeers(alias+"@"+v)) {
						return nil
					}
				} else if ref := e.Str("version"); ref != v {
					if !loose && hasPeers(alias+"@"+v) {
						return nil
					}
					drop(alias, ref)
				}
				entry := NewMap()
				entry.Set("specifier", NewStr(spec))
				entry.Set("version", NewStr(v))
				now.Set(alias, entry)
				delete(was, alias)
				changed = true
			}
			if now.Len() > 0 {
				im.Set(sec, now)
			}
		}
		for alias, e := range was {
			drop(alias, e.Str("version"))
			changed = true
		}
	}
	if !changed {
		return nil
	}
	// Every package a dropped one brought may have been a peer's provider.
	gone := map[string]bool{}
	for dp := range reach(dropped) {
		gone[pkgID(dp)] = true
	}
	var roots []string
	for _, im := range importers.Vals {
		for _, sec := range sections {
			for alias, e := range index(im.Get(sec)) {
				if dp := refDepPath(e.Str("version"), alias); snaps[dp] != nil {
					roots = append(roots, dp)
				}
			}
		}
	}
	kept := reach(roots)
	left := map[string]*Node{}
	keptIDs := map[string]bool{}
	for dp := range kept {
		left[dp], keptIDs[pkgID(dp)] = snaps[dp], true
		if loose {
			continue
		}
		name, _, _ := splitDepPath(dp)
		if pkgs[pkgID(dp)].Get("peerDependencies").Len() > 0 && (gone[pkgID(dp)] || gone[name+"@"]) {
			return nil
		}
		for _, id := range pkgIDs(dp)[1:] {
			name, _, _ := splitDepPath(id)
			if name == "" || gone[id] || gone[name+"@"] {
				return nil
			}
		}
	}
	prune(out, "snapshots", kept)
	prune(out, "packages", keptIDs)
	if len(dropped) > 0 {
		pruneCatalogs(out)
	}
	markOptional(importers, left)
	Sort(out)
	return out
}

// settingsMoved writes the ranges the workspace's catalogs have now to
// out's, and reports whether any changed. ok is false where pnpm resolves
// what the catalogs or overrides change.
func settingsMoved(out *Node, in Input) (moved, ok bool) {
	overrides := out.Get("overrides")
	if overrides.Len() != len(in.Overrides) {
		return false, false
	}
	for _, o := range in.Overrides {
		if !plainName(o.Key) || overrides.Str(o.Key) != o.Spec {
			return false, false
		}
	}
	for name, cat := range index(out.Get("catalogs")) {
		for alias, e := range index(cat) {
			spec := in.Catalogs[name][alias]
			if spec == e.Str("specifier") {
				continue
			}
			if spec == "" || !satisfies(e.Str("version"), spec) {
				return false, false
			}
			e.Set("specifier", NewStr(spec))
			moved = true
		}
	}
	return moved, true
}

// removeSuffix is a ref without the peers it ends with.
func removeSuffix(ref string) string {
	v, _, _ := strings.Cut(ref, "(")
	return v
}

// prune drops the entries of out's section that keep lacks.
func prune(out *Node, section string, keep map[string]bool) {
	m := out.Get(section)
	for _, k := range slices.Clone(m.KeyList()) {
		if !keep[k] {
			m.Delete(k)
		}
	}
	if m.Len() == 0 {
		out.Delete(section)
	}
}

// pruneCatalogs drops the catalog entries no project takes.
func pruneCatalogs(out *Node) {
	used := map[string]map[string]bool{}
	for _, im := range out.Get("importers").Vals {
		for _, sec := range sections {
			for alias, e := range index(im.Get(sec)) {
				if name, ok := strings.CutPrefix(e.Str("specifier"), "catalog:"); ok {
					if name == "" {
						name = "default"
					}
					if used[name] == nil {
						used[name] = map[string]bool{}
					}
					used[name][alias] = true
				}
			}
		}
	}
	catalogs := out.Get("catalogs")
	for _, name := range slices.Clone(catalogs.KeyList()) {
		prune(catalogs, name, used[name])
	}
	if catalogs.Len() == 0 {
		out.Delete("catalogs")
	}
}
