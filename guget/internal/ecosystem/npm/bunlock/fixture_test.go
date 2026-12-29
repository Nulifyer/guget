package bunlock

import (
	"context"
	"crypto/sha1"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// A fake registry for the scenarios: real bun (oracle_integration_test.go)
// and the builder read the same documents, so what bun writes is what the
// builder must write.

type fakeVersion struct {
	v               string
	deps, opt, peer [][2]string // in manifest order
	peerOptional    []string
	bin             any
	dirBin          string
	os, cpu, libc   []string
	deprecated      string
	installScript   bool
	shasumOnly      bool
	stage           int
	bundle          []string
	bundleAll       bool
}

type fakePackage struct {
	name     string
	versions []fakeVersion
	latest   map[int]string
}

type fakeRegistry struct {
	base     string
	stage    int
	packages map[string]*fakePackage
}

func newFakeRegistry(base string, pkgs ...fakePackage) *fakeRegistry {
	r := &fakeRegistry{base: base, packages: map[string]*fakePackage{}}
	for i := range pkgs {
		p := pkgs[i]
		r.packages[p.name] = &p
	}
	return r
}

func tarballName(name string) string {
	if i := strings.LastIndex(name, "/"); i >= 0 {
		return name[i+1:]
	}
	return name
}

func fakeIntegrity(name, version string) (integrity, shasum string) {
	s := sha512.Sum512([]byte(name + "@" + version))
	h := sha1.Sum([]byte(name + "@" + version))
	return "sha512-" + base64.StdEncoding.EncodeToString(s[:]), hex.EncodeToString(h[:])
}

func (r *fakeRegistry) published(p *fakePackage) []fakeVersion {
	var out []fakeVersion
	for _, v := range p.versions {
		if v.stage <= r.stage {
			out = append(out, v)
		}
	}
	return out
}

func (r *fakeRegistry) latestOf(p *fakePackage) string {
	for s := r.stage; s >= 0; s-- {
		if v, ok := p.latest[s]; ok {
			return v
		}
	}
	latest := ""
	for _, v := range r.published(p) {
		pv := npmsemver.MustParse(v.v)
		if !pv.IsPrerelease() && (latest == "" || npmsemver.Compare(pv, npmsemver.MustParse(latest)) > 0) {
			latest = v.v
		}
	}
	return latest
}

// ordered is a JSON object that keeps its key order when marshalled.
type ordered [][2]any

func (o ordered) MarshalJSON() ([]byte, error) {
	var b strings.Builder
	b.WriteByte('{')
	for i, kv := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := jsonMarshal(kv[0])
		v, err := jsonMarshal(kv[1])
		if err != nil {
			return nil, err
		}
		b.Write(k)
		b.WriteByte(':')
		b.Write(v)
	}
	b.WriteByte('}')
	return []byte(b.String()), nil
}

func pairsObj(kv [][2]string) ordered {
	o := ordered{}
	for _, p := range kv {
		o = append(o, [2]any{p[0], p[1]})
	}
	return o
}

func (r *fakeRegistry) manifestJSON(p *fakePackage, v fakeVersion, full bool) ordered {
	integrity, shasum := fakeIntegrity(p.name, v.v)
	dist := ordered{{"shasum", shasum}, {"tarball", r.base + p.name + "/-/" + tarballName(p.name) + "-" + v.v + ".tgz"}}
	if !v.shasumOnly {
		dist = append(ordered{{"integrity", integrity}}, dist...)
	}
	m := ordered{{"name", p.name}, {"version", v.v}}
	if v.deps != nil {
		m = append(m, [2]any{"dependencies", pairsObj(v.deps)})
	}
	if v.opt != nil {
		m = append(m, [2]any{"optionalDependencies", pairsObj(v.opt)})
	}
	if v.peer != nil {
		m = append(m, [2]any{"peerDependencies", pairsObj(v.peer)})
	}
	if len(v.peerOptional) > 0 {
		meta := ordered{}
		for _, n := range v.peerOptional {
			meta = append(meta, [2]any{n, map[string]any{"optional": true}})
		}
		m = append(m, [2]any{"peerDependenciesMeta", meta})
	}
	if v.bundle != nil {
		m = append(m, [2]any{"bundleDependencies", v.bundle})
	}
	if v.bundleAll {
		m = append(m, [2]any{"bundleDependencies", true})
	}
	if v.bin != nil {
		m = append(m, [2]any{"bin", v.bin})
	}
	if v.dirBin != "" {
		m = append(m, [2]any{"directories", map[string]any{"bin": v.dirBin}})
	}
	if v.os != nil {
		m = append(m, [2]any{"os", v.os})
	}
	if v.cpu != nil {
		m = append(m, [2]any{"cpu", v.cpu})
	}
	if v.libc != nil && full {
		// The abbreviated document has no libc.
		m = append(m, [2]any{"libc", v.libc})
	}
	if v.deprecated != "" {
		m = append(m, [2]any{"deprecated", v.deprecated})
	}
	if v.installScript {
		m = append(m, [2]any{"hasInstallScript", true})
	}
	m = append(m, [2]any{"dist", dist})
	return m
}

