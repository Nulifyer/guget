package pnpmlock

import (
	"maps"
	"slices"
	"sync"
)

// When pnpm writes a lockfile anew it takes every package's deprecation
// from the registry, so a package deprecated (or no longer deprecated)
// since the lockfile was written changes too. pnpm 10 does so on every
// change; pnpm 11 when it resolves a project's own dependency to a
// version the lockfile does not have yet. It reads none when it edits the
// lockfile in place (inplace.go), and not always where it resolves only
// versions the lockfile has, which is refused when it matters.

// resolvesDirect reports whether a project's own dependency is added or
// changes its spec, section or version, and takes a version the lockfile
// does not have yet.
func (b *builder) resolvesDirect(projects []*project, direct [][]directDep) bool {
	for i, p := range projects {
		for _, d := range direct[i] {
			old := p.old.Path(d.section, d.alias)
			if old != nil && old.Str("specifier") == d.specifier && old.Str("version") == d.ref {
				continue
			}
			if d.depPath == "" || b.pkgs.Get(pkgID(d.depPath)) == nil {
				return true
			}
		}
	}
	return false
}

func (b *builder) refreshDeprecations(out *Node) error {
	pkgs := out.Get("packages")
	names := map[string]bool{}
	for _, id := range pkgs.KeyList() {
		if name, _, _ := splitDepPath(id); name != "" {
			names[name] = true
		}
	}
	var wg sync.WaitGroup
	for _, n := range slices.Sorted(maps.Keys(names)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b.deprecations(n)
		}()
	}
	wg.Wait()
	for i, id := range pkgs.KeyList() {
		name, version, _ := splitDepPath(id)
		all, err := b.deprecations(name)
		if err != nil {
			return fetchError(name, err)
		}
		message, deprecated := all[version]
		if deprecated && message == "" {
			return unsupported("%s is deprecated without a message", id)
		}
		entry := pkgs.Vals[i]
		if entry.Str("deprecated") == message {
			continue
		}
		if b.in.Major >= 12 && b.pkgs.Get(id) != nil {
			if keep, err := b.keepsLocked(id, "deprecation"); err != nil {
				return err
			} else if keep {
				continue
			}
		} else if b.in.Major == 11 && !b.resolves {
			return unsupported("the registry changed %s's deprecation since the lockfile was written", id)
		}
		if message == "" {
			entry.Delete("deprecated")
		} else {
			entry.Set("deprecated", NewStr(message))
		}
	}
	return nil
}

type deprecationsResult struct {
	once sync.Once
	m    map[string]string
	err  error
}

func (b *builder) deprecations(name string) (map[string]string, error) {
	b.mu.Lock()
	r := b.deprecated[name]
	if r == nil {
		r = &deprecationsResult{}
		b.deprecated[name] = r
	}
	b.mu.Unlock()
	r.once.Do(func() { r.m, r.err = b.reg.Deprecations(b.ctx, name) })
	return r.m, r.err
}
