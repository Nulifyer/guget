package cargo

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
	"github.com/nulifyer/guget/internal/updates"
)

// withoutLockNotes drops the warning Load gives a project without
// Cargo.lock, for tests about something else.
func withoutLockNotes(warnings []string) []string {
	var out []string
	for _, w := range warnings {
		if !strings.Contains(w, "has no Cargo.lock") {
			out = append(out, w)
		}
	}
	return out
}

func TestConfigPrefersFileWithoutExtension(t *testing.T) {
	root := writeTree(t, map[string]string{
		"Cargo.toml":         pkg + "[dependencies]\nlib = { version = \"1\", registry = \"corp\" }\n",
		".cargo/config":      "[registries.corp]\nindex = \"sparse+https://plain.example/\"\n",
		".cargo/config.toml": "[registries.corp]\nindex = \"sparse+https://toml.example/\"\n",
	})
	a := newTestAdapter(t, Options{})
	projects, warnings := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
	if got := projects[0].Dependencies[0].Source; got != "https://plain.example/" {
		t.Errorf("source = %q; Cargo reads .cargo/config when both exist", got)
	}
	plain := filepath.Join(root, ".cargo", "config")
	if !slices.ContainsFunc(warnings, func(w string) bool { return strings.Contains(w, "both "+plain) }) {
		t.Errorf("warnings = %q, want Cargo's warning that both files exist", warnings)
	}
}

func TestConfigOldNameAlone(t *testing.T) {
	root := writeTree(t, map[string]string{
		"Cargo.toml":    pkg + "[dependencies]\nlib = { version = \"1\", registry = \"corp\" }\n",
		".cargo/config": "[registries.corp]\nindex = \"sparse+https://plain.example/\"\n",
		"Cargo.lock":    "version = 4\n",
	})
	a := newTestAdapter(t, Options{})
	projects, warnings := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
	if got := projects[0].Dependencies[0].Source; got != "https://plain.example/" {
		t.Errorf("source = %q", got)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "deprecated in favor of config.toml") {
		t.Errorf("warnings = %q", warnings)
	}
}

func TestConfigSymlinkedOldNameIsQuiet(t *testing.T) {
	root := writeTree(t, map[string]string{
		"Cargo.toml":         pkg + "[dependencies]\nlib = { version = \"1\", registry = \"corp\" }\n",
		".cargo/config.toml": "[registries.corp]\nindex = \"sparse+https://toml.example/\"\n",
		"Cargo.lock":         "version = 4\n",
	})
	if err := os.Symlink("config.toml", filepath.Join(root, ".cargo", "config")); err != nil {
		t.Skip("cannot create a symlink here:", err)
	}
	a := newTestAdapter(t, Options{})
	_, warnings := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
	if len(warnings) != 0 {
		t.Errorf("warnings = %q; Cargo does not warn when config is a link to config.toml", warnings)
	}
}

func TestConfigInclude(t *testing.T) {
	home := t.TempDir()
	root := writeTree(t, map[string]string{
		"Cargo.toml": pkg + "[dependencies]\na = { version = \"1\", registry = \"a\" }\nb = { version = \"1\", registry = \"b\" }\nc = { version = \"1\", registry = \"c\" }\n",
		".cargo/config.toml": `include = ["shared.toml", { path = "../conf/more.toml" }, { path = "absent.toml", optional = true }]
[registries.a]
index = "sparse+https://own.example/"
`,
		".cargo/shared.toml": "[registries.a]\nindex = \"sparse+https://shared.example/\"\n[registries.b]\nindex = \"sparse+https://b.example/\"\n",
		"conf/more.toml":     "[registries.c]\nindex = \"sparse+https://c.example/\"\n[registries.b]\nindex = \"sparse+https://b2.example/\"\n",
		"Cargo.lock":         "version = 4\n",
	})
	a := newTestAdapter(t, Options{Home: home})
	projects, warnings := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
	if len(warnings) != 0 {
		t.Errorf("warnings = %q", warnings)
	}
	want := []string{"https://own.example/", "https://b2.example/", "https://c.example/"}
	for i, dep := range projects[0].Dependencies {
		if dep.Source != want[i] {
			t.Errorf("%s source = %q, want %q", dep.Name, dep.Source, want[i])
		}
	}
	for _, f := range []string{".cargo/shared.toml", "conf/more.toml"} {
		if !slices.Contains(projects[0].Inputs, filepath.Join(root, filepath.FromSlash(f))) {
			t.Errorf("inputs leave out the included %s", f)
		}
	}
}

