package pnpmlock

import (
	"maps"
	"slices"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// A package's libc field is only in the registry's full manifest; the
// abbreviated document pnpm reads by default has none. pnpm 10.28.2 and
// later, and pnpm 11, read the full manifest of a package they reach
// through an optional dependency, and record its libc; earlier pnpm 10
// releases never record libc. Like deprecations, pnpm writes libc again
// for every package when it writes the lockfile anew, so a lockfile an
// older pnpm wrote gains it, and one a newer pnpm wrote loses it.

type libcMode int

const (
	libcNever libcMode = iota
	libcOptional
	// libcUnknown is a pnpm 10 whose exact version is not known.
	libcUnknown
)

// fullOptionalSince is the first pnpm that reads the full manifest of a
// package reached through an optional dependency.
var fullOptionalSince = npmsemver.MustParse("10.28.2")

func (in Input) libcMode() libcMode {
	if in.Major >= 11 {
		return libcOptional
	}
	v, err := npmsemver.Parse(in.Version)
	if err != nil || int(v.Major) != in.Major {
		return libcUnknown
	}
	if npmsemver.Compare(v, fullOptionalSince) < 0 {
		return libcNever
	}
	return libcOptional
}

// edgeKinds are the kinds of dependency a package is reached through:
// optional, regular, or as another package's resolved peer.
type edgeKinds struct{ optional, regular, peer bool }

// reachEdges records how each package of the walk is reached.
func (b *builder) reachEdges(direct [][]directDep) {
	b.edges = map[string]edgeKinds{}
	add := func(dp string, optional, peer bool) {
		id := pkgID(dp)
		k := b.edges[id]
		switch {
		case peer:
			k.peer = true
		case optional:
			k.optional = true
		default:
			k.regular = true
		}
		b.edges[id] = k
	}
	for _, deps := range direct {
		for _, d := range deps {
			if d.depPath != "" {
				add(d.depPath, d.section == "optionalDependencies", false)
			}
		}
	}
	for _, n := range b.nodes {
		var peers *Node
		if !n.fresh {
			peers = b.pkgs.Get(pkgID(n.depPath)).Get("peerDependencies")
		}
		for _, c := range n.children {
			add(c.depPath, c.optional, peers.Get(c.alias) != nil)
		}
	}
}

// libcOf is the libc pnpm records for package id (nil for none), as mode
// has it.
func (b *builder) libcOf(id string, mode libcMode) (*Node, error) {
	k := b.edges[id]
	if mode == libcNever || !k.optional && !k.peer {
		return nil, nil
	}
	name, version, _ := splitDepPath(id)
	m, err := b.manifest(name, version)
	if err != nil {
		return nil, fetchError(name, err)
	}
	if m.Libc == nil {
		return nil, nil
	}
	if k.regular || k.peer {
		return nil, unsupported("pnpm's resolution order decides whether it records %s's libc", id)
	}
	return m.Libc, nil
}

// refreshLibc writes every package's libc as pnpm records it now.
func (b *builder) refreshLibc(out *Node) error {
	mode := b.in.libcMode()
	pkgs := out.Get("packages")
	// The full manifests needed, fetched together.
	var wg sync.WaitGroup
	for _, id := range slices.Sorted(maps.Keys(b.edges)) {
		if k := b.edges[id]; mode == libcNever || !k.optional && !k.peer {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			name, version, _ := splitDepPath(id)
			b.manifest(name, version)
		}()
	}
	wg.Wait()
	for i, id := range pkgs.KeyList() {
		entry := pkgs.Vals[i]
		want, err := b.libcOf(id, mode)
		if err != nil {
			return err
		}
		if mode == libcUnknown {
			never, _ := b.libcOf(id, libcNever)
			if !equalNodes(want, never) || entry.Get("libc") != nil {
				return unsupported("pnpm 10 records %s's libc only from 10.28.2, and the project does not pin a pnpm version", id)
			}
		}
		if equalNodes(entry.Get("libc"), want) {
			continue
		}
		if b.pkgs.Get(id) != nil && b.in.Major >= 11 && !b.resolves {
			return unsupported("pnpm 11 may not record %s's libc again", id)
		}
		if want == nil {
			entry.Delete("libc")
		} else {
			entry.Set("libc", want.Clone())
		}
	}
	return nil
}

func equalNodes(a, b *Node) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return Equal(a, b)
}
