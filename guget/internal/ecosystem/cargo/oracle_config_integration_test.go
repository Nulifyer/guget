//go:build integration

package cargo

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/updates"
)

// These tests compare how guget and cargo read Cargo's configuration, pick
// versions under rust-version, and get credentials, against registries
// served from httptest.

// TestOracleConfigFileChoice checks that guget reads the same configuration
// file as cargo when .cargo/config and .cargo/config.toml both exist, and
// follows include the same way.
func TestOracleConfigFileChoice(t *testing.T) {
	o := newOracle(t, "")
	plain := newRegistryOf(t, corpCrates)
	withExt := newRegistryOf(t, corpCrates)
	included := newRegistryOf(t, []fakeCrate{{name: "inc-lib", version: "1.0.0"}})
	dir := o.tree(map[string]string{
		"Cargo.toml":         pkgHeader + "\n[dependencies]\ncorp-lib = { version = \"2\", registry = \"corp\" }\ninc-lib = { version = \"1\", registry = \"inc\" }\n",
		".cargo/config":      "include = [\"inc.toml\"]\n[registries.corp]\nindex = \"sparse+" + plain.srv.URL + "/\"\n",
		".cargo/config.toml": "[registries.corp]\nindex = \"sparse+" + withExt.srv.URL + "/\"\n",
		".cargo/inc.toml":    "[registries.inc]\nindex = \"sparse+" + included.srv.URL + "/\"\n",
	})
	out := o.mustCargo(t, dir, "generate-lockfile")
	if !strings.Contains(out, "both `") {
		t.Errorf("cargo did not warn about both files:\n%s", out)
	}
	cargoUsed := plain.hits[indexPath("corp-lib")] > 0
	if cargoUsed == (withExt.hits[indexPath("corp-lib")] > 0) {
		t.Fatalf("cargo asked both registries, or neither: %v %v", plain.hits, withExt.hits)
	}
	if included.hits[indexPath("inc-lib")] == 0 {
		t.Fatal("cargo did not follow the include")
	}

	a := o.adapter()
	projects, warnings := a.Load(dir, []string{filepath.Join(dir, "Cargo.toml")})
	if !strings.Contains(strings.Join(warnings, "\n"), "both ") {
		t.Errorf("guget warnings = %q", warnings)
	}
	sources := map[string]string{}
	for _, d := range projects[0].Dependencies {
		sources[d.Name] = d.Source
	}
	if want := plain.srv.URL + "/"; cargoUsed && sources["corp-lib"] != want {
		t.Errorf("guget's corp source = %q, cargo used %q", sources["corp-lib"], want)
	}
	if want := included.srv.URL + "/"; sources["inc-lib"] != want {
		t.Errorf("guget's inc source = %q, want %q", sources["inc-lib"], want)
	}
}