func TestConfigIncludeProblems(t *testing.T) {
	root := writeTree(t, map[string]string{
		"Cargo.toml":         pkg + "[dependencies]\nlib = \"1\"\n",
		".cargo/config.toml": "include = [\"missing.toml\", \"loop.toml\"]\n",
		".cargo/loop.toml":   "include = [\"loop.toml\"]\n",
		"Cargo.lock":         "version = 4\n",
	})
	a := newTestAdapter(t, Options{})
	projects, warnings := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
	joined := strings.Join(warnings, "\n")
	if !strings.Contains(joined, "missing.toml, which does not exist") || !strings.Contains(joined, "includes itself") {
		t.Errorf("warnings = %q", warnings)
	}
	if !slices.Contains(projects[0].Inputs, filepath.Join(root, ".cargo", "missing.toml")) {
		t.Error("a missing include is not watched")
	}

	bad := writeTree(t, map[string]string{
		"Cargo.toml":         pkg,
		".cargo/config.toml": "include = \"one.toml\"\n",
	})
	_, warnings = a.Load(bad, []string{filepath.Join(bad, "Cargo.toml")})
	if len(warnings) != 1 || !strings.Contains(warnings[0], "must be an array") {
		t.Errorf("warnings = %q", warnings)
	}
}

// writeCert writes srv's certificate as a PEM file.
func writeCert(t *testing.T, srv *httptest.Server, path string) {
	t.Helper()
	data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestHTTPCAInfo(t *testing.T) {
	index := &fakeIndex{t: t, files: map[string]string{indexPath("serde"): indexLines("serde", "1.0.0", "1.0.5")}, hits: map[string]int{}, auth: map[string]string{}}
	srv := httptest.NewTLSServer(index)
	t.Cleanup(srv.Close)
	manifest := pkg + "[dependencies]\nserde = \"1\"\n"

	for _, tc := range []struct {
		name   string
		files  map[string]string
		env    map[string]string
		wanted string
	}{
		{"config file, relative to the project", map[string]string{".cargo/config.toml": "[http]\ncainfo = \"certs/ca.pem\"\n"}, nil, "1.0.5"},
		{"environment", nil, map[string]string{"CARGO_HTTP_CAINFO": "certs/ca.pem"}, "1.0.5"},
		{"no cainfo: the system's roots do not trust the server", nil, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{"Cargo.toml": manifest}
			for k, v := range tc.files {
				files[k] = v
			}
			root := writeTree(t, files)
			writeCert(t, srv, filepath.Join(root, "certs", "ca.pem"))
			a := newTestAdapter(t, Options{Index: srv.URL, Env: func(k string) string { return tc.env[k] }, OSV: osv.New(osv.Options{API: fakeOSV(t, nil, false).URL})})
			projects, _ := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
			got := ecosystem.AssessAll(context.Background(), a, projects)[0][0]
			if wantedFor(projects[0].Dependencies[0].EffectiveSpec, got) != tc.wanted {
				t.Errorf("assessment = %+v", got)
			}
			if tc.wanted == "" && !strings.Contains(got.Err, "certificate") {
				t.Errorf("error = %q", got.Err)
			}
		})
	}

	root := writeTree(t, map[string]string{"Cargo.toml": manifest, ".cargo/config.toml": "[http]\ncainfo = \"nowhere.pem\"\n"})
	a := newTestAdapter(t, Options{Index: srv.URL, OSV: osv.New(osv.Options{API: fakeOSV(t, nil, false).URL})})
	projects, warnings := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
	if !slices.ContainsFunc(warnings, func(w string) bool { return strings.Contains(w, "couldn't read http.cainfo") }) {
		t.Errorf("warnings = %q", warnings)
	}
	if got := ecosystem.AssessAll(context.Background(), a, projects)[0][0]; !strings.Contains(got.Err, "http.cainfo") {
		t.Errorf("assessment with an unreadable cainfo = %+v", got)
	}
}

