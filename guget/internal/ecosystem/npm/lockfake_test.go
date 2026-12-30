package npm

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha1"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// A fake registry for the yarn and deno lockfile scenarios. Its tarballs
// are real and the same from run to run, since yarn and deno download and
// check them: the tool in its container (lock_oracle_integration_test.go)
// and the writers read the same registry, so what the tool writes is what
// the writer must write.

// fakeRelease is one version of a fake package.
type fakeRelease struct {
	v            string
	stage        int
	deps, opt    map[string]string
	peer         map[string]string
	peerOptional []string
	bin          map[string]string
	os, cpu      []string
	deprecated   string
	// deprecatedFrom and deprecatedUntil limit deprecated to the stages
	// from the one and before the other, when set.
	deprecatedFrom, deprecatedUntil int
	license                         string
	noIntegrity                     bool // an old package: dist has no integrity
	scripts                         map[string]string
	extraFiles                      map[string]string
	executableMain                  bool
	extra                           map[string]any // more package.json fields
	at                              time.Time      // when it was published; default days after 2020-01-01
}

func rel(v string, stage int) fakeRelease { return fakeRelease{v: v, stage: stage} }

// young is r published an hour ago.
func (r fakeRelease) young() fakeRelease {
	r.at = time.Now().UTC().Add(-time.Hour)
	return r
}

func (r fakeRelease) with(kv ...string) fakeRelease {
	r.deps = pairs(kv)
	return r
}

func (r fakeRelease) optional(kv ...string) fakeRelease {
	r.opt = pairs(kv)
	return r
}

func (r fakeRelease) peers(kv ...string) fakeRelease {
	r.peer = pairs(kv)
	return r
}

func pairs(kv []string) map[string]string {
	m := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return m
}

type fakePkg struct {
	name     string
	releases []fakeRelease
	latest   map[int]string // latest dist-tag by stage; default newest stable
}

func fpkg(name string, releases ...fakeRelease) fakePkg {
	return fakePkg{name: name, releases: releases}
}

// fakeNpm serves fake packages as they stand at a stage.
type fakeNpm struct {
	mu       sync.Mutex
	base     string
	stage    int
	packages map[string]*fakePkg
	tarballs map[string][]byte // "name@version"
}

func newFakeNpm(base string, pkgs ...fakePkg) *fakeNpm {
	r := &fakeNpm{base: base, packages: map[string]*fakePkg{}, tarballs: map[string][]byte{}}
	for i := range pkgs {
		p := pkgs[i]
		r.packages[p.name] = &p
	}
	return r
}

func (r *fakeNpm) setStage(s int) {
	r.mu.Lock()
	r.stage = s
	r.mu.Unlock()
}

func (r *fakeNpm) published(p *fakePkg) []fakeRelease {
	var out []fakeRelease
	for _, v := range p.releases {
		if v.stage <= r.stage {
			out = append(out, v)
		}
	}
	return out
}

