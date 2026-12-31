package pnpmlock

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// Registry answers what pnpm asks a registry for: a package's versions
// and dist-tags, and one version's manifest.
type Registry interface {
	Packument(ctx context.Context, name string) (*Packument, error)
	Manifest(ctx context.Context, name, version string) (*Manifest, error)
	// Deprecations are the deprecated versions of name, each with its
	// message ("" when the registry gives none), as the registry has them
	// now.
	Deprecations(ctx context.Context, name string) (map[string]string, error)
}

// Packument is a package's document as pnpm picks a version from it.
type Packument struct {
	DistTags map[string]string
	Versions []PackumentVersion
}

// PackumentVersion is one published version. Hidden is a version a
// release-age gate holds back, Undeprecated one whose deprecation was taken
// back: its message is there and empty.
type PackumentVersion struct {
	Version      string
	Deprecated   bool
	Undeprecated bool
	Hidden       bool
}

// Manifest is the part of one version's manifest pnpm records.
type Manifest struct {
	Name                 string
	Version              string
	Dependencies         map[string]string
	OptionalDependencies map[string]string
	PeerDependencies     map[string]string
	// PeerOptional names the peers peerDependenciesMeta marks optional,
	// and PeerMeta all names it lists.
	PeerOptional  map[string]bool
	PeerMeta      []string
	Bundled       bool
	Engines       map[string]string
	CPU, OS, Libc *Node
	Deprecated    string
	HasBin        bool
	Integrity     string
	Tarball       string
	// Registry is the registry the manifest came from, with a trailing
	// slash: a tarball at its usual path there is not recorded.
	Registry string
	// Unsupported says why the manifest holds something the writer does
	// not record as pnpm does; "" when it holds nothing of the kind.
	Unsupported string
}

