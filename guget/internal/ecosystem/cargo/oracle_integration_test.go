//go:build integration

package cargo

// These tests run the real cargo against a sparse registry served from
// httptest and compare what it does with what guget does. cargo reaches the
// registry through [source.crates-io] replace-with in a CARGO_HOME made for
// the test, so nothing leaves the machine and the user's own Cargo
// configuration is never read.

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// fakeCrate is one version the fake registry publishes.
type fakeCrate struct {
	name, version string
	yanked        bool
	deps          []fakeDep
	// rustVersion is the index's rust_version, or empty.
	rustVersion string
}

type fakeDep struct {
	name, req, kind, target string
	optional                bool
}

// universe is every crate the oracle registry publishes.
var universe = func() []fakeCrate {
	var out []fakeCrate
	add := func(name string, versions ...string) {
		for _, v := range versions {
			out = append(out, fakeCrate{name: name, version: strings.TrimSuffix(v, "!"), yanked: strings.HasSuffix(v, "!")})
		}
	}
	add("anyhow", "1.0.80", "1.0.90")
	add("log", "0.4.20", "0.4.22")
	add("serde", "1.0.100", "1.0.200", "1.0.201!", "2.0.0-alpha.1")
	add("tokio", "1.40.0")
	add("libc", "0.2.150")
	add("rand_core", "0.5.1", "0.6.4")
	out = append(out,
		fakeCrate{name: "rand", version: "0.7.3", deps: []fakeDep{{name: "rand_core", req: "^0.5"}}},
		fakeCrate{name: "rand", version: "0.8.5", deps: []fakeDep{
			{name: "rand_core", req: "^0.6"},
			{name: "libc", req: "^0.2", target: "cfg(unix)", optional: false},
			{name: "log", req: "^0.4", optional: true},
		}},
		fakeCrate{name: "getrandom", version: "0.2.10", deps: []fakeDep{{name: "rand", req: "^0.7"}, {name: "anyhow", req: "^1", kind: "dev"}}},
	)
	// pick has the versions requirement matching is checked against.
	add("pick", "0.0.3", "0.0.4", "0.1.0", "0.1.5", "0.2.0", "0.2.3", "1.0.0", "1.2.0", "1.2.5", "1.3.0-beta.1", "1.3.0", "1.4.0!", "2.0.0-alpha.1", "2.0.0-alpha.2")
	// pre has SemVer's own precedence example, to check ordering.
	add("pre", "1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-alpha.beta", "1.0.0-beta", "1.0.0-beta.2", "1.0.0-beta.11", "1.0.0-rc.1", "1.0.0", "1.0.1-0", "1.0.1-a", "1.0.1-A")
	add("onlypre", "0.1.0-alpha.1", "0.1.0-alpha.2")
	add("yankedtop", "1.0.0", "1.1.0!")
	return out
}()

// oracleRegistry serves universe as a sparse index with .crate downloads.
type oracleRegistry struct {
	srv   *httptest.Server
	files map[string][]byte
	mu    sync.Mutex
	hits  map[string]int
}

func newOracleRegistry(t *testing.T) *oracleRegistry { return newRegistryOf(t, universe) }

// newRegistryOf serves crates as a sparse index with downloads and a web API.
func newRegistryOf(t *testing.T, crates []fakeCrate) *oracleRegistry {
	t.Helper()
	r := &oracleRegistry{files: map[string][]byte{}, hits: map[string]int{}}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		path := strings.TrimPrefix(req.URL.Path, "/")
		r.mu.Lock()
		r.hits[path]++
		body, ok := r.files[path]
		r.mu.Unlock()
		if path == "api/v1/crates" {
			body, ok = searchAnswer(crates, req.URL.Query().Get("q"), req.URL.Query().Get("per_page")), true
		}
		if !ok {
			http.NotFound(w, req)
			return
		}
		w.Write(body)
	}))
	t.Cleanup(r.srv.Close)
	r.files["config.json"] = []byte(`{"dl":"` + r.srv.URL + `/dl/{crate}/{version}/download","api":"` + r.srv.URL + `"}`)
	lines := map[string]*bytes.Buffer{}
	for _, c := range crates {
		archive := crateArchive(c)
		sum := sha256.Sum256(archive)
		r.files["dl/"+c.name+"/"+c.version+"/download"] = archive
		deps := []map[string]any{}
		for _, d := range c.deps {
			kind := d.kind
			if kind == "" {
				kind = "normal"
			}
			var target any
			if d.target != "" {
				target = d.target
			}
			deps = append(deps, map[string]any{"name": d.name, "req": d.req, "features": []string{}, "optional": d.optional,
				"default_features": true, "target": target, "kind": kind})
		}
		features := map[string][]string{"std": {}, "rt": {}}
		entry := map[string]any{"name": c.name, "vers": c.version, "deps": deps, "cksum": hex.EncodeToString(sum[:]),
			"features": features, "yanked": c.yanked}
		if c.rustVersion != "" {
			entry["rust_version"] = c.rustVersion
		}
		line, _ := json.Marshal(entry)
		p := indexPath(c.name)
		if lines[p] == nil {
			lines[p] = &bytes.Buffer{}
		}
		lines[p].Write(line)
		lines[p].WriteByte('\n')
	}
	for p, b := range lines {
		r.files[p] = b.Bytes()
	}
	return r
}