func (r *fakeNpm) latestOf(p *fakePkg) string {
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

func compareVersions(a, b string) int {
	c, _ := (Versioning{}).Compare(a, b)
	return c
}

// pkgJSON is the package.json inside the tarball, which is also the
// version's manifest in the document, without dist.
func (r *fakeNpm) pkgJSON(p *fakePkg, v fakeRelease) map[string]any {
	m := map[string]any{"name": p.name, "version": v.v}
	if v.license != "" {
		m["license"] = v.license
	} else {
		m["license"] = "MIT"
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
	if v.os != nil {
		m["os"] = v.os
	}
	if v.cpu != nil {
		m["cpu"] = v.cpu
	}
	if v.scripts != nil {
		m["scripts"] = v.scripts
	}
	maps.Copy(m, v.extra)
	return m
}

// tarball is the package's .tgz, the same bytes every time.
func (r *fakeNpm) tarball(p *fakePkg, v fakeRelease) []byte {
	key := p.name + "@" + v.v
	if t, ok := r.tarballs[key]; ok {
		return t
	}
	files := map[string]string{"index.js": "module.exports = " + strconvQuote(key) + ";\n"}
	pj, _ := json.MarshalIndent(r.pkgJSON(p, v), "", "  ")
	files["package.json"] = string(pj) + "\n"
	executable := map[string]bool{}
	for _, target := range v.bin {
		target = strings.TrimPrefix(target, "./")
		files[target] = "#!/usr/bin/env node\nrequire('../index.js');\n"
		executable[target] = true
	}
	maps.Copy(files, v.extraFiles)
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	mtime := time.Date(1985, 10, 26, 8, 15, 0, 0, time.UTC)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		mode := int64(0o644)
		if executable[name] || (v.executableMain && name == "index.js") {
			mode = 0o755
		}
		data := files[name]
		tw.WriteHeader(&tar.Header{Name: "package/" + name, Mode: mode, Size: int64(len(data)), ModTime: mtime, Typeflag: tar.TypeReg, Format: tar.FormatUSTAR})
		io.WriteString(tw, data)
	}
	tw.Close()
	gz.Close()
	r.tarballs[key] = buf.Bytes()
	return buf.Bytes()
}

func strconvQuote(s string) string { b, _ := json.Marshal(s); return string(b) }

func tarballBase(name string) string {
	if i := strings.LastIndex(name, "/"); i >= 0 {
		return name[i+1:]
	}
	return name
}

func (r *fakeNpm) manifest(p *fakePkg, v fakeRelease) map[string]any {
	m := r.pkgJSON(p, v)
	t := r.tarball(p, v)
	s := sha512.Sum512(t)
	h := sha1.Sum(t)
	dist := map[string]any{
		"shasum":  hex.EncodeToString(h[:]),
		"tarball": r.base + p.name + "/-/" + tarballBase(p.name) + "-" + v.v + ".tgz",
	}
	if !v.noIntegrity {
		dist["integrity"] = "sha512-" + base64.StdEncoding.EncodeToString(s[:])
	}
	m["dist"] = dist
	m["_id"] = p.name + "@" + v.v
	if v.deprecated != "" && r.stage >= v.deprecatedFrom && (v.deprecatedUntil == 0 || r.stage < v.deprecatedUntil) {
		m["deprecated"] = v.deprecated
	}
	return m
}

func (r *fakeNpm) document(name string) map[string]any {
	p := r.packages[name]
	if p == nil {
		return nil
	}
	versions := map[string]any{}
	times := map[string]any{"created": "2020-01-01T00:00:00.000Z", "modified": "2020-01-01T00:00:00.000Z"}
	for i, v := range r.published(p) {
		versions[v.v] = r.manifest(p, v)
		at := v.at
		if at.IsZero() {
			at = time.Date(2020, 1, 1+i, 0, 0, 0, 0, time.UTC)
		}
		times[v.v] = at.Format("2006-01-02T15:04:05.000Z")
	}
	if len(versions) == 0 {
		return nil
	}
	return map[string]any{"name": name, "dist-tags": map[string]any{"latest": r.latestOf(p)}, "versions": versions, "time": times}
}

func (r *fakeNpm) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	path, err := url.PathUnescape(strings.TrimPrefix(req.URL.EscapedPath(), "/"))
	if err != nil {
		http.NotFound(w, req)
		return
	}
	// name/-/base-version.tgz
	if i := strings.Index(path, "/-/"); i > 0 && strings.HasSuffix(path, ".tgz") {
		name := path[:i]
		p := r.packages[name]
		if p == nil {
			http.NotFound(w, req)
			return
		}
		file := strings.TrimSuffix(path[i+3:], ".tgz")
		for _, v := range r.published(p) {
			if file == tarballBase(name)+"-"+v.v {
				w.Header().Set("Content-Type", "application/octet-stream")
				w.Write(r.tarball(p, v))
				return
			}
		}
		http.NotFound(w, req)
		return
	}
	var doc any
	if d := r.document(path); d != nil {
		doc = d
	} else if i := strings.LastIndex(path, "/"); i > 0 {
		// name/version
		if p := r.packages[path[:i]]; p != nil {
			for _, v := range r.published(p) {
				if v.v == path[i+1:] {
					doc = r.manifest(p, v)
				}
			}
		}
	}
	if doc == nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"error":"Not found"}`)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(doc)
}

// handlerDoer answers requests from a handler, in process.
type handlerDoer struct{ h http.Handler }

func (d handlerDoer) Do(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	d.h.ServeHTTP(rec, req)
	resp := rec.Result()
	resp.Request = req
	return resp, nil
}

// fakeRegistryURL is the registry address the recorded lockfiles name.
const fakeRegistryURL = "http://registry.test/"

// lockScenario is a project at stage 0, then a change at stage 1: edited
// files, the moves guget passes, and what the tool runs for them.
type lockScenario struct {
	name     string
	registry []fakePkg
	files    map[string]string // stage 0
	after    map[string]string // stage 1 changes; "" deletes
	moves    []ecosystem.LockMove
	// exact is a version the user picked, "name@version": the tool runs
	// with that version in package.json, as its add saves it, and the
	// writer with ^version, the range guget keeps (rangedPick).
	exact string
	// up names packages the tool updates at stage 1 (yarn up -R for
	// berry) instead of a plain install.
	up []string
	// lockfile is the lockfile's path relative to the project.
	lockfile string
	// why is the reason the writer leaves the change to the tool, if it
	// does.
	why string
	// held is what the writer reports it could not move.
	held []string
	// edit0 changes the tool's stage 0 lockfile before stage 1, for
	// lockfiles an older tool wrote.
	edit0 func(string) string
	// For deno: the fake jsr registry and remote modules the tool reads,
	// and what it runs at stage 0 (sh -c) in place of deno install.
	jsr    []fakeJsrPkg
	remote map[string]fakeRemote
	deno0  string
}

// fakeJsrPkg is a package of the fake jsr registry. Each version has one
// module, mod.ts, which imports what imports names.
type fakeJsrPkg struct {
	name     string // @scope/name
	releases []fakeJsrRelease
}

type fakeJsrRelease struct {
	v       string
	stage   int
	imports []string
}

func jsrRel(v string, stage int, imports ...string) fakeJsrRelease {
	return fakeJsrRelease{v: v, stage: stage, imports: imports}
}

// fakeRemote is a module served at remote/<path>, or a redirect to
// another path.
type fakeRemote struct {
	body, redirect string
}

func (sc lockScenario) lockName() string {
	if sc.lockfile != "" {
		return sc.lockfile
	}
	return "yarn.lock"
}

func writeScenarioFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if content == "" {
			os.Remove(p)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// replayLockScenario writes the project at stage 1 over the recorded stage
// 0 lockfile and has the writer write it, against the fake registry at
// stage 1, through the front end's path (WriteLock with the stage 1 files
// as changes). It returns the lockfile written, held and why.
// rangedPick is text, a package.json or a lockfile of yarn or deno, with
// the range ^version where it asks for exact, "name@version".
func rangedPick(exact, text string) string {
	name, v, ok := strings.Cut(exact, "@")
	if !ok {
		return text
	}
	var swaps []string
	for _, form := range []string{`"NAME":"V"`, "NAME@V:\n", `"NAME@npm:V":`, `NAME: "npm:V"`, `"npm:NAME@V"`} {
		at := func(rng string) string {
			return strings.NewReplacer("NAME", name, "V", rng).Replace(form)
		}
		rng := "^" + v
		if major, ok := strings.CutSuffix(v, ".0.0"); ok && strings.HasPrefix(form, `"npm:`) {
			rng = major // as deno writes ^1.0.0
		}
		swaps = append(swaps, at(v), at(rng))
	}
	return strings.NewReplacer(swaps...).Replace(text)
}