func TestHTTPProxy(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.String())
		mu.Unlock()
		if r.URL.Host != "index.invalid" {
			http.Error(w, "not proxied", http.StatusBadGateway)
			return
		}
		if r.URL.Path == "/"+indexPath("serde") {
			w.Write([]byte(indexLines("serde", "1.0.0", "1.0.9")))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(proxy.Close)
	hostPort := strings.TrimPrefix(proxy.URL, "http://")
	manifest := pkg + "[dependencies]\nserde = \"1\"\n"
	for _, tc := range []struct {
		name  string
		files map[string]string
		env   map[string]string
	}{
		{"config file, host:port", map[string]string{".cargo/config.toml": "[http]\nproxy = \"" + hostPort + "\"\n"}, nil},
		{"environment overrides the file", map[string]string{".cargo/config.toml": "[http]\nproxy = \"127.0.0.1:1\"\n"}, map[string]string{"CARGO_HTTP_PROXY": proxy.URL}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{"Cargo.toml": manifest}
			for k, v := range tc.files {
				files[k] = v
			}
			root := writeTree(t, files)
			a := newTestAdapter(t, Options{Index: "http://index.invalid/", Env: func(k string) string { return tc.env[k] }, OSV: osv.New(osv.Options{API: fakeOSV(t, nil, false).URL})})
			projects, _ := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
			if got := ecosystem.AssessAll(context.Background(), a, projects)[0][0]; wantedFor(projects[0].Dependencies[0].EffectiveSpec, got) != "1.0.9" {
				t.Errorf("assessment = %+v", got)
			}
		})
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) == 0 {
		t.Error("the proxy saw no request")
	}
}

func TestMissingLockfileWarning(t *testing.T) {
	a := newTestAdapter(t, Options{})
	root := writeTree(t, map[string]string{
		"Cargo.toml":        "[workspace]\nmembers = [\"a\", \"b\"]\n",
		"a/Cargo.toml":      "[package]\nname = \"a\"\n[dependencies]\nserde = \"1\"\n",
		"b/Cargo.toml":      "[package]\nname = \"b\"\n[dependencies]\nlog = \"0.4\"\n",
		"locked/Cargo.toml": "[package]\nname = \"locked\"\n[dependencies]\nlog = \"0.4\"\n",
		"locked/Cargo.lock": "version = 4\n",
		"nodeps/Cargo.toml": "[package]\nname = \"nodeps\"\n",
		"lonely/Cargo.toml": "[package]\nname = \"lonely\"\n[dependencies]\nlog = \"0.4\"\n",
	})
	var files []string
	for _, f := range []string{"Cargo.toml", "locked/Cargo.toml", "nodeps/Cargo.toml", "lonely/Cargo.toml"} {
		files = append(files, filepath.Join(root, filepath.FromSlash(f)))
	}
	projects, warnings := a.Load(root, files)
	if len(projects) != 6 {
		t.Fatalf("%d projects", len(projects))
	}
	want := []string{root, filepath.Join(root, "lonely")}
	if len(warnings) != len(want) {
		t.Fatalf("warnings = %q", warnings)
	}
	for i, dir := range want {
		if !strings.HasPrefix(warnings[i], dir+" has no Cargo.lock") || !strings.Contains(warnings[i], "vulnerabilities are not checked") {
			t.Errorf("warning %d = %q", i, warnings[i])
		}
	}
	if _, err := os.Stat(filepath.Join(root, "Cargo.lock")); err == nil {
		t.Error("Load created a lockfile")
	}
}

