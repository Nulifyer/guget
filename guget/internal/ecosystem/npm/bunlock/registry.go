package bunlock

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/npm/arbor"
)

func jsonMarshal(v any) ([]byte, error) { return json.Marshal(v) }

// Registry gives the package documents the builder resolves from.
type Registry interface {
	Packument(ctx context.Context, name string) (*Packument, error)
}

// FullDocument reports whether bun 1.4 and later read name's full
// document rather than the abbreviated one: only the full one has libc,
// and bun goes by the name alone.
func FullDocument(name string) bool {
	return strings.Contains(name, "linux") || strings.Contains(name, "musl") || strings.Contains(name, "glibc")
}

// DocumentPick is what ParsePackumentObject and a release-age gate read
// of a package document.
var DocumentPick = arbor.Pick{"dist-tags": nil, "time": nil, "versions": {"*": {
	"deprecated": nil, "bundleDependencies": nil, "bundledDependencies": nil, "os": nil, "cpu": nil, "libc": nil,
	"hasInstallScript": nil, "scripts": nil, "bin": nil, "directories": nil, "dist": nil,
	"dependencies": nil, "optionalDependencies": nil, "peerDependencies": nil, "peerDependenciesMeta": nil,
}}}

// Packument is what bun reads of a package document.
type Packument struct {
	Latest   string
	Versions []*Manifest
}

// Manifest is one version as bun's manifest parser keeps it.
type Manifest struct {
	Version    string
	Deprecated bool
	// Hidden marks a version a release-age gate keeps out.
	Hidden    bool
	Tarball   string
	Integrity string
	Info      Info
	// Bundled marks a version that bundles dependencies, whose
	// dependencies carry the Bundled bit.
	Bundled bool
}

func (p *Packument) find(version string) *Manifest {
	for _, m := range p.Versions {
		if m.Version == version {
			return m
		}
	}
	return nil
}

// ParsePackument reads a package document, abbreviated or full.
func ParsePackument(data []byte) (*Packument, error) {
	v, err := arbor.Parse(data)
	if err != nil {
		return nil, err
	}
	doc, ok := v.(*arbor.Object)
	if !ok {
		return nil, errors.New("not an object")
	}
	return ParsePackumentObject(doc)
}

// ParsePackumentObject reads a package document already parsed.
func ParsePackumentObject(doc *arbor.Object) (*Packument, error) {
	p := &Packument{Latest: doc.Obj("dist-tags").String("latest")}
	versions := doc.Obj("versions")
	if versions == nil {
		return p, nil
	}
	for _, ver := range versions.Keys() {
		m, err := parseManifest(ver, versions.Obj(ver))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", ver, err)
		}
		p.Versions = append(p.Versions, m)
	}
	return p, nil
}