// document is the package document at the current stage, or nil: the
// full one or the abbreviated one, which has no libc.
func (r *fakeRegistry) document(name string, full bool) ordered {
	p := r.packages[name]
	if p == nil {
		return nil
	}
	versions := ordered{}
	for _, v := range r.published(p) {
		versions = append(versions, [2]any{v.v, r.manifestJSON(p, v, full)})
	}
	if len(versions) == 0 {
		return nil
	}
	return ordered{
		{"name", name},
		{"dist-tags", map[string]any{"latest": r.latestOf(p)}},
		{"versions", versions},
		{"modified", "2020-01-01T00:00:00.000Z"},
	}
}

// Packument makes the fake registry the builder's Registry.
func (r *fakeRegistry) Packument(_ context.Context, name string) (*Packument, error) {
	doc := r.document(name, FullDocument(name))
	if doc == nil {
		return nil, fmt.Errorf("%s: 404 Not Found", name)
	}
	data, err := jsonMarshal(doc)
	if err != nil {
		return nil, err
	}
	return ParsePackument(data)
}

// scenario is a project at stage 0, then a change at stage 1: edited
// package.json files.
type scenario struct {
	name     string
	registry []fakePackage
	// before, if set, is installed first: stage 0 starts from its lockfile.
	before     string
	pkg        string
	workspaces map[string]string
	after      string
	// afterWorkspace replaces workspaces' package.json at stage 1.
	afterWorkspace map[string]string
	// files are other files of the project, such as patches, by path.
	files map[string]string
	// noConfigVersion drops configVersion from stage 0's lockfile, as
	// bun 1.2 wrote it.
	noConfigVersion bool
	// moves are what guget would pass: pins of the edited dependencies.
	moves [][2]string
	// add has the packages bun add NAME@VERSION names in each workspace
	// ("" for the root) before stage 1's manifests, which have the range
	// ^VERSION, are written: a version picked. catalogAdd is the root package.json with a catalog entry at
	// the version picked, installed instead: bun add writes no catalog.
	add        map[string][]string
	catalogAdd string
	// refused is part of the reason the builder must give for leaving
	// stage 1 to bun.
	refused string
	// refusedFor is refused for one bun release ("1.3") only, or for
	// one release after another wrote lock0 ("1.4 after 1.3").
	refusedFor map[string]string
}

// refusal is what the builder must refuse stage 1 with as release.
func (s scenario) refusal(rec recorded) string {
	key := rec.release
	if rec.from != "" {
		key += " after " + rec.from
	}
	if r, ok := s.refusedFor[key]; ok {
		return r
	}
	return s.refused
}

func (s scenario) workspaceDirs() []string {
	return slices.Sorted(maps.Keys(s.workspaces))
}

func v(version string, stage int) fakeVersion { return fakeVersion{v: version, stage: stage} }

func (f fakeVersion) with(deps ...string) fakeVersion {
	f.deps = kvPairs(deps)
	return f
}

func (f fakeVersion) optional(deps ...string) fakeVersion {
	f.opt = kvPairs(deps)
	return f
}

func (f fakeVersion) peers(deps ...string) fakeVersion {
	f.peer = kvPairs(deps)
	return f
}

func kvPairs(kv []string) [][2]string {
	out := [][2]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		out = append(out, [2]string{kv[i], kv[i+1]})
	}
	return out
}

func pkg(name string, versions ...fakeVersion) fakePackage {
	return fakePackage{name: name, versions: versions}
}

func (f fakeVersion) bundles(names ...string) fakeVersion {
	f.bundle = names
	return f
}