func TestRustVersionCompatible(t *testing.T) {
	// The cases of cargo-util-schemas 0.15.0's is_compatible_with_rustc.
	cases := []struct {
		need, rust string
		want       bool
	}{
		{"1", "1.70.0", true}, {"1.30", "1.70.0", true}, {"1.30.10", "1.70.0", true},
		{"1.70", "1.70.0", true}, {"1.70.0", "1.70.0", true}, {"1.70.1", "1.70.0", false},
		{"1.71", "1.70.0", false}, {"2", "1.70.0", false}, {"1.70", "1.70", true},
	}
	for _, c := range cases {
		need, ok1 := parseRustVersion(c.need)
		rust, ok2 := parseRustVersion(c.rust)
		if !ok1 || !ok2 {
			t.Fatalf("couldn't parse %q or %q", c.need, c.rust)
		}
		if got := need.compatibleWith(rust); got != c.want {
			t.Errorf("%s compatible with %s = %v", c.need, c.rust, got)
		}
	}
	for _, bad := range []string{"", "1.x", "1.2.3.4", "-1"} {
		if _, ok := parseRustVersion(bad); ok {
			t.Errorf("parsed %q", bad)
		}
	}
}

// msrvIndex lists versions with the rust_version each needs; an empty one
// states none.
func msrvIndex(name string, versions ...[2]string) string {
	var b strings.Builder
	for _, v := range versions {
		b.WriteString(`{"name":"` + name + `","vers":"` + v[0] + `","deps":[],"cksum":"00","yanked":false`)
		if v[1] != "" {
			b.WriteString(`,"rust_version":"` + v[1] + `"`)
		}
		b.WriteString("}\n")
	}
	return b.String()
}

