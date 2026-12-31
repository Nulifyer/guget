package pnpmlock

import (
	"context"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"strconv"
	"strings"
	"time"
)

// A fake registry for the scenarios: real pnpm (oracle_integration_test.go)
// and the writer read the same documents, so what pnpm writes is what the
// writer must write.

type fakeVersion struct {
	v            string
	deps, opt    map[string]string
	peer         map[string]string
	peerOptional []string
	bin          any
	engines      map[string]any
	os, cpu      []string
	// libc is in the full manifest only, as the npm registry has it;
	// lateLibc is the libc from stage 1 on.
	libc, lateLibc []string
	deprecated     string
	// lateDeprecated deprecates the version from stage 1 on.
	lateDeprecated string
	stage          int // the stage it is published at
	// young is a version published within the last day, which a release-age
	// gate holds back. undeprecated has an empty deprecation message.
	young, undeprecated bool
	extra               map[string]any
}

type fakePackage struct {
	name     string
	versions []fakeVersion
	// latest is the latest dist-tag by stage; by default the newest
	// stable version published.
	latest map[int]string
	// tags are further dist-tags.
	tags map[string]string
}

type fakeRegistry struct {
	base     string
	stage    int
	gate     bool // a release-age gate holds back young versions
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

// pkg is a fake package whose versions are published at stage 0 and take
// deps from the map given for them.
func pkg(name string, versions ...fakeVersion) fakePackage {
	return fakePackage{name: name, versions: versions}
}

func ver(v string, deps ...string) fakeVersion {
	fv := fakeVersion{v: v}
	for i := 0; i+1 < len(deps); i += 2 {
		if fv.deps == nil {
			fv.deps = map[string]string{}
		}
		fv.deps[deps[i]] = deps[i+1]
	}
	return fv
}

// at publishes v at stage.
func (v fakeVersion) at(stage int) fakeVersion { v.stage = stage; return v }

func fakeIntegrity(name, version string) string {
	s := sha512.Sum512([]byte(name + "@" + version))
	return "sha512-" + base64.StdEncoding.EncodeToString(s[:])
}

func unscopedName(name string) string {
	if i := strings.LastIndex(name, "/"); i >= 0 {
		return name[i+1:]
	}
	return name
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
		if strings.Contains(v.v, "-") {
			continue
		}
		if latest == "" || compareVersions(v.v, latest) > 0 {
			latest = v.v
		}
	}
	return latest
}

