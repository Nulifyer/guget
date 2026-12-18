package cargo

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"github.com/nulifyer/guget/internal/ecosystem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem/osv"
	"github.com/nulifyer/guget/internal/toml"
)

// TestMain lets the test binary stand in for credential providers: run as
// `<test binary> --guget-fake-token MODE` it is a cargo:token-from-stdout
// command, and run as `<test binary> --cargo-plugin` (as Cargo runs a
// provider program) it speaks the credential protocol, with its behaviour
// chosen by the request's args.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "--guget-fake-token":
			fakeTokenFromStdout(os.Args[2:])
			os.Exit(0)
		case "--cargo-plugin":
			fakeCredentialPlugin()
			os.Exit(0)
		}
	}
	os.Exit(m.Run())
}

func fakeTokenFromStdout(args []string) {
	switch args[0] {
	case "env":
		fmt.Println("Bearer " + os.Getenv("CARGO_REGISTRY_INDEX_URL") + "|" + os.Getenv("CARGO_REGISTRY_NAME_OPT"))
	case "arg":
		fmt.Print("Bearer arg:" + args[1] + "\r\n")
	case "two-lines":
		fmt.Print("secret-one\nsecret-two\n")
	case "fail":
		fmt.Print("secret-partial")
		os.Exit(3)
	case "hang":
		time.Sleep(time.Minute)
	}
}

func fakeCredentialPlugin() {
	fmt.Println(`{"v":[1]}`)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	var req struct {
		Registry struct {
			IndexURL string `json:"index-url"`
			Name     string `json:"name"`
		} `json:"registry"`
		Args []string `json:"args"`
	}
	json.Unmarshal([]byte(line), &req)
	if len(req.Args) > 1 {
		if f, err := os.OpenFile(req.Args[1], os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			f.WriteString(strings.TrimSpace(line) + "\n")
			f.Close()
		}
	}
	mode := ""
	if len(req.Args) > 0 {
		mode = req.Args[0]
	}
	switch mode {
	case "ok":
		token, _ := json.Marshal("Bearer plugin|" + req.Registry.IndexURL + "|" + req.Registry.Name)
		fmt.Println(`{"Ok":{"kind":"get","token":` + string(token) + `,"cache":"session","operation_independent":true}}`)
	case "not-found":
		fmt.Println(`{"Err":{"kind":"not-found"}}`)
	default:
		fmt.Println(`{"Err":{"kind":"other","message":"the vault is locked"}}`)
	}
}

func testBinary(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Skip("cannot find the test binary:", err)
	}
	return exe
}