func TestAssessRustVersionFromWorkspace(t *testing.T) {
	_, srv := newFakeIndex(t, map[string]string{"clap": msrvIndex("clap", [2]string{"4.0.32", "1.60"}, [2]string{"4.5.20", "1.74"})})
	files := map[string]string{
		// Resolver 3 from the virtual root's resolver key.
		"Cargo.toml":     "[workspace]\nmembers = [\"app\"]\nresolver = \"3\"\n[workspace.package]\nrust-version = \"1.70\"\n[workspace.dependencies]\nclap = \"4.0\"\n",
		"app/Cargo.toml": "[package]\nname = \"app\"\nrust-version.workspace = true\n[dependencies]\nclap.workspace = true\n",
		// Resolver 3 from edition 2024; 4.5.20 fits.
		"solo/Cargo.toml": "[package]\nname = \"solo\"\nedition = \"2024\"\nrust-version = \"1.80\"\n[dependencies]\nclap = \"4.0\"\n",
		// Resolver 3, but the configuration turns the preference off.
		"allow/Cargo.toml":         "[package]\nname = \"allow\"\nedition = \"2024\"\nrust-version = \"1.62\"\n[dependencies]\nclap = \"4.0\"\n",
		"allow/.cargo/config.toml": "[resolver]\nincompatible-rust-versions = \"allow\"\n",
		// Edition 2021 means resolver 2, which ignores rust-version; Guget
		// weighs it anyway, and asks Cargo to in a restore...
		"v2/Cargo.toml": "[package]\nname = \"v2\"\nedition = \"2021\"\nrust-version = \"1.62\"\n[dependencies]\nclap = \"4.0\"\n",
		// ...unless the configuration already turns it on.
		"fallback/Cargo.toml":         "[package]\nname = \"fallback\"\nedition = \"2021\"\nrust-version = \"1.62\"\n[dependencies]\nclap = \"4.0\"\n",
		"fallback/.cargo/config.toml": "[resolver]\nincompatible-rust-versions = \"fallback\"\n",
		// An edition inherited from the workspace counts.
		"inherit/Cargo.toml": "[workspace]\n[workspace.package]\nedition = \"2024\"\n[package]\nname = \"inherit\"\nedition.workspace = true\nrust-version = \"1.62\"\n[dependencies]\nclap = \"4.0\"\n",
	}
	a := newTestAdapter(t, Options{Index: srv.URL, OSV: osv.New(osv.Options{API: fakeOSV(t, nil, false).URL})})
	_, projects := loadTree(t, a, files)
	got := ecosystem.AssessAll(context.Background(), a, projects)
	want := map[string]string{"allow": "4.5.20", "app": "4.0.32", "solo": "4.5.20", "v2": "4.0.32", "fallback": "4.0.32", "inherit": "4.0.32"}
	seen := 0
	for i, p := range projects {
		if w, ok := want[p.Name]; ok {
			seen++
			if wantedFor("4.0", got[i][0]) != w || latestFor(got[i][0]) != "4.5.20" {
				t.Errorf("%s: %+v, want wanted %s", p.Name, got[i][0], w)
			}
		}
	}
	if seen != len(want) {
		t.Errorf("checked %d projects, want %d", seen, len(want))
	}

	// Platforms is the project's own rust-version, inherited or not. Compat
	// marks the versions that need a newer Rust, and those that state one
	// that fits, unless the configuration says "allow".
	type view struct{ platforms, compat string }
	wantCompat := map[string]view{
		"app":      {"1.70", "4.5.20:incompatible 4.0.32:compatible"},
		"solo":     {"1.80", "4.5.20:compatible 4.0.32:compatible"},
		"allow":    {"1.62", "4.5.20:unknown 4.0.32:unknown"},
		"v2":       {"1.62", "4.5.20:incompatible 4.0.32:compatible"},
		"fallback": {"1.62", "4.5.20:incompatible 4.0.32:compatible"},
		"inherit":  {"1.62", "4.5.20:incompatible 4.0.32:compatible"},
	}
	for i, p := range projects {
		w, ok := wantCompat[p.Name]
		if !ok {
			if len(p.Platforms) != 0 {
				t.Errorf("%s (%s) declares no rust-version, Platforms = %q", p.Name, p.Manifest, p.Platforms)
			}
			continue
		}
		var compat []string
		for _, v := range got[i][0].Versions {
			compat = append(compat, v.Version+":"+v.Compat.String())
		}
		if g := (view{strings.Join(p.Platforms, " "), strings.Join(compat, " ")}); g != w {
			t.Errorf("%s: got %+v, want %+v", p.Name, g, w)
		}
		if v := got[i][0].Versions[0]; v.Compat == ecosystem.Incompatible && v.Reason != "4.5.20 needs Rust 1.74, but this workspace's rust-version is "+w.platforms+"." {
			t.Errorf("%s: reason %q", p.Name, v.Reason)
		}
		// Only v2's resolver ignores rust-version with nothing configured:
		// its restore asks Cargo to weigh it.
		wantEnv := ""
		if p.Name == "v2" {
			wantEnv = fallbackEnv
		}
		if env := strings.Join(a.restoreEnv(p), " "); env != wantEnv {
			t.Errorf("%s: restore env %q, want %q", p.Name, env, wantEnv)
		}
		// The variable changes which versions Cargo locks, so the restore
		// shows it with each command instead of hiding it in Env.
		steps := a.Restore(ecosystem.RestoreRequest{Projects: projects, Requested: []int{i}, Install: true})
		if len(steps) != 1 || len(steps[0].Commands) == 0 {
			t.Fatalf("%s: restore steps %+v", p.Name, steps)
		}
		for _, c := range steps[0].Commands {
			if shown := strings.Join(c.ShownEnv, " "); shown != wantEnv || len(c.Env) != 0 {
				t.Errorf("%s: %v runs with ShownEnv %q and Env %q, want ShownEnv %q alone", p.Name, c.Argv, shown, c.Env, wantEnv)
			}
		}
	}
}