func replayLockScenario(t *testing.T, golden string, sc lockScenario, env map[string]string) (string, []string, bool, string, error) {
	t.Helper()
	lock0, err := os.ReadFile(filepath.Join(golden, "lock0"))
	if err != nil {
		t.Skipf("no recorded lockfile: %v", err)
	}
	dir := t.TempDir()
	writeScenarioFiles(t, dir, sc.files)
	lockfile := filepath.Join(dir, filepath.FromSlash(sc.lockName()))
	if err := os.WriteFile(lockfile, lock0, 0o644); err != nil {
		t.Fatal(err)
	}
	var changes []edit.Change
	for _, name := range slices.Sorted(maps.Keys(sc.after)) {
		p := filepath.Join(dir, filepath.FromSlash(name))
		before, _ := os.ReadFile(p)
		if sc.after[name] == "" && filepath.Base(p) == "package.json" {
			// A workspace that is gone, before guget edits the rest.
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if sc.after[name] == "" {
			changes = append(changes, edit.Change{Path: p, Before: before, Delete: true})
			continue
		}
		if before == nil {
			// A new file (a workspace): on disk, as the front end has it
			// only once written; the writer reads through changes first.
			writeScenarioFiles(t, dir, map[string]string{name: sc.after[name]})
		}
		changes = append(changes, edit.Change{Path: p, Before: before, After: []byte(rangedPick(sc.exact, sc.after[name]))})
	}
	reg := newFakeNpm(fakeRegistryURL, sc.registry...)
	if env["stage"] != "0" {
		reg.setStage(1)
	}
	e := map[string]string{"npm_config_registry": fakeRegistryURL, "YARN_NPM_REGISTRY_SERVER": strings.TrimSuffix(fakeRegistryURL, "/")}
	maps.Copy(e, env)
	a := New(Options{HTTP: handlerDoer{reg}, Home: t.TempDir(), Env: envMap(e)})
	moves := slices.Clone(sc.moves)
	for i, m := range moves {
		if m.Picked != "" {
			moves[i].Picked = filepath.Join(dir, filepath.FromSlash(m.Picked))
		}
	}
	change, held, ok, why, err := a.WriteLock(context.Background(), lockfile, changes, moves)
	if err != nil || !ok {
		return "", held, ok, why, err
	}
	if change.Path == "" {
		return string(lock0), held, ok, why, nil
	}
	return string(change.After), held, ok, why, nil
}