func (r *fakeRegistry) manifestJSON(p *fakePackage, v fakeVersion, full bool) map[string]any {
	m := map[string]any{
		"name":    p.name,
		"version": v.v,
		"dist": map[string]any{
			"integrity": fakeIntegrity(p.name, v.v),
			"tarball":   r.base + p.name + "/-/" + unscopedName(p.name) + "-" + v.v + ".tgz",
		},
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
	if v.engines != nil {
		m["engines"] = v.engines
	}
	if v.os != nil {
		m["os"] = v.os
	}
	if v.cpu != nil {
		m["cpu"] = v.cpu
	}
	if libc := r.libcOf(v); full && libc != nil {
		m["libc"] = libc
	}
	if d := r.deprecation(v); d != "" {
		m["deprecated"] = d
	} else if v.undeprecated {
		m["deprecated"] = ""
	}
	maps.Copy(m, v.extra)
	return m
}

func (r *fakeRegistry) libcOf(v fakeVersion) []string {
	if v.lateLibc != nil && r.stage >= 1 {
		return v.lateLibc
	}
	return v.libc
}

func (r *fakeRegistry) deprecation(v fakeVersion) string {
	if v.lateDeprecated != "" && r.stage >= 1 {
		return v.lateDeprecated
	}
	return v.deprecated
}

// registryTime is how the npm registry writes a time.
const registryTime = "2006-01-02T15:04:05.000Z"

func (r *fakeRegistry) distTags(p *fakePackage) map[string]string {
	tags := map[string]string{"latest": r.latestOf(p)}
	maps.Copy(tags, p.tags)
	return tags
}

// document is the package document at the current stage, full or
// abbreviated, or nil.
func (r *fakeRegistry) document(name string, full bool) map[string]any {
	p := r.packages[name]
	if p == nil {
		return nil
	}
	versions := map[string]any{}
	times := map[string]any{"created": "2020-01-01T00:00:00.000Z", "modified": "2020-06-01T00:00:00.000Z"}
	for i, v := range r.published(p) {
		versions[v.v] = r.manifestJSON(p, v, full)
		published := time.Date(2020, 1, 1+i, 0, 0, 0, 0, time.UTC)
		if v.young {
			published = time.Now().UTC().Add(-time.Hour)
			times["modified"] = published.Format(registryTime)
		}
		times[v.v] = published.Format(registryTime)
	}
	if len(versions) == 0 {
		return nil
	}
	return map[string]any{
		"name":      name,
		"dist-tags": r.distTags(p),
		"modified":  times["modified"],
		"versions":  versions,
		"time":      times,
	}
}

func (r *fakeRegistry) Packument(_ context.Context, name string) (*Packument, error) {
	p := r.packages[name]
	if p == nil || len(r.published(p)) == 0 {
		return nil, fmt.Errorf("%s: 404 Not Found", name)
	}
	doc := &Packument{DistTags: r.distTags(p)}
	for _, v := range r.published(p) {
		doc.Versions = append(doc.Versions, PackumentVersion{Version: v.v, Deprecated: r.deprecation(v) != "",
			Undeprecated: v.undeprecated, Hidden: r.gate && v.young})
	}
	return doc, nil
}

func (r *fakeRegistry) Deprecations(_ context.Context, name string) (map[string]string, error) {
	p := r.packages[name]
	if p == nil {
		return nil, fmt.Errorf("%s: 404 Not Found", name)
	}
	out := map[string]string{}
	for _, v := range r.published(p) {
		if d := r.deprecation(v); d != "" {
			out[v.v] = d
		}
	}
	return out, nil
}

func (r *fakeRegistry) Manifest(_ context.Context, name, version string) (*Manifest, error) {
	p := r.packages[name]
	if p == nil {
		return nil, fmt.Errorf("%s: 404 Not Found", name)
	}
	for _, v := range r.published(p) {
		if v.v == version {
			data, _ := json.Marshal(r.manifestJSON(p, v, true))
			return ParseManifest(data, r.base)
		}
	}
	return nil, fmt.Errorf("%s@%s: 404 Not Found", name, version)
}

// compareVersions orders plain x.y.z versions, enough for the fixtures.
func compareVersions(a, b string) int {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < 3; i++ {
		var x, y int
		fmt.Sscan(pa[i], &x)
		fmt.Sscan(pb[i], &y)
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

// scenario is a project at stage 0 and a change at stage 1: edited files
// and a pnpm command (install unless given), with the moves guget asks
// for.
type scenario struct {
	name     string
	registry []fakePackage
	files    map[string]string // path -> content at stage 0
	after    map[string]string // files changed at stage 1
	command  []string          // pnpm's command at stage 1; nil: install
	pins     map[string]string // name -> version guget pins (a manifest edit)
	// picked are pins of one project's own: directory -> name -> version.
	picked map[string]map[string]string
	// majors limits the scenario to some pnpm majors; nil: all.
	majors []int
	// refused are the majors the writer refuses the change for.
	refused []int
	// pnpm is the release of one major to record with, when not the default.
	pnpm string
}

// registryAt is sc's registry as the project's pnpm of major reads it: pnpm
// 11 and later hold back what is younger than a day.
func (sc scenario) registryAt(major int) *fakeRegistry {
	r := newFakeRegistry("http://registry.test/", sc.registry...)
	r.gate = major >= 11 || major == 10 && strings.Contains(sc.files["pnpm-workspace.yaml"], "minimumReleaseAge: ")
	return r
}

// oracleVersions are the pnpm releases the scenarios are recorded with,
// run through corepack in a node:24 container.
var oracleVersions = map[int]string{9: "9.15.9", 10: "10.34.10", 11: "11.29.1", 12: "12.30.1"}

// oracleMajors are the pnpm majors the scenarios are recorded with.
var oracleMajors = []int{9, 10, 11, 12}

// pnpmPlaceholder in a scenario's files is the pnpm release it is
// recorded with.
const pnpmPlaceholder = "{{pnpm}}"

// filesAt are files with the pnpm release of major in place of
// pnpmPlaceholder.
func (sc scenario) filesAt(files map[string]string, major int) map[string]string {
	out := map[string]string{}
	for k, v := range files {
		out[k] = strings.ReplaceAll(v, pnpmPlaceholder, sc.pnpmVersion(major))
	}
	return out
}

// pnpmVersion is the pnpm release sc is recorded with under major.
func (sc scenario) pnpmVersion(major int) string {
	if strings.HasPrefix(sc.pnpm, strconv.Itoa(major)+".") {
		return sc.pnpm
	}
	// GUGET_ORACLE_PNPM<major> records and compares another release of
	// that major, to widen the releases the writer covers.
	if v := os.Getenv("GUGET_ORACLE_PNPM" + strconv.Itoa(major)); v != "" {
		return v
	}
	return oracleVersions[major]
}
