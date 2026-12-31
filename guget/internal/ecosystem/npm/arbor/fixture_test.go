package arbor

import (
	"context"
	"crypto/sha1"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// A fake registry for the scenarios: real npm (oracle_integration_test.go)
// and the builder read the same documents, so what npm writes is what the
// builder must write.

type fakeVersion struct {
	v                string
	deps, opt, peer  map[string]string
	peerOptional     []string // names in peer that are optional
	bin              any
	license          any
	funding          any
	engines          map[string]string
	os, cpu          []string
	deprecated       string
	installScript    bool
	stage            int // the stage it is published at
	bundle           []string
	extra            map[string]any
	tagLatestAtStage map[int]bool
}

type fakePackage struct {
	name     string
	versions []fakeVersion
	// latest is the latest dist-tag by stage; by default the newest
	// published version.
	latest map[int]string
}

// fakeRegistry serves fake packages as they stand at a stage.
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
		if !strings.Contains(v.v, "-") && (latest == "" || versionCompare(v.v, latest) > 0) {
			latest = v.v
		}
	}
	return latest
}

// manifestJSON is one version's manifest as the full document has it.
func (r *fakeRegistry) manifestJSON(p *fakePackage, v fakeVersion) map[string]any {
	integrity, shasum := fakeIntegrity(p.name, v.v)
	m := map[string]any{
		"name":    p.name,
		"version": v.v,
		"dist": map[string]any{
			"integrity": integrity,
			"shasum":    shasum,
			"tarball":   r.base + p.name + "/-/" + tarballName(p.name) + "-" + v.v + ".tgz",
		},
		"_id": p.name + "@" + v.v,
	}
	if v.deps != nil {
		m["dependencies"] = v.deps
	}
	if v.opt != nil {
		m["optionalDependencies"] = v.opt
	}
	if v.peer != nil {
		m["peerDependencies"] = v.peer
	}
	if len(v.peerOptional) > 0 {
		meta := map[string]any{}
		for _, n := range v.peerOptional {
			meta[n] = map[string]any{"optional": true}
		}
		m["peerDependenciesMeta"] = meta
	}
	if v.bin != nil {
		m["bin"] = v.bin
	}
	if v.license != nil {
		m["license"] = v.license
	} else {
		m["license"] = "MIT"
	}
	if v.funding != nil {
		m["funding"] = v.funding
	}
	if v.engines != nil {
		m["engines"] = v.engines
	}
	if v.os != nil {
		m["os"] = v.os
	}
	if v.cpu != nil {
		m["cpu"] = v.cpu
	}
	if v.deprecated != "" {
		m["deprecated"] = v.deprecated
	}
	if v.installScript {
		m["scripts"] = map[string]any{"postinstall": "node install.js"}
		m["hasInstallScript"] = true
	}
	if v.bundle != nil {
		m["bundleDependencies"] = v.bundle
	}
	maps.Copy(m, v.extra)
	return m
}

// document is the full package document at the current stage, or nil.
func (r *fakeRegistry) document(name string) map[string]any {
	p := r.packages[name]
	if p == nil {
		return nil
	}
	versions := map[string]any{}
	times := map[string]any{"created": "2020-01-01T00:00:00.000Z", "modified": "2020-01-01T00:00:00.000Z"}
	for i, v := range r.published(p) {
		versions[v.v] = r.manifestJSON(p, v)
		times[v.v] = time.Date(2020, 1, 1+i, 0, 0, 0, 0, time.UTC).Format("2006-01-02T15:04:05.000Z")
	}
	if len(versions) == 0 {
		return nil
	}
	return map[string]any{
		"name":      name,
		"dist-tags": map[string]any{"latest": r.latestOf(p)},
		"versions":  versions,
		"time":      times,
	}
}

// Packument and Manifest make the fake registry the builder's Registry.
func (r *fakeRegistry) Packument(_ context.Context, name string) (*Packument, error) {
	p := r.packages[name]
	if p == nil || len(r.published(p)) == 0 {
		return nil, fmt.Errorf("%s: 404 Not Found", name)
	}
	doc := &Packument{DistTags: map[string]string{"latest": r.latestOf(p)}}
	for _, v := range r.published(p) {
		doc.Versions = append(doc.Versions, PackumentVersion{Version: v.v, Deprecated: v.deprecated != ""})
	}
	return doc, nil
}

func (r *fakeRegistry) Manifest(_ context.Context, name, version string) (*Object, error) {
	p := r.packages[name]
	if p == nil {
		return nil, fmt.Errorf("%s: 404 Not Found", name)
	}
	for _, v := range r.published(p) {
		if v.v == version {
			data, _ := json.Marshal(r.manifestJSON(p, v))
			return ParseObject(data)
		}
	}
	return nil, fmt.Errorf("%s@%s: 404 Not Found", name, version)
}

// scenario is a project at stage 0, then a change at stage 1: an edited
// package.json, npm update of some names, or both.
type scenario struct {
	name       string
	registry   []fakePackage
	pkg        string
	workspaces map[string]string // directory -> package.json at stage 0
	// after is package.json at stage 1; empty keeps pkg.
	after          string
	afterWorkspace map[string]string
	update         []string
	// install has the packages npm install NAME@VERSION names by directory
	// ("" for the root), one command for each; after is then what npm
	// leaves in package.json.
	install map[string][]string
	// reinstall has the dependencies by directory that npm uninstall removes
	// before npm install of after, which npm refuses over the old lockfile.
	reinstall map[string][]string
	// lockfileVersion makes npm write that version at stage 0.
	lockfileVersion int
	// refuses is the why the builder gives for leaving stage 1 to npm.
	refuses string
	// strict makes npm run stage 1 with strict-peer-deps.
	strict bool
}

func (s scenario) workspaceDirs() []string {
	return slices.Sorted(maps.Keys(s.workspaces))
}