func TestAssessYankMessage(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/crates/oops" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(`{"crate":{"name":"oops"},"versions":[{"num":"1.0.1","yanked":true,"yank_message":"breaks on Windows "},{"num":"1.0.0","yanked":false}]}`))
	}))
	t.Cleanup(api.Close)
	_, idx := newFakeIndex(t, map[string]string{"oops": indexLines("oops", "1.0.0", "1.0.1!")})
	a := newTestAdapter(t, Options{Index: idx.URL + "/", API: api.URL + "/", OSV: osv.New(osv.Options{API: fakeOSV(t, nil, false).URL})})
	_, projects := loadTree(t, a, map[string]string{
		"Cargo.toml": pkg + "[dependencies]\noops = \"1\"\n",
		"Cargo.lock": "version = 4\n\n[[package]]\nname = \"oops\"\nversion = \"1.0.1\"\nsource = \"registry+https://github.com/rust-lang/crates.io-index\"\n",
	})
	got := ecosystem.AssessAll(context.Background(), a, projects)[0][0]
	if got.Deprecated != "version 1.0.1 is yanked" {
		t.Errorf("before the crate document is fetched: %q", got.Deprecated)
	}
	// The yanked version stays listed, Unlisted, so the list shows what
	// the lockfile holds.
	if v := got.Versions; len(v) != 2 || v[0].Version != "1.0.1" || !v[0].Unlisted || v[0].Deprecated != "yanked" || v[1].Version != "1.0.0" || v[1].Unlisted {
		t.Errorf("Versions = %+v", v)
	}
	if _, err := a.Package(context.Background(), projects[0], "oops"); err != nil {
		t.Fatal(err)
	}
	if got := ecosystem.AssessAll(context.Background(), a, projects)[0][0]; got.Deprecated != "version 1.0.1 is yanked: breaks on Windows" {
		t.Errorf("after: %q", got.Deprecated)
	}
}

func TestKeyringProviderNotRead(t *testing.T) {
	keyring := keyringProvider()
	if keyring == "" {
		t.Skip("Cargo has no keyring provider on " + runtime.GOOS)
	}
	index, srv := newFakeIndex(t, map[string]string{"corp-lib": indexLines("corp-lib", "1.0.0")})
	index.files["config.json"] = `{"dl":"x","auth-required":true}`
	a := newTestAdapter(t, Options{OSV: osv.New(osv.Options{API: fakeOSV(t, nil, false).URL})})
	root := writeTree(t, map[string]string{
		"Cargo.toml":         pkg + "[dependencies]\ncorp-lib = { version = \"1\", registry = \"corp\" }\n",
		"Cargo.lock":         "version = 4\n",
		".cargo/config.toml": "[registry]\nglobal-credential-providers = [\"cargo:token\", \"" + keyring + "\"]\n[registries.corp]\nindex = \"sparse+" + srv.URL + "/\"\n",
	})
	projects, warnings := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
	if len(warnings) != 1 || !strings.Contains(warnings[0], "guget does not read tokens from "+keyring) {
		t.Errorf("warnings = %q", warnings)
	}
	got := ecosystem.AssessAll(context.Background(), a, projects)[0][0]
	if !strings.Contains(got.Err, "requires authentication") || !strings.Contains(got.Err, "guget does not read "+keyring) {
		t.Errorf("assessment = %+v", got)
	}
	if index.hits[indexPath("corp-lib")] != 0 {
		t.Error("guget asked the index without the credential it requires")
	}
}

