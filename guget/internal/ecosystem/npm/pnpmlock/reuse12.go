package pnpmlock

import (
	"fmt"

	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// pnpm 12 reuses what the lockfile records of a package whose parent it
// does not resolve again: its dependencies and its metadata (deprecation,
// libc). It reads the registry again for a package it resolves again and
// for everything below it. A catalog or override change can have it
// resolve the whole workspace again, which the writer does not follow.

// markReread records, for pnpm 12, which packages it reads again (those
// resolved afresh or moved, and everything below them) and which it reuses
// (reached through packages it keeps), by package id.
func (b *builder) markReread(projects []*project, direct [][]directDep) {
	b.reread, b.reused = map[string]bool{}, map[string]bool{}
	type at struct {
		depPath string
		under   bool
	}
	seen := map[at]bool{}
	var walk func(depPath string, under bool)
	walk = func(depPath string, under bool) {
		n := b.nodes[depPath]
		if n == nil || seen[at{depPath, under}] {
			return
		}
		seen[at{depPath, under}] = true
		if under {
			b.reread[pkgID(depPath)] = true
		} else {
			b.reused[pkgID(depPath)] = true
		}
		var kept map[string]string
		if !under && n.old != nil {
			kept = snapshotRefs(n.old)
		}
		for _, c := range n.children {
			// Below a package it keeps, a dependency is kept unless it
			// moved off what the lockfile records.
			walk(c.depPath, under || kept == nil || refDepPath(kept[c.alias], c.alias) != c.depPath)
		}
	}
	for i := range projects {
		for _, d := range direct[i] {
			if d.depPath != "" {
				walk(d.depPath, d.reach != reachKept)
			}
		}
		for _, dps := range b.hoists[projects[i].id] {
			walk(dps[0], dps[1] == "")
		}
	}
}

// keepsLocked reports whether pnpm 12 keeps the lockfile's what (a field
// of package id's entry) that the registry now has otherwise.
func (b *builder) keepsLocked(id, what string) (bool, error) {
	reread, reused := b.reread[id], b.reused[id]
	switch {
	case reread && !reused:
		return false, nil
	case b.wholesale:
		return false, unsupported("pnpm 12 may read %s's %s again after a catalog or override change", id, what)
	case reused && !reread:
		return true, nil
	}
	return false, unsupported("pnpm 12 reads %s's %s again in one place and keeps it in another", id, what)
}

// keepsHigher refuses, for pnpm 12, moving parent's dependency alias down
// from version to v, or up to one no project now names: pnpm 12 keeps the
// locked version in some edits where pnpm 11 moves it.
func (b *builder) keepsHigher(parent, alias, version, v string) error {
	if b.in.Major < 12 {
		return nil
	}
	old, ok1 := parseVersion(version)
	now, ok2 := parseVersion(v)
	if ok1 && ok2 && npmsemver.Compare(now, old) >= 0 && (v == version || b.moved[alias+"@"+v]) {
		return nil
	}
	return unsupported("pnpm 12 may keep %s's %s at %s", parent, alias, version)
}

// Oldest12 is the oldest pnpm 12 the writer was compared with: older ones
// write some lockfiles otherwise.
const Oldest12 = "12.15.0"

// Newest12 is the newest pnpm 12 the writer was compared with. A newer pnpm
// 12, or one the project does not pin exactly, is written as this one.
const Newest12 = "12.30.1"

// pnpm12Covered reports why the writer leaves pnpm 12 release version to
// pnpm, or "".
func pnpm12Covered(version string) string {
	v, ok := parseVersion(version)
	if ok && int(v.Major) == 12 && npmsemver.Compare(v, npmsemver.MustParse(Oldest12)) < 0 {
		return fmt.Sprintf("pnpm %s is not covered (pnpm 12 only from %s)", version, Oldest12)
	}
	return ""
}