// TestOracleRustVersion compares the version updates.Choose picks from
// guget's assessment with the one cargo locks for a new lockfile, run as
// guget's restore runs it. Resolver 3 (explicit, or from edition 2024)
// prefers versions whose rust-version fits the package's, and falls back
// when none does; resolver 2 ignores rust-version unless
// resolver.incompatible-rust-versions says otherwise. Guget weighs
// rust-version whatever the resolver, and its restore asks cargo to as
// well where nothing is configured (restoreEnv). Where cargo falls back,
// guget leaves the versions the requirement matches unmarked, so Choose
// offers the same newest match.
//
// u leaves the requirement (Info.UpdatePastSpec): its target is what cargo
// locks when the requirement does not limit it ("*"), the newest version
// whose rust-version fits, and never below what the requirement itself
// locks. Unless the configuration says "allow", that is also the version
// cargo add picks, which weighs rust-version under every resolver.
func TestOracleRustVersion(t *testing.T) {
	o := newOracle(t, "")
	o.addRegistry(t, "msrv", []fakeCrate{
		{name: "clap", version: "4.0.0", rustVersion: "1.60"},
		{name: "clap", version: "4.0.32", rustVersion: "1.60"},
		{name: "clap", version: "4.5.20", rustVersion: "1.74"},
		{name: "clap", version: "4.6.0", rustVersion: "1.90"},
		{name: "clap", version: "5.0.0", rustVersion: "1.80"},
		{name: "plain", version: "1.0.0"},
		{name: "plain", version: "1.1.0", rustVersion: "1.99"},
	})
	v3 := "resolver = \"3\""
	for _, tc := range []struct {
		name, edition, rust, req, resolver, config string
	}{
		{"fits", "2021", "1.62", "4.0", v3, ""},
		{"falls back", "2021", "1.62", "4.6", v3, ""},
		{"newer toolchain", "2021", "1.85", "4.0", v3, ""},
		{"no rust_version in the index fits", "2021", "1.70", "1", v3, ""},
		{"edition 2024", "2024", "1.85", "4.0", "", ""},
		{"edition 2021, weighed anyway", "2021", "1.62", "4.0", "", ""},
		{"resolver 2 falls back", "2021", "1.62", "4.6", "resolver = \"2\"", ""},
		{"fallback in config", "2021", "1.62", "4.0", "", "fallback"},
		{"allow in config", "2021", "1.62", "4.0", v3, "allow"},
		{"allow in config, resolver 2", "2021", "1.62", "4.0", "", "allow"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			crate := "clap"
			if tc.req == "1" {
				crate = "plain"
			}
			head := "[package]\nname = \"probe\"\nversion = \"0.1.0\"\nedition = \"" + tc.edition + "\"\nrust-version = \"" + tc.rust + "\"\n" + tc.resolver + "\n"
			manifest := head + "\n[dependencies]\n" + crate + " = { version = \"" + tc.req + "\", registry = \"msrv\" }\n"
			withConfig := func(files map[string]string) map[string]string {
				if tc.config != "" {
					files[".cargo/config.toml"] = "[resolver]\nincompatible-rust-versions = \"" + tc.config + "\"\n"
				}
				return files
			}

			fresh := o.tree(withConfig(map[string]string{"Cargo.toml": manifest}))
			a := o.adapter()
			projects := loadAll(t, a, fresh)
			env := a.restoreEnv(projects[0])
			got := ecosystem.AssessAll(context.Background(), a, projects)[0][0]
			if got.Err != "" {
				t.Fatalf("assess: %s", got.Err)
			}

			dir := o.tree(withConfig(map[string]string{"Cargo.toml": manifest}))
			o.mustCargoEnv(t, env, dir, "generate-lockfile")
			locked := lockedVersion(t, dir, crate)
			anyDir := o.tree(withConfig(map[string]string{"Cargo.toml": strings.Replace(manifest, "version = \""+tc.req+"\"", "version = \"*\"", 1)}))
			o.mustCargoEnv(t, env, anyDir, "generate-lockfile")
			unlimited := lockedVersion(t, anyDir, crate)

			if pick := chosen(tc.req, got).Candidate; pick != locked {
				t.Errorf("guget chose %q, cargo locked %s (env %q)", pick, locked, env)
			}
			want := unlimited
			if ecosystem.Newer(Versioning{}, locked, unlimited) {
				want = locked
			}
			u := updates.Choose(updates.Input{V: Versioning{}, Versions: got.Versions, Floors: []updates.Floor{{Spec: tc.req}}, PastSpec: a.Info().UpdatePastSpec}, updates.CompatibleStable)
			if u.Candidate != want {
				t.Errorf("u's target %q; cargo locks %s for \"*\" and %s for %q", u.Candidate, unlimited, locked, tc.req)
			}

			// cargo add, in the same package without the dependency and
			// without guget's environment, writes the requirement of the
			// version "*" locks under guget's: the newest whose
			// rust-version fits. Unless "allow" is set, that is u's target
			// when the requirement does not lock a newer one itself.
			addDir := o.tree(withConfig(map[string]string{"Cargo.toml": head}))
			o.mustCargo(t, addDir, "add", crate, "--registry", "msrv")
			added := addedRequirement(t, addDir, crate)
			if tc.config != "allow" && added != unlimited {
				t.Errorf("cargo add wrote %q, and %s locks for \"*\" with env %q", added, unlimited, env)
			}
			t.Logf("cargo locked %s %s, %s for \"*\", and cargo add wrote %q (env %q)", crate, locked, unlimited, added, env)
		})
	}
}

// addedRequirement is the version requirement of crate in the Cargo.toml in
// dir, as cargo add writes it: crate = { version = "...", ... }.
func addedRequirement(t *testing.T, dir, crate string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "Cargo.toml"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(crate) + ` = \{ version = "([^"]+)"`).FindSubmatch(data)
	if m == nil {
		t.Fatalf("cargo add wrote no requirement for %s:\n%s", crate, data)
	}
	return string(m[1])
}