// searchAnswer is the registry web API's search result: crates whose name
// contains q, by name, with the fields the registry API spec defines.
func searchAnswer(crates []fakeCrate, q, perPage string) []byte {
	limit, _ := strconv.Atoi(perPage)
	if limit <= 0 {
		limit = 10
	}
	best := map[string]fakeCrate{}
	var names []string
	for _, c := range crates {
		if !strings.Contains(c.name, q) || c.yanked {
			continue
		}
		prev, ok := best[c.name]
		if !ok {
			names = append(names, c.name)
		}
		if !ok || Newer(c.version, prev.version) {
			best[c.name] = c
		}
	}
	sort.Strings(names)
	total := len(names)
	if len(names) > limit {
		names = names[:limit]
	}
	found := []map[string]any{}
	for _, n := range names {
		found = append(found, map[string]any{"name": n, "max_version": best[n].version, "description": "the " + n + " crate"})
	}
	out, _ := json.Marshal(map[string]any{"crates": found, "meta": map[string]any{"total": total}})
	return out
}

func Newer(a, b string) bool {
	c, _ := Versioning{}.Compare(a, b)
	return c > 0
}

// crateArchive builds the .crate file cargo downloads for c.
func crateArchive(c fakeCrate) []byte {
	var manifest strings.Builder
	fmt.Fprintf(&manifest, "[package]\nname = %q\nversion = %q\nedition = \"2021\"\n\n[features]\nstd = []\nrt = []\n", c.name, c.version)
	for _, d := range c.deps {
		table := "dependencies"
		switch d.kind {
		case "dev":
			table = "dev-dependencies"
		case "build":
			table = "build-dependencies"
		}
		if d.target != "" {
			table = "target.'" + d.target + "'." + table
		}
		fmt.Fprintf(&manifest, "\n[%s.%s]\nversion = %q\noptional = %v\n", table, d.name, d.req, d.optional)
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	prefix := c.name + "-" + c.version + "/"
	for _, f := range []struct{ name, body string }{{"Cargo.toml", manifest.String()}, {"src/lib.rs", ""}} {
		tw.WriteHeader(&tar.Header{Name: prefix + f.name, Mode: 0o644, Size: int64(len(f.body)), Typeflag: tar.TypeReg})
		tw.Write([]byte(f.body))
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

// oracle is a Cargo home pointed at an oracle registry, with cargo found.
type oracle struct {
	t     *testing.T
	reg   *oracleRegistry
	home  string // CARGO_HOME, also HOME
	extra string // more config.toml text
}

func newOracle(t *testing.T, extraConfig string) *oracle {
	t.Helper()
	if _, err := exec.LookPath("cargo"); err != nil {
		t.Skip("cargo is not installed")
	}
	o := &oracle{t: t, reg: newOracleRegistry(t), home: t.TempDir(), extra: extraConfig}
	config := "[source.crates-io]\nreplace-with = \"fake\"\n\n[source.fake]\nregistry = \"sparse+" + o.reg.srv.URL + "/\"\n\n" +
		"[registries.fake]\nindex = \"sparse+" + o.reg.srv.URL + "/\"\n\n[net]\nretry = 0\n" + strings.ReplaceAll(extraConfig, "URL", o.reg.srv.URL)
	if err := os.WriteFile(filepath.Join(o.home, "config.toml"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	return o
}

// addRegistry serves crates as a second registry, named name in the
// oracle's Cargo configuration.
func (o *oracle) addRegistry(t *testing.T, name string, crates []fakeCrate) *oracleRegistry {
	t.Helper()
	reg := newRegistryOf(t, crates)
	path := filepath.Join(o.home, "config.toml")
	config, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	config = append(config, "\n[registries."+name+"]\nindex = \"sparse+"+reg.srv.URL+"/\"\n"...)
	if err := os.WriteFile(path, config, 0o644); err != nil {
		t.Fatal(err)
	}
	return reg
}

func (o *oracle) env() []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "CARGO_") && !strings.HasPrefix(kv, "HOME=") {
			env = append(env, kv)
		}
	}
	// cargo may be rustup's proxy, which finds its toolchains under
	// RUSTUP_HOME (~/.rustup by default); keep that pointing at the real
	// installation while HOME moves.
	if os.Getenv("RUSTUP_HOME") == "" {
		if home, err := os.UserHomeDir(); err == nil {
			env = append(env, "RUSTUP_HOME="+filepath.Join(home, ".rustup"))
		}
	}
	return append(env, "CARGO_HOME="+o.home, "HOME="+o.home, "CARGO_TERM_COLOR=never")
}

// cargo runs cargo in dir and returns its output and error.
func (o *oracle) cargo(dir string, args ...string) (string, error) {
	cmd := exec.Command("cargo", args...)
	cmd.Dir = dir
	cmd.Env = o.env()
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// mustCargoEnv is mustCargo with env added, as a restore step's
// ecosystem.Command.Env adds it.
func (o *oracle) mustCargoEnv(t *testing.T, env []string, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("cargo", args...)
	cmd.Dir = dir
	cmd.Env = append(o.env(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cargo %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
	return string(out)
}

func (o *oracle) mustCargo(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := o.cargo(dir, args...)
	if err != nil {
		t.Fatalf("cargo %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
	return out
}

// adapter is guget's Cargo adapter, reading the oracle's Cargo home.
func (o *oracle) adapter() *Adapter {
	return New(Options{Home: o.home, Env: func(k string) string {
		if k == "CARGO_HOME" {
			return o.home
		}
		return ""
	}})
}

// tree writes files under a new directory and adds an empty src/lib.rs to
// every package, so cargo accepts them.
func (o *oracle) tree(files map[string]string) string {
	o.t.Helper()
	dir := o.t.TempDir()
	for name, body := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			o.t.Fatal(err)
		}
		if filepath.Base(name) == "Cargo.toml" && strings.Contains(body, "[package]") {
			lib := filepath.Join(filepath.Dir(path), "src", "lib.rs")
			os.MkdirAll(filepath.Dir(lib), 0o755)
			os.WriteFile(lib, nil, 0o644)
		}
	}
	return dir
}

// copyTree copies dir to a new directory.
func copyTree(t *testing.T, dir string) string {
	t.Helper()
	out := t.TempDir()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		if d.IsDir() {
			if d.Name() == "target" {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(out, rel), 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(out, rel), data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// manifests reads every Cargo.toml under dir, by slash path.
func manifests(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "Cargo.toml" {
			rel, _ := filepath.Rel(dir, path)
			data, _ := os.ReadFile(path)
			out[filepath.ToSlash(rel)] = string(data)
		}
		return nil
	})
	return out
}

// loadAll loads every Cargo.toml under dir with a.
func loadAll(t *testing.T, a *Adapter, dir string) []ecosystem.Project {
	t.Helper()
	var files []string
	for rel := range manifests(t, dir) {
		files = append(files, filepath.Join(dir, filepath.FromSlash(rel)))
	}
	sort.Strings(files)
	projects, warnings := a.Load(dir, files)
	warnings = withoutLockNotes(warnings)
	if len(warnings) > 0 {
		t.Fatalf("load warnings: %q", warnings)
	}
	return projects
}

func projectAt(t *testing.T, projects []ecosystem.Project, manifest string) ecosystem.Project {
	t.Helper()
	for _, p := range projects {
		if p.Manifest == manifest {
			return p
		}
	}
	t.Fatalf("no project at %s", manifest)
	return ecosystem.Project{}
}

func apply(t *testing.T, changes []edit.Change) {
	t.Helper()
	for _, c := range changes {
		if err := os.WriteFile(c.Path, c.After, c.Mode); err != nil {
			t.Fatal(err)
		}
	}
}

// diffManifests reports how two trees' manifests differ.
func diffManifests(t *testing.T, want, got map[string]string) {
	t.Helper()
	for name, w := range want {
		if g := got[name]; g != w {
			t.Errorf("%s differs from cargo's\n--- cargo:\n%s\n--- guget:\n%s", name, w, g)
		}
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			t.Errorf("guget wrote %s, cargo did not", name)
		}
	}
}

// lockedVersion is the version of name that the Cargo.lock in dir pins.
func lockedVersion(t *testing.T, dir, name string) string {
	t.Helper()
	lock, err := readLock(filepath.Join(dir, "Cargo.lock"))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range lock.Package {
		if p.Name == name && p.Source != "" {
			return p.Version
		}
	}
	return ""
}

func cargoVersion(t *testing.T) string {
	out, _ := exec.Command("cargo", "--version").Output()
	return strings.TrimSpace(string(out))
}

var _ = context.Background