// ParseManifest reads a version manifest from registry.
func ParseManifest(data []byte, registry string) (*Manifest, error) {
	var raw struct {
		Name                 string                     `json:"name"`
		Version              string                     `json:"version"`
		Dependencies         json.RawMessage            `json:"dependencies"`
		OptionalDependencies json.RawMessage            `json:"optionalDependencies"`
		PeerDependencies     json.RawMessage            `json:"peerDependencies"`
		PeerDependenciesMeta map[string]json.RawMessage `json:"peerDependenciesMeta"`
		BundleDependencies   json.RawMessage            `json:"bundleDependencies"`
		BundledDependencies  json.RawMessage            `json:"bundledDependencies"`
		Engines              json.RawMessage            `json:"engines"`
		CPU                  json.RawMessage            `json:"cpu"`
		OS                   json.RawMessage            `json:"os"`
		Libc                 json.RawMessage            `json:"libc"`
		Deprecated           json.RawMessage            `json:"deprecated"`
		Bin                  json.RawMessage            `json:"bin"`
		Directories          struct {
			Bin json.RawMessage `json:"bin"`
		} `json:"directories"`
		Dist struct {
			Integrity string `json:"integrity"`
			Tarball   string `json:"tarball"`
		} `json:"dist"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	m := &Manifest{Name: raw.Name, Version: raw.Version, Integrity: raw.Dist.Integrity, Tarball: raw.Dist.Tarball, Registry: registry}
	unsupported := func(why string) {
		if m.Unsupported == "" {
			m.Unsupported = why
		}
	}
	var err error
	if m.Dependencies, err = stringMap(raw.Dependencies); err != nil {
		unsupported("its dependencies are not a map of strings")
	}
	if m.OptionalDependencies, err = stringMap(raw.OptionalDependencies); err != nil {
		unsupported("its optionalDependencies are not a map of strings")
	}
	if m.PeerDependencies, err = stringMap(raw.PeerDependencies); err != nil {
		unsupported("its peerDependencies are not a map of strings")
	}
	m.PeerOptional = map[string]bool{}
	for name, meta := range raw.PeerDependenciesMeta {
		m.PeerMeta = append(m.PeerMeta, name)
		var v struct {
			Optional bool `json:"optional"`
		}
		if json.Unmarshal(meta, &v) == nil && v.Optional {
			m.PeerOptional[name] = true
		}
	}
	if present(raw.BundleDependencies) || present(raw.BundledDependencies) {
		var list []string
		var b bool
		for _, r := range []json.RawMessage{raw.BundledDependencies, raw.BundleDependencies} {
			if !present(r) {
				continue
			}
			if json.Unmarshal(r, &list) == nil && len(list) > 0 || json.Unmarshal(r, &b) == nil && b {
				m.Bundled = true
			}
		}
	}
	if present(raw.Engines) {
		var engines map[string]any
		if json.Unmarshal(raw.Engines, &engines) != nil {
			unsupported("its engines field is not a map")
		}
		for k, v := range engines {
			s, ok := v.(string)
			if !ok {
				unsupported("its engines field holds a value that is not a string")
				continue
			}
			if s == "*" {
				continue
			}
			if m.Engines == nil {
				m.Engines = map[string]string{}
			}
			m.Engines[k] = s
		}
	}
	for _, f := range []struct {
		raw json.RawMessage
		to  **Node
	}{{raw.CPU, &m.CPU}, {raw.OS, &m.OS}, {raw.Libc, &m.Libc}} {
		if !present(f.raw) {
			continue
		}
		n, ok := jsonStrings(f.raw)
		if !ok {
			unsupported("its os, cpu, or libc field is neither a string nor a list of strings")
			continue
		}
		*f.to = n
	}
	if present(raw.Deprecated) {
		var s string
		if json.Unmarshal(raw.Deprecated, &s) == nil {
			m.Deprecated = s
		} else {
			var b bool
			if json.Unmarshal(raw.Deprecated, &b) != nil || b {
				unsupported("its deprecated field is not a string")
			}
		}
	}
	m.HasBin = binPresent(raw.Bin) || present(raw.Directories.Bin) && string(raw.Directories.Bin) != `""`
	return m, nil
}

func present(r json.RawMessage) bool { return len(r) > 0 && string(r) != "null" }

func stringMap(r json.RawMessage) (map[string]string, error) {
	if !present(r) {
		return nil, nil
	}
	var m map[string]string
	if err := json.Unmarshal(r, &m); err != nil {
		return nil, err
	}
	return m, nil
}

func jsonStrings(r json.RawMessage) (*Node, bool) {
	var s string
	if json.Unmarshal(r, &s) == nil {
		return NewStr(s), true
	}
	var list []string
	if json.Unmarshal(r, &list) != nil {
		return nil, false
	}
	n := &Node{Kind: Seq}
	for _, item := range list {
		n.Items = append(n.Items, NewStr(item))
	}
	return n, true
}

// binPresent is pnpm's test of a bin field: set, and not "" or {}.
func binPresent(r json.RawMessage) bool {
	if !present(r) {
		return false
	}
	switch strings.TrimSpace(string(r)) {
	case `""`, "{}", "false", "0", "[]":
		return false
	}
	return true
}

// standardTarball reports whether tarball is the path a registry serves
// name@version at, which pnpm leaves out of the lockfile.
func standardTarball(registry, name, version, tarball string) bool {
	if registry == "" || tarball == "" {
		return false
	}
	unscoped := name
	if i := strings.LastIndex(name, "/"); i >= 0 {
		unscoped = name[i+1:]
	}
	want := registry + name + "/-/" + unscoped + "-" + version + ".tgz"
	got := strings.Replace(tarball, "%2f", "/", 1)
	got = strings.Replace(got, "%2F", "/", 1)
	return stripProtocol(want) == stripProtocol(got)
}

func stripProtocol(u string) string {
	if i := strings.Index(u, "://"); i >= 0 {
		return u[i+3:]
	}
	return u
}

// fetchError wraps a registry failure with the package it was for.
func fetchError(name string, err error) error { return fmt.Errorf("%s: %w", name, err) }