// TestOracleRustVersionWorkspace compares guget's choice with cargo's lock
// in a resolver 3 workspace whose members declare different rust-versions,
// or none: cargo weighs every member's rust-version for every dependency.
func TestOracleRustVersionWorkspace(t *testing.T) {
	o := newOracle(t, "")
	o.addRegistry(t, "msrv", []fakeCrate{
		{name: "clap", version: "4.0.32", rustVersion: "1.60"},
		{name: "clap", version: "4.5.20", rustVersion: "1.74"},
		{name: "clap", version: "4.6.0", rustVersion: "1.90"},
		{name: "plain", version: "1.0.0", rustVersion: "1.60"},
		{name: "plain", version: "1.1.0", rustVersion: "1.74"},
	})
	dep := func(crate, req string) string {
		return "\n[dependencies]\n" + crate + " = { version = \"" + req + "\", registry = \"msrv\" }\n"
	}
	files := map[string]string{
		"Cargo.toml":      "[workspace]\nmembers = [\"old\", \"new\", \"bare\"]\nresolver = \"3\"\n",
		"old/Cargo.toml":  "[package]\nname = \"old\"\nversion = \"0.1.0\"\nedition = \"2021\"\nrust-version = \"1.62\"\n",
		"new/Cargo.toml":  "[package]\nname = \"new\"\nversion = \"0.1.0\"\nedition = \"2021\"\nrust-version = \"1.85\"\n" + dep("clap", "4"),
		"bare/Cargo.toml": "[package]\nname = \"bare\"\nversion = \"0.1.0\"\nedition = \"2021\"\n" + dep("plain", "1"),
	}
	dir := o.tree(files)
	o.mustCargo(t, dir, "generate-lockfile")
	locked := map[string]string{"clap": lockedVersion(t, dir, "clap"), "plain": lockedVersion(t, dir, "plain")}

	a := o.adapter()
	projects := loadAll(t, a, o.tree(files))
	got := ecosystem.AssessAll(context.Background(), a, projects)
	seen := 0
	for i, p := range projects {
		for j, d := range p.Dependencies {
			seen++
			if got[i][j].Err != "" {
				t.Fatalf("assess %s: %s", d.Name, got[i][j].Err)
			}
			if pick := chosen(d.EffectiveSpec, got[i][j]).Candidate; pick != locked[d.Name] {
				t.Errorf("%s in %s: guget chose %q, cargo locked %s", d.Name, p.Name, pick, locked[d.Name])
			}
		}
	}
	if seen != 2 {
		t.Errorf("checked %d dependencies, want 2", seen)
	}
	t.Logf("cargo locked %v", locked)
}

// authRegistry serves reg's files, with config.json saying auth-required,
// and refuses index files without token.
type authRegistry struct {
	srv   *httptest.Server
	mu    sync.Mutex
	seen  map[string]string // path -> Authorization
	token string
}

func newAuthRegistry(t *testing.T, crates []fakeCrate) *authRegistry {
	t.Helper()
	reg := newRegistryOf(t, crates)
	r := &authRegistry{seen: map[string]string{}}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		path := strings.TrimPrefix(req.URL.Path, "/")
		auth := req.Header.Get("Authorization")
		r.mu.Lock()
		r.seen[path] = auth
		token := r.token
		r.mu.Unlock()
		if path == "config.json" {
			w.Write([]byte(`{"dl":"` + reg.srv.URL + `/dl/{crate}/{version}/download","auth-required":true}`))
			return
		}
		if auth == "" || (token != "" && auth != token) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		body, ok := reg.files[path]
		if !ok {
			http.NotFound(w, req)
			return
		}
		w.Write(body)
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *authRegistry) auth(path string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.seen[path]
}

// TestOracleTokenFromStdout checks that guget runs cargo:token-from-stdout
// as cargo does, with the same environment, and sends the same header.
func TestOracleTokenFromStdout(t *testing.T) {
	exe := testBinary(t)
	if strings.ContainsAny(exe, " \t") {
		t.Skip("the test binary's path has spaces")
	}
	o := newOracle(t, "")
	reg := newAuthRegistry(t, corpCrates)
	cfg := "\n[registries.corp]\nindex = \"sparse+" + reg.srv.URL + "/\"\ncredential-provider = " +
		tomlArray("cargo:token-from-stdout", exe, "--guget-fake-token", "env") + "\n"
	appendConfig(t, o, cfg)
	manifest := pkgHeader + "\n[dependencies]\ncorp-lib = { version = \"2\", registry = \"corp\" }\n"
	dir := o.tree(map[string]string{"Cargo.toml": manifest})
	o.mustCargo(t, dir, "generate-lockfile")
	cargoAuth := reg.auth(indexPath("corp-lib"))
	if cargoAuth == "" {
		t.Fatal("cargo sent no token")
	}
	reg.mu.Lock()
	reg.seen = map[string]string{}
	reg.token = cargoAuth
	reg.mu.Unlock()

	fresh := o.tree(map[string]string{"Cargo.toml": manifest})
	a := o.adapter()
	projects := loadAll(t, a, fresh)
	got := ecosystem.AssessAll(context.Background(), a, projects)[0][0]
	if got.Err != "" || chosen(projects[0].Dependencies[0].EffectiveSpec, got).Candidate != "2.1.0" {
		t.Errorf("assessment = %+v", got)
	}
	if gugetAuth := reg.auth(indexPath("corp-lib")); gugetAuth != cargoAuth {
		t.Errorf("guget sent %q, cargo sent %q", gugetAuth, cargoAuth)
	}
}