// tomlArray writes words as a TOML array of strings.
func tomlArray(words ...string) string {
	quoted := make([]string, len(words))
	for i, w := range words {
		quoted[i] = toml.Quote(w)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

// privateRegistry is a registry that requires authentication, as its
// config.json says, serving two crates.
func privateRegistry(t *testing.T) (*fakeIndex, *httptest.Server) {
	index, srv := newFakeIndex(t, map[string]string{
		"corp-a": indexLines("corp-a", "1.0.0", "1.1.0"),
		"corp-b": indexLines("corp-b", "2.0.0"),
	})
	index.files["config.json"] = `{"dl":"x","auth-required":true}`
	return index, srv
}

const corpManifest = pkg + `[dependencies]
corp-a = { version = "1", registry = "corp" }
corp-b = { version = "2", registry = "corp" }
`

// loadCorp loads a project that uses the corp registry, with config as the
// user's $CARGO_HOME/config.toml: guget runs provider programs only from
// there.
func loadCorp(t *testing.T, a *Adapter, config string) (string, []string, *Adapter) {
	t.Helper()
	writeUserCargoConfig(t, a, config)
	root := writeTree(t, map[string]string{"Cargo.toml": corpManifest, "Cargo.lock": "version = 4\n"})
	_, warnings := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
	return root, warnings, a
}

func TestTokenFromStdout(t *testing.T) {
	exe := testBinary(t)
	index, srv := privateRegistry(t)
	a := newTestAdapter(t, Options{OSV: osv.New(osv.Options{API: fakeOSV(t, nil, false).URL})})
	config := "[registries.corp]\nindex = \"sparse+" + srv.URL + "/\"\ncredential-provider = " + tomlArray("cargo:token-from-stdout", exe, "--guget-fake-token", "env") + "\n"
	root, warnings, _ := loadCorp(t, a, config)
	if len(warnings) != 0 {
		t.Fatalf("warnings = %q", warnings)
	}
	projects, _ := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
	if r := a.Registries(projects[0]); r[1].Name != "corp" || r[1].Authenticated {
		t.Errorf("before any provider ran, registries = %+v", r)
	}
	got := ecosystem.AssessAll(context.Background(), a, projects)[0]
	if wantedFor(projects[0].Dependencies[0].EffectiveSpec, got[0]) != "1.1.0" || wantedFor(projects[0].Dependencies[1].EffectiveSpec, got[1]) != "2.0.0" {
		t.Fatalf("assessments = %+v", got)
	}
	want := "Bearer sparse+" + srv.URL + "/|corp"
	for _, crate := range []string{"corp-a", "corp-b"} {
		if auth := index.auth[indexPath(crate)]; auth != want {
			t.Errorf("%s Authorization = %q, want %q", crate, auth, want)
		}
	}
	if auth := index.auth["config.json"]; auth != "" {
		t.Errorf("config.json got %q; Cargo asks for it without a token", auth)
	}
	if r := a.Registries(projects[0]); !r[1].Authenticated {
		t.Errorf("after the provider gave a token, registries = %+v", r)
	}

	// {index_url} in an argument is the index URL, and a CRLF ending is
	// trimmed.
	b := newTestAdapter(t, Options{OSV: osv.New(osv.Options{API: fakeOSV(t, nil, false).URL})})
	config = "[registries.corp]\nindex = \"sparse+" + srv.URL + "/\"\ncredential-provider = " + tomlArray("cargo:token-from-stdout", exe, "--guget-fake-token", "arg", "{index_url}") + "\n"
	root, _, _ = loadCorp(t, b, config)
	projects, _ = b.Load(root, []string{filepath.Join(root, "Cargo.toml")})
	if got := ecosystem.AssessAll(context.Background(), b, projects)[0][0]; got.Err != "" {
		t.Fatalf("assessment = %+v", got)
	}
	if auth := index.auth[indexPath("corp-a")]; auth != "Bearer arg:sparse+"+srv.URL+"/" {
		t.Errorf("Authorization = %q", auth)
	}
}

func TestTokenFromStdoutFailures(t *testing.T) {
	exe := testBinary(t)
	_, srv := privateRegistry(t)
	defer func(d time.Duration) { credentialTimeout = d }(credentialTimeout)
	for mode, want := range map[string]string{
		"two-lines": "more than one line of output",
		"fail":      "failed with exit status 3",
		"hang":      "did not finish within",
	} {
		t.Run(mode, func(t *testing.T) {
			credentialTimeout = 30 * time.Second
			if mode == "hang" {
				credentialTimeout = 3 * time.Second
			}
			a := newTestAdapter(t, Options{OSV: osv.New(osv.Options{API: fakeOSV(t, nil, false).URL})})
			config := "[registry]\nglobal-credential-providers = [\"cargo:token-from-stdout " + filepath.ToSlash(exe) + " --guget-fake-token " + mode + "\"]\n[registries.corp]\nindex = \"sparse+" + srv.URL + "/\"\n"
			if strings.ContainsAny(exe, " \t") {
				t.Skip("the test binary's path has spaces, which a provider string cannot hold")
			}
			root, _, _ := loadCorp(t, a, config)
			projects, _ := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
			got := ecosystem.AssessAll(context.Background(), a, projects)[0]
			for _, g := range got {
				if !strings.Contains(g.Err, want) || !strings.Contains(g.Err, "401 Unauthorized (credentials missing") {
					t.Errorf("error = %q, want %q", g.Err, want)
				}
				if strings.Contains(g.Err, "secret") {
					t.Errorf("an error shows the provider's output: %q", g.Err)
				}
			}
		})
	}
}

func TestCredentialPlugin(t *testing.T) {
	exe := testBinary(t)
	index, srv := privateRegistry(t)
	log := filepath.Join(t.TempDir(), "requests.log")
	a := newTestAdapter(t, Options{OSV: osv.New(osv.Options{API: fakeOSV(t, nil, false).URL})})
	// Later entries are tried first, and a one-word entry may be an alias.
	config := "[registry]\nglobal-credential-providers = [\"cargo:token\", \"vault\"]\n[credential-alias]\nvault = " + tomlArray(exe, "ok", log) + "\n[registries.corp]\nindex = \"sparse+" + srv.URL + "/\"\n"
	root, _, _ := loadCorp(t, a, config)
	projects, _ := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
	got := ecosystem.AssessAll(context.Background(), a, projects)[0]
	if got[0].Err != "" || got[1].Err != "" {
		t.Fatalf("assessments = %+v", got)
	}
	want := "Bearer plugin|sparse+" + srv.URL + "/|corp"
	if auth := index.auth[indexPath("corp-b")]; auth != want {
		t.Errorf("Authorization = %q, want %q", auth, want)
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 1 {
		t.Fatalf("the provider ran %d times for one registry: %q", len(lines), lines)
	}
	var req map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &req); err != nil {
		t.Fatal(err)
	}
	if req["v"] != 1.0 || req["kind"] != "get" || req["operation"] != "read" {
		t.Errorf("request = %s", lines[0])
	}
	if reg, _ := req["registry"].(map[string]any); reg["index-url"] != "sparse+"+srv.URL+"/" || reg["name"] != "corp" {
		t.Errorf("request registry = %v", req["registry"])
	}
}

func TestCredentialPluginFallsBackToToken(t *testing.T) {
	exe := testBinary(t)
	index, srv := privateRegistry(t)
	for mode, want := range map[string]string{"not-found": "Bearer from-env", "other": ""} {
		t.Run(mode, func(t *testing.T) {
			env := map[string]string{"CARGO_REGISTRIES_CORP_TOKEN": "Bearer from-env"}
			a := newTestAdapter(t, Options{Env: func(k string) string { return env[k] }, OSV: osv.New(osv.Options{API: fakeOSV(t, nil, false).URL})})
			config := "[registry]\nglobal-credential-providers = [\"cargo:token\", \"vault\"]\n[credential-alias]\nvault = " + tomlArray(exe, mode) + "\n[registries.corp]\nindex = \"sparse+" + srv.URL + "/\"\n"
			root, _, _ := loadCorp(t, a, config)
			projects, _ := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
			got := ecosystem.AssessAll(context.Background(), a, projects)[0][0]
			if want == "" {
				// Cargo stops at a provider that fails, rather than trying the next.
				if !strings.Contains(got.Err, "the vault is locked") {
					t.Errorf("assessment = %+v", got)
				}
				return
			}
			if got.Err != "" || index.auth[indexPath("corp-a")] != want {
				t.Errorf("assessment = %+v, Authorization %q", got, index.auth[indexPath("corp-a")])
			}
		})
	}
}

func TestAuthRequiredNeedsConfiguredProvider(t *testing.T) {
	index, srv := privateRegistry(t)
	env := map[string]string{"CARGO_REGISTRIES_CORP_TOKEN": "Bearer s3cret"}
	a := newTestAdapter(t, Options{Env: func(k string) string { return env[k] }, OSV: osv.New(osv.Options{API: fakeOSV(t, nil, false).URL})})
	root, _, _ := loadCorp(t, a, "[registries.corp]\nindex = \"sparse+"+srv.URL+"/\"\n")
	projects, _ := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
	got := ecosystem.AssessAll(context.Background(), a, projects)[0][0]
	if !strings.Contains(got.Err, "credentials missing; no Cargo credential provider") || strings.Contains(got.Err, "s3cret") {
		t.Errorf("assessment = %+v", got)
	}
	if index.hits[indexPath("corp-a")] != 0 {
		t.Error("guget asked the index without the credential it requires")
	}
	// The token is set, but Cargo would not send it, so it is not reported.
	if r := a.Registries(projects[0]); r[1].Authenticated {
		t.Errorf("registries = %+v", r)
	}
}

func TestTokenSentOnlyWhenRequired(t *testing.T) {
	index, srv := newFakeIndex(t, map[string]string{"corp-a": indexLines("corp-a", "1.0.0"), "corp-b": indexLines("corp-b", "2.0.0")})
	index.files["config.json"] = `{"dl":"x"}`
	env := map[string]string{"CARGO_REGISTRIES_CORP_TOKEN": "Bearer s3cret"}
	a := newTestAdapter(t, Options{Env: func(k string) string { return env[k] }, OSV: osv.New(osv.Options{API: fakeOSV(t, nil, false).URL})})
	root, _, _ := loadCorp(t, a, "[registry]\nglobal-credential-providers = [\"cargo:token\"]\n[registries.corp]\nindex = \"sparse+"+srv.URL+"/\"\n")
	projects, _ := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
	if got := ecosystem.AssessAll(context.Background(), a, projects)[0][0]; wantedFor(projects[0].Dependencies[0].EffectiveSpec, got) != "1.0.0" {
		t.Fatalf("assessment = %+v", got)
	}
	for path, auth := range index.auth {
		if auth != "" {
			t.Errorf("%s got Authorization %q from a registry that does not require it", path, auth)
		}
	}
}

// unauthorizedIndex answers 401 to any request without the right token,
// config.json included, as a registry that requires authentication may.
type unauthorizedIndex struct {
	mu    sync.Mutex
	token string
	files map[string]string
	log   []string
}

func (u *unauthorizedIndex) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/")
	u.mu.Lock()
	u.log = append(u.log, path+" "+r.Header.Get("Authorization"))
	u.mu.Unlock()
	if r.Header.Get("Authorization") != u.token {
		w.Header().Set("WWW-Authenticate", `Cargo login_url="https://corp.example/me"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	body, ok := u.files[path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Write([]byte(body))
}

func TestConfigJSONUnauthorized(t *testing.T) {
	u := &unauthorizedIndex{token: "Bearer s3cret", files: map[string]string{
		"config.json":       `{"dl":"x"}`,
		indexPath("corp-a"): indexLines("corp-a", "1.0.0", "1.4.0"),
		indexPath("corp-b"): indexLines("corp-b", "2.0.0"),
	}}
	srv := httptest.NewServer(u)
	t.Cleanup(srv.Close)
	env := map[string]string{"CARGO_REGISTRIES_CORP_TOKEN": "Bearer s3cret", "CARGO_REGISTRY_GLOBAL_CREDENTIAL_PROVIDERS": "cargo:token"}
	a := newTestAdapter(t, Options{Env: func(k string) string { return env[k] }, OSV: osv.New(osv.Options{API: fakeOSV(t, nil, false).URL})})
	root, _, _ := loadCorp(t, a, "[registries.corp]\nindex = \"sparse+"+srv.URL+"/\"\n")
	projects, _ := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
	got := ecosystem.AssessAll(context.Background(), a, projects)[0]
	if wantedFor(projects[0].Dependencies[0].EffectiveSpec, got[0]) != "1.4.0" || wantedFor(projects[0].Dependencies[1].EffectiveSpec, got[1]) != "2.0.0" {
		t.Fatalf("assessments = %+v", got)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	unauthenticated := 0
	for _, entry := range u.log {
		if strings.HasSuffix(entry, " ") {
			unauthenticated++
		}
	}
	if unauthenticated != 1 {
		t.Errorf("requests = %q; after one 401 every request should carry the token", u.log)
	}
}
