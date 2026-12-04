package cargo

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// fakeAPI is a registry web API: search, and crates.io's crate document.
type fakeAPI struct {
	mu       sync.Mutex
	requests []string
	auth     []string
}

func newFakeAPI(t *testing.T) (*fakeAPI, *httptest.Server) {
	f := &fakeAPI{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.requests = append(f.requests, r.URL.RequestURI())
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		f.mu.Unlock()
		switch {
		case r.URL.Path == "/api/v1/crates":
			q := r.URL.Query().Get("q")
			w.Write([]byte(`{"crates":[
				{"name":"` + q + `","description":"exact ` + q + `","max_version":"2.0.0-rc.1","max_stable_version":"1.5.0","downloads":900},
				{"name":"` + q + `-extra","description":"more","max_version":"0.3.0","max_stable_version":null,"downloads":10},
				{"name":"` + q + `-pre","max_version":"0.1.0-alpha","downloads":1}],"meta":{"total":3}}`))
		case r.URL.Path == "/api/v1/crates/serde":
			w.Write([]byte(`{"crate":{"name":"serde","description":" A serialization framework\n","repository":"https://github.com/serde-rs/serde","homepage":"https://serde.rs"},
				"versions":[{"num":"1.0.201","license":"MIT","created_at":"2024-05-01T00:00:00Z","yanked":true},
				{"num":"1.0.200","license":"MIT OR Apache-2.0","created_at":"2024-04-01T00:00:00Z","yanked":false},
				{"num":"1.0.100","license":"MIT OR Apache-2.0","created_at":"2019-09-01T00:00:00Z","yanked":false}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeAPI) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.requests...)
}

func serdeIndex() string {
	lines := []map[string]any{
		{"name": "serde", "vers": "1.0.100", "deps": []any{}},
		{"name": "serde", "vers": "1.0.200", "pubtime": "2024-04-01T12:00:00Z", "deps": []map[string]any{
			{"name": "serde_derive", "req": "=1.0.200", "optional": true, "kind": "normal"},
			{"name": "serde_derive", "req": "^1", "kind": "dev"},
			{"name": "winapi", "req": "^0.3", "target": "cfg(windows)", "kind": "normal"},
			{"name": "cc_alias", "package": "cc", "req": "^1", "kind": "build"},
		}},
		{"name": "serde", "vers": "1.0.201", "yanked": true, "deps": []any{}},
		{"name": "serde", "vers": "2.0.0-alpha.1", "deps": []any{}},
	}
	var b strings.Builder
	for _, l := range lines {
		data, _ := json.Marshal(l)
		b.Write(data)
		b.WriteByte('\n')
	}
	return b.String()
}

func TestSearchCratesIO(t *testing.T) {
	api, apiSrv := newFakeAPI(t)
	_, idx := newFakeIndex(t, nil)
	a := newTestAdapter(t, Options{Index: idx.URL + "/", API: apiSrv.URL + "/"})
	_, projects := loadTree(t, a, map[string]string{"Cargo.toml": pkg})
	got, err := a.Search(context.Background(), projects[0], "serde json", 2)
	if err != nil {
		t.Fatal(err)
	}
	want := []ecosystem.SearchResult{
		{Name: "serde json", Description: "exact serde json", Latest: "1.5.0", Downloads: 900, Source: idx.URL + "/"},
		{Name: "serde json-extra", Description: "more", Latest: "0.3.0", Downloads: 10, Source: idx.URL + "/"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
	if calls := api.calls(); len(calls) != 1 || calls[0] != "/api/v1/crates?q=serde+json&per_page=2" || api.auth[0] != "" {
		t.Errorf("API calls %q, auth %q", calls, api.auth)
	}
	if _, err := a.Search(context.Background(), projects[0], "  ", 5); err == nil {
		t.Error("an empty query was searched")
	}
}

func TestSearchPrivateRegistry(t *testing.T) {
	cratesIO, cratesIOSrv := newFakeAPI(t)
	corpAPI, corpAPISrv := newFakeAPI(t)
	withAPI, withAPISrv := newFakeIndex(t, map[string]string{})
	withAPI.files["config.json"] = `{"dl":"x","api":"` + corpAPISrv.URL + `","auth-required":true}`
	plain, plainSrv := newFakeIndex(t, map[string]string{"Secret_Crate": indexLines("Secret_Crate", "0.1.0", "0.2.0", "0.3.0!", "1.0.0-beta")})
	plain.files["config.json"] = `{"dl":"x"}`
	env := map[string]string{"CARGO_REGISTRIES_CORP_TOKEN": "Bearer corp-token", "CARGO_REGISTRY_GLOBAL_CREDENTIAL_PROVIDERS": "cargo:token"}

	tests := []struct {
		name, config, query string
		want                []string // name@latest
	}{
		{"default registry with an API", "[registry]\ndefault = \"corp\"\n[registries.corp]\nindex = \"sparse+" + withAPISrv.URL + "/\"\n", "secret", []string{"secret@1.5.0", "secret-extra@0.3.0", "secret-pre@0.1.0-alpha"}},
		{"replaced crates.io without an API", "[source.crates-io]\nreplace-with = \"mirror\"\n[source.mirror]\nregistry = \"sparse+" + plainSrv.URL + "/\"\n", "secret_crate", []string{"Secret_Crate@0.2.0"}},
		{"exact lookup finds nothing", "[source.crates-io]\nreplace-with = \"mirror\"\n[source.mirror]\nregistry = \"sparse+" + plainSrv.URL + "/\"\n", "other", nil},
		{"not a crate name", "[source.crates-io]\nreplace-with = \"mirror\"\n[source.mirror]\nregistry = \"sparse+" + plainSrv.URL + "/\"\n", "two words", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestAdapter(t, Options{API: cratesIOSrv.URL + "/", Env: func(k string) string { return env[k] }})
			_, projects := loadTree(t, a, map[string]string{"Cargo.toml": pkg, ".cargo/config.toml": tc.config})
			results, err := a.Search(context.Background(), projects[0], tc.query, 10)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, r := range results {
				got = append(got, r.Name+"@"+r.Latest)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
	if calls := cratesIO.calls(); len(calls) != 0 {
		t.Errorf("a private search reached crates.io: %q", calls)
	}
	for _, auth := range corpAPI.auth {
		if auth != "Bearer corp-token" {
			t.Errorf("corp API Authorization = %q", auth)
		}
	}
	// Cargo asks for config.json without a token; auth-required in it is
	// what makes Cargo send one.
	if withAPI.auth["config.json"] != "" {
		t.Errorf("config.json Authorization = %q", withAPI.auth["config.json"])
	}
	if plain.auth[indexPath("Secret_Crate")] != "" {
		t.Errorf("a registry that does not require authentication got %q", plain.auth[indexPath("Secret_Crate")])
	}
}

func TestPackageCratesIO(t *testing.T) {
	api, apiSrv := newFakeAPI(t)
	_, idx := newFakeIndex(t, map[string]string{"serde": serdeIndex()})
	a := newTestAdapter(t, Options{Index: idx.URL + "/", API: apiSrv.URL + "/"})
	_, projects := loadTree(t, a, map[string]string{"Cargo.toml": pkg})
	got, err := a.Package(context.Background(), projects[0], "serde")
	if err != nil {
		t.Fatal(err)
	}
	want := ecosystem.PackageInfo{
		Name: "serde", Description: "A serialization framework", License: "MIT OR Apache-2.0", Repository: "https://github.com/serde-rs/serde",
		Homepage: "https://serde.rs", Source: idx.URL + "/",
		Versions: []ecosystem.PublishedVersion{
			{Version: "2.0.0-alpha.1", Prerelease: true},
			{Version: "1.0.200", Published: time.Date(2024, 4, 1, 12, 0, 0, 0, time.UTC)},
			{Version: "1.0.100", Published: time.Date(2019, 9, 1, 0, 0, 0, 0, time.UTC)},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	if calls := api.calls(); len(calls) != 1 || calls[0] != "/api/v1/crates/serde" {
		t.Errorf("API calls %q", calls)
	}
	if _, err := a.Package(context.Background(), projects[0], "nothing"); err == nil || !strings.Contains(err.Error(), "no crate named nothing in crates.io") {
		t.Errorf("missing crate: %v", err)
	}
}

func TestPackageLicenseOfNewestStable(t *testing.T) {
	_, apiSrv := newFakeAPI(t)
	index := strings.ReplaceAll(serdeIndex(), `"vers":"2.0.0-alpha.1"`, `"vers":"1.0.99"`)
	_, idx := newFakeIndex(t, map[string]string{"serde": index})
	a := newTestAdapter(t, Options{Index: idx.URL + "/", API: apiSrv.URL + "/"})
	_, projects := loadTree(t, a, map[string]string{"Cargo.toml": pkg})
	got, err := a.Package(context.Background(), projects[0], "serde")
	if err != nil {
		t.Fatal(err)
	}
	if got.License != "MIT OR Apache-2.0" {
		t.Errorf("license = %q", got.License)
	}
}

func TestPackagePrivateRegistry(t *testing.T) {
	cratesIO, cratesIOSrv := newFakeAPI(t)
	corp, corpSrv := newFakeIndex(t, map[string]string{"serde": serdeIndex()})
	corp.files["config.json"] = `{"dl":"x"}`
	a := newTestAdapter(t, Options{API: cratesIOSrv.URL + "/"})
	_, projects := loadTree(t, a, map[string]string{
		"Cargo.toml":         pkg + "\n[dependencies]\nserde = { version = \"1\", registry = \"corp\" }\n",
		".cargo/config.toml": "[registries.corp]\nindex = \"sparse+" + corpSrv.URL + "/\"\n",
	})
	got, err := a.Package(context.Background(), projects[0], "serde")
	if err != nil {
		t.Fatal(err)
	}
	if got.Source != corpSrv.URL+"/" || got.Description != "" || len(got.Versions) != 3 {
		t.Errorf("got %+v", got)
	}
	deps, err := a.Dependencies(context.Background(), projects[0], "serde", "1.0.200")
	if err != nil || len(deps) != 4 {
		t.Errorf("deps %v, %v", deps, err)
	}
	if calls := cratesIO.calls(); len(calls) != 0 {
		t.Errorf("a private crate reached crates.io: %q", calls)
	}
	if corp.hits["se/rd/serde"] == 0 {
		t.Error("the private index was not asked")
	}
}

func TestPackageRefusesPathAndGitCrates(t *testing.T) {
	cratesIO, cratesIOSrv := newFakeAPI(t)
	index, idx := newFakeIndex(t, nil)
	a := newTestAdapter(t, Options{Index: idx.URL + "/", API: cratesIOSrv.URL + "/"})
	_, projects := loadTree(t, a, map[string]string{
		"Cargo.toml": pkg + "\n[dependencies]\ncorp-internal = { path = \"../internal\" }\ncorp-git = { git = \"https://git.corp.example/r\" }\n",
	})
	for _, name := range []string{"corp-internal", "corp-git"} {
		if _, err := a.Package(context.Background(), projects[0], name); err == nil || !strings.Contains(err.Error(), "not a registry crate") {
			t.Errorf("Package(%s): %v", name, err)
		}
		if _, err := a.Dependencies(context.Background(), projects[0], name, "1.0.0"); err == nil {
			t.Errorf("Dependencies(%s) asked a registry", name)
		}
	}
	if calls := cratesIO.calls(); len(calls) != 0 || len(index.hits) != 0 {
		t.Errorf("a path or git crate's name reached a registry: %q %v", calls, index.hits)
	}
}

func TestDependencies(t *testing.T) {
	_, idx := newFakeIndex(t, map[string]string{"serde": serdeIndex()})
	a := newTestAdapter(t, Options{Index: idx.URL + "/"})
	_, projects := loadTree(t, a, map[string]string{"Cargo.toml": pkg})
	got, err := a.Dependencies(context.Background(), projects[0], "serde", "1.0.200")
	if err != nil {
		t.Fatal(err)
	}
	want := []ecosystem.DeclaredDependency{
		{Name: "serde_derive", Spec: "=1.0.200", Kind: "dependencies", Condition: "optional"},
		{Name: "serde_derive", Spec: "^1", Kind: "dev-dependencies"},
		{Name: "winapi", Spec: "^0.3", Kind: "dependencies", Condition: "cfg(windows)"},
		{Name: "cc", Spec: "^1", Kind: "build-dependencies"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
	// A yanked version still has its dependencies.
	if got, err := a.Dependencies(context.Background(), projects[0], "serde", "1.0.201"); err != nil || len(got) != 0 {
		t.Errorf("yanked: %v, %v", got, err)
	}
	if _, err := a.Dependencies(context.Background(), projects[0], "serde", "9.9.9"); err == nil || !strings.Contains(err.Error(), "no version 9.9.9") {
		t.Errorf("missing version: %v", err)
	}
}

func TestGraph(t *testing.T) {
	lock := `version = 4

[[package]]
name = "a"
version = "0.1.0"
dependencies = [
 "rand 0.8.5",
 "getrandom",
]

[[package]]
name = "b"
version = "0.1.0"
dependencies = [
 "a",
 "log",
]

[[package]]
name = "getrandom"
version = "0.2.10"
source = "registry+https://github.com/rust-lang/crates.io-index"
dependencies = [
 "rand 0.7.3",
]

[[package]]
name = "log"
version = "0.4.22"
source = "registry+https://github.com/rust-lang/crates.io-index"

[[package]]
name = "rand"
version = "0.7.3"
source = "registry+https://github.com/rust-lang/crates.io-index"

[[package]]
name = "rand"
version = "0.8.5"
source = "registry+https://github.com/rust-lang/crates.io-index"
dependencies = [
 "log",
]
`
	a := newTestAdapter(t, Options{})
	root, projects := loadTree(t, a, map[string]string{
		"Cargo.toml":   "[workspace]\nmembers = [\"a\", \"b\"]\n",
		"Cargo.lock":   lock,
		"a/Cargo.toml": "[package]\nname = \"a\"\nversion = \"0.1.0\"\n\n[dependencies]\nrand = \"0.8\"\ngetrandom = \"0.2\"\n",
		"b/Cargo.toml": "[package]\nname = \"b\"\nversion = \"0.1.0\"\n\n[dependencies]\na = { path = \"../a\" }\nlog = \"0.4\"\n",
	})
	describe := func(g ecosystem.Graph) []string {
		var out []string
		for _, n := range g.Nodes {
			s := n.Name + "@" + n.Version
			if n.Direct {
				s += "*"
			}
			for _, r := range n.Requires {
				s += " " + g.Nodes[r.Node].Name + "@" + g.Nodes[r.Node].Version
			}
			out = append(out, s)
		}
		return out
	}
	tests := map[string][]string{
		"a/Cargo.toml": {"getrandom@0.2.10* rand@0.7.3", "log@0.4.22", "rand@0.7.3", "rand@0.8.5* log@0.4.22"},
		"b/Cargo.toml": {"a@0.1.0* getrandom@0.2.10 rand@0.8.5", "getrandom@0.2.10 rand@0.7.3", "log@0.4.22*", "rand@0.7.3", "rand@0.8.5 log@0.4.22"},
		"Cargo.toml":   {"a@0.1.0* getrandom@0.2.10 rand@0.8.5", "b@0.1.0* a@0.1.0 log@0.4.22", "getrandom@0.2.10 rand@0.7.3", "log@0.4.22", "rand@0.7.3", "rand@0.8.5 log@0.4.22"},
	}
	for manifest, want := range tests {
		g, err := a.Graph(context.Background(), projectFor(t, projects, filepath.Join(root, filepath.FromSlash(manifest))))
		if err != nil {
			t.Fatal(err)
		}
		if got := describe(g); !reflect.DeepEqual(got, want) || g.From != "Cargo.lock" {
			t.Errorf("%s: got %q from %s", manifest, got, g.From)
		}
	}

	_, projects = loadTree(t, a, map[string]string{"Cargo.toml": pkg})
	if _, err := a.Graph(context.Background(), projects[0]); err == nil || !strings.Contains(err.Error(), "cargo generate-lockfile") {
		t.Errorf("no lockfile: %v", err)
	}
	_, projects = loadTree(t, a, map[string]string{"Cargo.toml": pkg, "Cargo.lock": "version = 4\n"})
	if _, err := a.Graph(context.Background(), projects[0]); err == nil || !strings.Contains(err.Error(), "does not list probe") {
		t.Errorf("stale lockfile: %v", err)
	}
}

func TestRegistries(t *testing.T) {
	home := t.TempDir()
	writeTreeAt(t, home, map[string]string{
		".cargo/config.toml":      "[registry]\nglobal-credential-providers = [\"cargo:token\"]\n[registries.corp]\nindex = \"sparse+https://corp.example/index/\"\n",
		".cargo/credentials.toml": "[registries.corp]\ntoken = \"secret-token\"\n",
	})
	env := map[string]string{"CARGO_REGISTRIES_ENVREG_INDEX": "sparse+https://env.example/"}
	a := newTestAdapter(t, Options{Home: home, Env: func(k string) string { return env[k] }})
	root, projects := loadTree(t, a, map[string]string{
		"Cargo.toml": pkg + "\n[dependencies]\nx = { version = \"1\", registry = \"envreg\" }\n" +
			"y = { version = \"1\", registry-index = \"sparse+https://direct.example/\" }\n",
		".cargo/config.toml": "[registry]\ndefault = \"corp\"\n",
	})
	got := a.Registries(projects[0])
	want := []ecosystem.Registry{
		{Name: "crates-io", URL: DefaultIndex, Public: true, Scope: "crates with no registry key"},
		{Name: "corp", URL: "https://corp.example/index/", Scope: `registry = "corp"; the default for cargo add and cargo search`, Authenticated: true, ConfiguredIn: filepath.Join(home, ".cargo", "config.toml")},
		{Name: "envreg", URL: "https://env.example/", Scope: `registry = "envreg"`, ConfiguredIn: "CARGO_REGISTRIES_ENVREG_INDEX"},
		{URL: "https://direct.example/", Scope: `registry-index = "sparse+https://direct.example/"`, ConfiguredIn: filepath.Join(root, "Cargo.toml")},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	data, _ := json.Marshal(got)
	if strings.Contains(string(data), "secret-token") {
		t.Error("Registries leaked a token")
	}

	// A replaced crates.io is listed as its replacement, not as public.
	_, projects = loadTree(t, a, map[string]string{
		"Cargo.toml":         pkg,
		".cargo/config.toml": "[source.crates-io]\nreplace-with = \"mirror\"\n[source.mirror]\nregistry = \"sparse+https://mirror.example/\"\n",
	})
	got = a.Registries(projects[0])
	if got[0].Name != "mirror" || got[0].Public || got[0].URL != "https://mirror.example/" || !strings.Contains(got[0].Scope, "replaces crates.io") {
		t.Errorf("replacement = %+v", got[0])
	}
}

func mkdirWrite(path, body string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(body), 0o644)
}

func writeTreeAt(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := mkdirWrite(path, body); err != nil {
			t.Fatal(err)
		}
	}
}