// TestOracleCredentialPlugin checks guget's credential protocol request
// against cargo's, for the same provider program.
func TestOracleCredentialPlugin(t *testing.T) {
	exe := testBinary(t)
	o := newOracle(t, "")
	reg := newAuthRegistry(t, corpCrates)
	logDir := t.TempDir()
	cargoLog, gugetLog := filepath.Join(logDir, "cargo.log"), filepath.Join(logDir, "guget.log")
	write := func(log string) {
		cfg := "\n[registries.corp]\nindex = \"sparse+" + reg.srv.URL + "/\"\n\n[registry]\nglobal-credential-providers = [\"cargo:token\", \"vault\"]\n\n[credential-alias]\nvault = " +
			tomlArray(exe, "ok", log) + "\n"
		appendConfig(t, o, cfg)
	}
	write(cargoLog)
	manifest := pkgHeader + "\n[dependencies]\ncorp-lib = { version = \"2\", registry = \"corp\" }\n"
	dir := o.tree(map[string]string{"Cargo.toml": manifest})
	o.mustCargo(t, dir, "generate-lockfile")
	cargoAuth := reg.auth(indexPath("corp-lib"))

	resetConfig(t, o)
	write(gugetLog)
	fresh := o.tree(map[string]string{"Cargo.toml": manifest})
	a := o.adapter()
	projects := loadAll(t, a, fresh)
	if got := ecosystem.AssessAll(context.Background(), a, projects)[0][0]; got.Err != "" {
		t.Fatalf("assessment = %+v", got)
	}
	if gugetAuth := reg.auth(indexPath("corp-lib")); gugetAuth != cargoAuth {
		t.Errorf("guget sent %q, cargo sent %q", gugetAuth, cargoAuth)
	}
	cargoReq, gugetReq := firstRequest(t, cargoLog), firstRequest(t, gugetLog)
	if cargoReq["kind"] != "get" || cargoReq["operation"] != "read" {
		t.Fatalf("cargo's request = %v", cargoReq)
	}
	t.Logf("cargo's request: %v", cargoReq)
	// The args name each run's own log file.
	delete(cargoReq, "args")
	delete(gugetReq, "args")
	if !reflect.DeepEqual(cargoReq, gugetReq) {
		t.Errorf("guget's request %v, cargo's %v", gugetReq, cargoReq)
	}
}

// TestOracleAuthRequiresProvider checks that guget, like cargo, refuses to
// send a token to a registry that requires one when no credential provider
// is configured, though the token is set.
func TestOracleAuthRequiresProvider(t *testing.T) {
	o := newOracle(t, "")
	reg := newAuthRegistry(t, corpCrates)
	appendConfig(t, o, "\n[registries.corp]\nindex = \"sparse+"+reg.srv.URL+"/\"\n")
	manifest := pkgHeader + "\n[dependencies]\ncorp-lib = { version = \"2\", registry = \"corp\" }\n"
	dir := o.tree(map[string]string{"Cargo.toml": manifest})
	cmd := exec.Command("cargo", "generate-lockfile")
	cmd.Dir = dir
	cmd.Env = append(o.env(), "CARGO_REGISTRIES_CORP_TOKEN=Bearer s3cret")
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "credential-provider") {
		t.Fatalf("cargo: %v\n%s", err, out)
	}

	a := New(Options{Home: o.home, Env: func(k string) string {
		return map[string]string{"CARGO_HOME": o.home, "CARGO_REGISTRIES_CORP_TOKEN": "Bearer s3cret"}[k]
	}})
	projects := loadAll(t, a, o.tree(map[string]string{"Cargo.toml": manifest}))
	got := ecosystem.AssessAll(context.Background(), a, projects)[0][0]
	if !strings.Contains(got.Err, "credential provider") {
		t.Errorf("assessment = %+v", got)
	}
	if auth := reg.auth(indexPath("corp-lib")); auth != "" {
		t.Errorf("guget sent %q", auth)
	}
}

func firstRequest(t *testing.T, log string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	line, _, _ := strings.Cut(string(data), "\n")
	var req map[string]any
	if err := json.Unmarshal([]byte(line), &req); err != nil {
		t.Fatalf("%s: %v", line, err)
	}
	return req
}

var baseConfigs sync.Map // oracle home -> its first config.toml

func appendConfig(t *testing.T, o *oracle, text string) {
	t.Helper()
	path := filepath.Join(o.home, "config.toml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	baseConfigs.LoadOrStore(o.home, data)
	if err := os.WriteFile(path, append(data, text...), 0o644); err != nil {
		t.Fatal(err)
	}
}

func resetConfig(t *testing.T, o *oracle) {
	t.Helper()
	if data, ok := baseConfigs.Load(o.home); ok {
		if err := os.WriteFile(filepath.Join(o.home, "config.toml"), data.([]byte), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
