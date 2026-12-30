package pnpmlock

import (
	_ "embed"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// compat.json lists the dependencies and peers pnpm and yarn 4 add to
// packages whose own manifests leave them out, in the order they are
// applied. pnpm and yarn are the first release that has an entry: without
// one every release guget writes for has it, and "none" is no release.
//
//go:embed compat.json
var compatData []byte

type compatEntry struct {
	Name                 string            `json:"name"`
	Range                string            `json:"range"`
	Pnpm                 string            `json:"pnpm"`
	Yarn                 string            `json:"yarn"`
	Dependencies         map[string]string `json:"dependencies"`
	OptionalDependencies map[string]string `json:"optionalDependencies"`
	PeerDependencies     map[string]string `json:"peerDependencies"`
	OptionalPeers        []string          `json:"optionalPeers"`
}

var compatEntries = sync.OnceValue(func() map[string][]compatEntry {
	var list []compatEntry
	if err := json.Unmarshal(compatData, &list); err != nil {
		panic("compat.json: " + err.Error())
	}
	out := map[string][]compatEntry{}
	for _, e := range list {
		out[e.Name] = append(out[e.Name], e)
	}
	return out
})

// compatFor are the entries for name at version.
func compatFor(name, version string) []compatEntry {
	entries := compatEntries()[name]
	v, ok := parseVersion(version)
	if len(entries) == 0 || !ok {
		return nil
	}
	var out []compatEntry
	for _, e := range entries {
		if r, err := npmsemver.ParseRange(e.Range); err == nil && r.Satisfies(v) {
			out = append(out, e)
		}
	}
	return out
}

// since reports whether release has an entry that first was in first.
func since(release npmsemver.Version, first string) bool {
	if first == "" {
		return true
	}
	v, ok := parseVersion(first)
	return ok && npmsemver.Compare(release, v) >= 0
}

// YarnCompatDependencies are the dependencies the yarn 4 release given adds
// to name at version. The package's own come first where both name one.
func YarnCompatDependencies(yarn, name, version string) map[string]string {
	release, ok := parseVersion(yarn)
	if !ok {
		return nil
	}
	var out map[string]string
	for _, e := range compatFor(name, version) {
		if since(release, e.Yarn) {
			out = under(out, e.Dependencies)
		}
	}
	return out
}

// under is own with what add has besides it.
func under(own, add map[string]string) map[string]string {
	if len(add) == 0 {
		return own
	}
	out := maps.Clone(add)
	maps.Copy(out, own)
	return out
}

// extend is m with what the pnpm that writes the lockfile adds to it.
func (in Input) extend(m *Manifest) (*Manifest, error) {
	if in.IgnoreCompat {
		return m, nil
	}
	entries := compatFor(m.Name, m.Version)
	if len(entries) == 0 {
		return m, nil
	}
	out := *m
	out.PeerOptional, out.PeerMeta = maps.Clone(m.PeerOptional), slices.Clone(m.PeerMeta)
	for _, e := range entries {
		has, err := in.compatSince(e)
		if err != nil {
			return nil, err
		}
		if !has {
			continue
		}
		out.Dependencies = under(out.Dependencies, e.Dependencies)
		out.OptionalDependencies = under(out.OptionalDependencies, e.OptionalDependencies)
		out.PeerDependencies = under(out.PeerDependencies, e.PeerDependencies)
		for _, name := range e.OptionalPeers {
			if !slices.Contains(out.PeerMeta, name) {
				out.PeerMeta = append(out.PeerMeta, name)
				out.PeerOptional[name] = true
			}
		}
	}
	return &out, nil
}

// compatSince reports whether the pnpm that writes the lockfile has e.
// Without an exact release, pnpm 11 may be one from before e; a project
// that does not pin pnpm at all is written as pnpm 11 too, and may run 10.
func (in Input) compatSince(e compatEntry) (bool, error) {
	release, exact := parseVersion(in.Version)
	if !exact {
		first, _ := parseVersion(e.Pnpm)
		if e.Pnpm != "" && in.Major == 11 && first.Major == 11 {
			return false, unsupported("pnpm %s and later add dependencies to %s; set packageManager to say which pnpm", e.Pnpm, e.Name)
		}
		release = npmsemver.Version{Major: uint64(in.Major), Minor: 1 << 20}
	}
	return since(release, e.Pnpm), nil
}

// compatProjects refuses a workspace project that pnpm extends as it does a
// package of its name: pnpm before 11.28.1 writes what it adds as the
// project's own dependencies.
func (in Input) compatProjects() error {
	release, exact := parseVersion(in.Version)
	if in.IgnoreCompat || in.Major == 12 || exact && since(release, "11.28.1") {
		return nil
	}
	for _, p := range in.Projects {
		var m struct{ Name, Version string }
		if json.Unmarshal(p.Manifest, &m) == nil && slices.ContainsFunc(compatFor(m.Name, m.Version), func(e compatEntry) bool {
			return len(e.Dependencies)+len(e.OptionalDependencies)+len(e.PeerDependencies) > 0
		}) {
			return unsupported("pnpm adds dependencies to %s, which has the name of a package it extends", strings.TrimPrefix(p.Dir+"/package.json", "./"))
		}
	}
	return nil
}