// TestAssessRustVersionFallback checks the two ways Cargo's resolver 3
// weighs rust-version that a per-package filter misses: it judges every
// dependency in the workspace against every member's rust-version, even a
// member that declares none, and when no version the requirement allows
// fits, it falls back to the newest of them instead of failing.
func TestAssessRustVersionFallback(t *testing.T) {
	_, srv := newFakeIndex(t, map[string]string{"clap": msrvIndex("clap",
		[2]string{"4.0.32", "1.60"}, [2]string{"4.5.20", "1.74"}, [2]string{"4.6.0", "1.90"}, [2]string{"5.0.0", "1.80"})})
	files := map[string]string{
		"Cargo.toml":      "[workspace]\nmembers = [\"old\", \"new\", \"bare\"]\nresolver = \"3\"\n",
		"old/Cargo.toml":  "[package]\nname = \"old\"\nrust-version = \"1.62\"\n[dependencies]\nclap = \"4.6\"\n",
		"new/Cargo.toml":  "[package]\nname = \"new\"\nrust-version = \"1.85\"\n[dependencies]\nclap = \"4.0\"\n",
		"bare/Cargo.toml": "[package]\nname = \"bare\"\n[dependencies]\nclap = \"4.0\"\n",
	}
	a := newTestAdapter(t, Options{Index: srv.URL, OSV: osv.New(osv.Options{API: fakeOSV(t, nil, false).URL})})
	_, projects := loadTree(t, a, files)
	got := ecosystem.AssessAll(context.Background(), a, projects)
	// old's 4.6 fits nothing at 1.62, so Cargo locks 4.6.0 anyway; 5.0.0,
	// outside the requirement, still needs a newer Rust. new and bare
	// follow old's 1.62 too.
	want := map[string]struct{ candidate, compat string }{
		"old":  {"4.6.0", "5.0.0:incompatible 4.6.0:unknown 4.5.20:incompatible 4.0.32:compatible"},
		"new":  {"4.0.32", "5.0.0:incompatible 4.6.0:incompatible 4.5.20:incompatible 4.0.32:compatible"},
		"bare": {"4.0.32", "5.0.0:incompatible 4.6.0:incompatible 4.5.20:incompatible 4.0.32:compatible"},
	}
	seen := 0
	for i, p := range projects {
		w, ok := want[p.Name]
		if !ok {
			continue
		}
		seen++
		r := got[i][0]
		offer := updates.Choose(updates.Input{V: Versioning{}, Versions: r.Versions,
			Floors: []updates.Floor{{Spec: p.Dependencies[0].EffectiveSpec}}, Recommended: r.Recommended}, updates.CompatibleStable)
		var compat []string
		for _, v := range r.Versions {
			compat = append(compat, v.Version+":"+v.Compat.String())
		}
		if offer.Candidate != w.candidate || strings.Join(compat, " ") != w.compat {
			t.Errorf("%s: candidate %q, compat %s; want %q, %s", p.Name, offer.Candidate, strings.Join(compat, " "), w.candidate, w.compat)
		}
	}
	if seen != len(want) {
		t.Errorf("checked %d projects, want %d", seen, len(want))
	}
}

// TestPackageRustVersion checks that a version to add is judged against
// the workspace's rust-version, and, unlike an update inside a
// requirement, never falls back to one that does not fit: cargo add
// refuses.
func TestPackageRustVersion(t *testing.T) {
	_, srv := newFakeIndex(t, map[string]string{
		"clap": msrvIndex("clap", [2]string{"4.0.32", "1.60"}, [2]string{"4.5.20", "1.74"}),
		"new":  msrvIndex("new", [2]string{"1.0.0", "1.74"}),
	})
	a := newTestAdapter(t, Options{Index: srv.URL, OSV: osv.New(osv.Options{API: fakeOSV(t, nil, false).URL})})
	_, projects := loadTree(t, a, map[string]string{"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\nrust-version = \"1.70\"\n[dependencies]\n"})
	for _, tt := range []struct{ name, want string }{{"clap", "4.5.20:incompatible 4.0.32:compatible"}, {"new", "1.0.0:incompatible"}} {
		info, err := a.Package(context.Background(), projects[0], tt.name)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, pv := range info.Versions {
			got = append(got, pv.Version+":"+pv.Compat.String())
		}
		if strings.Join(got, " ") != tt.want {
			t.Errorf("%s: %s, want %s", tt.name, strings.Join(got, " "), tt.want)
		}
	}
}