func strs(v any) []string {
	switch x := v.(type) {
	case string:
		return []string{x}
	case []any:
		var out []string
		for _, e := range x {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func parseManifest(ver string, o *arbor.Object) (*Manifest, error) {
	if o == nil {
		return nil, errors.New("not an object")
	}
	m := &Manifest{Version: ver}
	switch d := o.Get("deprecated").(type) {
	case string:
		m.Deprecated = d != ""
	case bool:
		m.Deprecated = d
	}
	// bun reads bundleDependencies, else bundledDependencies: true
	// bundles every dependency, a list the ones it names.
	bundle := o.Get("bundleDependencies")
	if bundle == nil {
		bundle = o.Get("bundledDependencies")
	}
	bundleAll := bundle == true
	var bundleNames []string
	if list, ok := bundle.([]any); ok {
		for _, e := range list {
			if s, ok := e.(string); ok {
				bundleNames = append(bundleNames, s)
			}
		}
	}
	info := &m.Info
	info.OS, info.CPU = osAll, cpuAll
	if v := o.Get("os"); v != nil {
		info.OS = osSet.combine(strs(v))
	}
	if v := o.Get("cpu"); v != nil {
		info.CPU = cpuSet.combine(strs(v))
	}
	if v := o.Get("libc"); v != nil {
		info.Libc = libcCombine(strs(v))
	}
	if b, ok := o.Get("hasInstallScript").(bool); ok {
		info.HasInstallScript = b
	} else if scripts := o.Obj("scripts"); scripts != nil {
		for _, s := range []string{"preinstall", "install", "postinstall"} {
			if scripts.String(s) != "" {
				info.HasInstallScript = true
			}
		}
	}
	info.Bin = manifestBin(o)
	if dist := o.Obj("dist"); dist != nil {
		m.Tarball = dist.String("tarball")
		m.Integrity = integrityOf(dist.String("integrity"), dist.String("shasum"))
	}
	// Dependencies as bun's Package.fromNPM lists them: dependencies,
	// then optionalDependencies (each replacing a dependency of the same
	// name), then peerDependencies (skipping a name already listed).
	add := func(name, rng string, b Behavior) {
		if name == "" {
			return
		}
		for i, d := range info.Deps {
			if d.Name != name {
				continue
			}
			if b&Optional != 0 && b&Peer == 0 {
				info.Deps = append(info.Deps[:i], info.Deps[i+1:]...)
				break
			}
			return
		}
		info.Deps = append(info.Deps, Dep{Name: name, Range: rng, Behavior: b})
	}
	for _, g := range []struct {
		key string
		b   Behavior
	}{{"dependencies", Prod}, {"optionalDependencies", Optional}} {
		if deps := o.Obj(g.key); deps != nil {
			for _, k := range deps.Keys() {
				if s, ok := deps.Get(k).(string); ok {
					add(k, s, g.b)
				}
			}
		}
	}
	optionalPeer := map[string]bool{}
	var metaOnly []string
	peers := o.Obj("peerDependencies")
	if meta := o.Obj("peerDependenciesMeta"); meta != nil {
		for _, k := range meta.Keys() {
			if mo := meta.Obj(k); mo != nil && mo.Get("optional") == true {
				optionalPeer[k] = true
				if peers == nil || !peers.Has(k) {
					metaOnly = append(metaOnly, k)
				}
			}
		}
	}
	if peers != nil {
		for _, k := range peers.Keys() {
			if s, ok := peers.Get(k).(string); ok {
				b := Peer
				if optionalPeer[k] || k == "bun" {
					b |= Optional
				}
				add(k, s, b)
			}
		}
	}
	for _, k := range metaOnly {
		add(k, "*", Peer|Optional)
	}
	for i, d := range info.Deps {
		if bundleAll || slices.Contains(bundleNames, d.Name) {
			info.Deps[i].Behavior |= Bundled
			m.Bundled = true
		}
	}
	return m, nil
}

func libcCombine(values []string) uint8 {
	set := negatableNames{names: libcNames, bits: libcBits, all: 0b110}
	return uint8(set.combine(values))
}

// manifestBin is bun's reading of bin: an object of string values (one
// entry is a named file), a string, or directories.bin.
func manifestBin(o *arbor.Object) Bin {
	switch x := o.Get("bin").(type) {
	case *arbor.Object:
		b := Bin{set: true}
		for _, k := range x.Keys() {
			if s, ok := x.Get(k).(string); ok {
				b.Names = append(b.Names, k)
				b.Paths = append(b.Paths, s)
			}
		}
		if len(b.Names) > 0 {
			return b
		}
		return Bin{}
	case string:
		if x != "" {
			return Bin{File: x, set: true}
		}
	}
	if dirs := o.Obj("directories"); dirs != nil {
		if s := dirs.String("bin"); s != "" {
			return Bin{Dir: s, set: true}
		}
	}
	return Bin{}
}

// integrityOf is the integrity bun keeps: the first supported hash of
// dist.integrity printed again, else dist.shasum as sha1.
func integrityOf(integrity, shasum string) string {
	if integrity != "" {
		algo, digest, ok := strings.Cut(integrity, "-")
		sizes := map[string]int{"sha1": 20, "sha256": 32, "sha384": 48, "sha512": 64}
		if size, known := sizes[algo]; ok && known {
			raw, err := base64.StdEncoding.DecodeString(digest)
			if err == nil && len(raw) == size {
				return algo + "-" + base64.StdEncoding.EncodeToString(raw)
			}
		}
	}
	if raw, err := hex.DecodeString(shasum); err == nil && len(raw) == 20 {
		return "sha1-" + base64.StdEncoding.EncodeToString(raw)
	}
	return ""
}
