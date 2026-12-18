package pypi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

// fakeKeyring answers keyring command lines (arguments joined by spaces)
// from a table and records every call.
type fakeKeyring struct {
	mu      sync.Mutex
	answers map[string]string
	calls   []string
}

func (k *fakeKeyring) run(_ context.Context, args []string) ([]byte, error) {
	line := strings.Join(args, " ")
	k.mu.Lock()
	defer k.mu.Unlock()
	k.calls = append(k.calls, line)
	if out, ok := k.answers[line]; ok {
		return []byte(out), nil
	}
	return nil, errors.New("exit status 1")
}

func (k *fakeKeyring) called() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]string(nil), k.calls...)
}

const uvCorp = "[project]\nname = \"p\"\ndependencies = [\"corp-utils>=1\"]\n\n[[tool.uv.index]]\nname = \"corp-private\"\nurl = \"https://corp.test/simple\"\ndefault = true\n"
const pdmCorp = "[project]\nname = \"p\"\ndependencies = [\"corp-utils>=1\"]\n\n[[tool.pdm.source]]\nname = \"corp-private\"\nurl = \"https://corp.test/simple\"\n"

// keyringCases put alice's password where each tool's keyring lookup or
// credential store finds it. creds hold the keyring's answers; without
// them the index refuses guget.
var keyringCases = []struct {
	name     string
	manifest string
	files    map[string]string
	env      map[string]string
	keyring  map[string]string
	// store files are the credentials kept outside the keyring.
	store map[string]string
	// want are keyring command lines guget must run (in order) with the
	// credentials present.
	want []string
}{
	{
		name: "uv subprocess provider with an index username", manifest: "pyproject.toml",
		files:   map[string]string{"pyproject.toml": uvCorp + "\n[tool.uv]\nkeyring-provider = \"subprocess\"\n"},
		env:     map[string]string{"UV_INDEX_CORP_PRIVATE_USERNAME": "alice"},
		keyring: map[string]string{"get https://corp.test/simple alice": "s3cret\n"},
		want:    []string{"get https://corp.test/simple alice"},
	},
	{
		name: "uv falls back to the host", manifest: "pyproject.toml",
		files:   map[string]string{"pyproject.toml": strings.Replace(uvCorp, "https://corp.test", "https://alice@corp.test", 1)},
		env:     map[string]string{"UV_KEYRING_PROVIDER": "subprocess"},
		keyring: map[string]string{"get corp.test alice": "s3cret\r\n"},
		want:    []string{"get https://corp.test/simple alice", "get corp.test alice"},
	},
	{
		name: "uv authenticate always asks without a username", manifest: "pyproject.toml",
		files:   map[string]string{"pyproject.toml": uvCorp + "authenticate = \"always\"\n\n[tool.uv]\nkeyring-provider = \"subprocess\"\n"},
		keyring: map[string]string{"get https://corp.test/simple --mode creds": "alice\ns3cret\n"},
		want:    []string{"get https://corp.test/simple --mode creds"},
	},
	{
		name: "uv auth login store", manifest: "pyproject.toml",
		files: map[string]string{"pyproject.toml": uvCorp},
		env:   map[string]string{"XDG_DATA_HOME": "@/data"},
		store: map[string]string{"data/uv/credentials/credentials.toml": "[[credential]]\nservice = \"https://corp.test\"\nusername = \"alice\"\npassword = \"s3cret\"\n\n[[credential]]\nservice = \"https://corp.test/other\"\nusername = \"mallory\"\npassword = \"nope\"\n"},
	},
	{
		name: "UV_CREDENTIALS_DIR", manifest: "pyproject.toml",
		files: map[string]string{"pyproject.toml": uvCorp},
		env:   map[string]string{"UV_CREDENTIALS_DIR": "@/creds"},
		store: map[string]string{"creds/credentials.toml": "[[credential]]\nservice = \"corp.test/simple\"\nusername = \"alice\"\npassword = \"s3cret\"\n"},
	},
	{
		name: "pip subprocess provider", manifest: "requirements.txt",
		files:   map[string]string{"requirements.txt": "--index-url https://corp.test/simple\ncorp-utils>=1\n"},
		env:     map[string]string{"PIP_KEYRING_PROVIDER": "subprocess"},
		keyring: map[string]string{"--mode=creds --output=json get https://corp.test/simple/": `{"username": "alice", "password": "s3cret"}`},
		want:    []string{"--mode=creds --output=json get https://corp.test/simple/"},
	},
	{
		name: "pip.conf keyring-provider and the netloc", manifest: "requirements.txt",
		files:   map[string]string{"requirements.txt": "--index-url https://corp.test/simple\ncorp-utils>=1\n", "home/.config/pip/pip.conf": "[global]\nkeyring-provider = import\n"},
		keyring: map[string]string{"--mode=creds --output=json get corp.test": `{"username": "alice", "password": "s3cret"}`},
		want:    []string{"--mode=creds --output=json get https://corp.test/simple/", "--mode=creds --output=json get corp.test"},
	},
	{
		name: "poetry repository password", manifest: "pyproject.toml",
		files:   map[string]string{"pyproject.toml": poetryCorp, "home/.config/pypoetry/config.toml": "[http-basic.corp-private]\nusername = \"alice\"\n"},
		keyring: map[string]string{"get poetry-repository-corp-private alice": "s3cret\n"},
		want:    []string{"get poetry-repository-corp-private alice"},
	},
	{
		name: "poetry source URL", manifest: "pyproject.toml",
		files:   map[string]string{"pyproject.toml": poetryCorp},
		keyring: map[string]string{"--mode creds get https://corp.test/simple": "alice\ns3cret\n"},
		want:    []string{"get poetry-repository-corp-private __poetry_source_empty_username__", "--mode creds get https://corp.test/simple"},
	},
	{
		name: "pdm source", manifest: "pyproject.toml",
		files:   map[string]string{"pyproject.toml": pdmCorp, "pdm.lock": "", "pdm.toml": "[pypi.corp-private]\nusername = \"alice\"\n"},
		keyring: map[string]string{"--mode=creds get pdm-pypi-corp-private alice": "alice\ns3cret\n"},
		want:    []string{"--mode=creds get pdm-pypi-corp-private alice"},
	},
	{
		name: "pdm password from the user config", manifest: "pyproject.toml",
		files: map[string]string{"pyproject.toml": pdmCorp, "pdm.lock": ""},
		store: map[string]string{"home/.config/pdm/config.toml": "[pypi.corp-private]\nusername = \"alice\"\npassword = \"s3cret\"\n"},
	},
	{
		name: "pdm ${VAR} in the source URL", manifest: "pyproject.toml",
		files: map[string]string{"pyproject.toml": strings.Replace(pdmCorp, "https://corp.test", "https://${CORP_USER}:${CORP_PASS}@corp.test", 1), "pdm.lock": ""},
		env:   map[string]string{"CORP_USER": "alice", "CORP_PASS": "s3cret"},
	},
}

func TestKeyringCredentials(t *testing.T) {
	for _, tc := range keyringCases {
		for _, with := range []bool{true, false} {
			t.Run(tc.name+map[bool]string{true: "", false: " without"}[with], func(t *testing.T) {
				files := map[string]string{}
				for k, v := range tc.files {
					files[k] = v
				}
				kr := &fakeKeyring{answers: map[string]string{}}
				if with {
					for k, v := range tc.store {
						files[k] = v
					}
					kr.answers = tc.keyring
				}
				dir := writeTree(t, files)
				env := map[string]string{}
				for k, v := range tc.env {
					if strings.HasPrefix(k, "CORP_") && !with {
						continue
					}
					env[k] = strings.Replace(v, "@", dir, 1)
				}
				doer := authedIndex(t)
				a := New(Options{HTTP: doer, OSV: osv.New(osv.Options{HTTP: doer}), Env: func(k string) string { return env[k] },
					Home: filepath.Join(dir, "home"), SystemConfigDir: filepath.Join(dir, "etc"), GOOS: "linux", Keyring: kr.run})
				manifest := filepath.Join(dir, tc.manifest)
				projects, warnings := a.Load(dir, []string{manifest})
				if warnings = unexpected(warnings); len(warnings) > 0 || len(projects) != 1 {
					t.Fatalf("%d projects, warnings %v", len(projects), warnings)
				}
				p := projects[0]
				got := ecosystem.AssessAll(context.Background(), a, projects)[0][0]
				var corp ecosystem.Registry
				for _, r := range a.Registries(p) {
					if r.URL == "https://corp.test/simple/" {
						corp = r
					}
				}
				if with {
					if got.Err != "" || wantedFor(projects[0].Dependencies[0].EffectiveSpec, got) != "1.0" {
						t.Errorf("Assess = %+v", got)
					}
					if !corp.Authenticated {
						t.Errorf("registry %+v is not authenticated", corp)
					}
					if calls := kr.called(); len(tc.want) > 0 && !slices.Equal(calls[:min(len(calls), len(tc.want))], tc.want) {
						t.Errorf("keyring calls %q, want %q first", calls, tc.want)
					}
				} else {
					if !strings.Contains(got.Err, "401 Unauthorized (credentials missing") {
						t.Errorf("Assess without credentials = %+v", got)
					}
					if corp.URL == "" || corp.Authenticated {
						t.Errorf("registry %+v", corp)
					}
				}
				for _, call := range kr.called() {
					if strings.Contains(call, "pypi.org") {
						t.Errorf("keyring asked about PyPI: %q", call)
					}
				}
				out, _ := json.Marshal([]any{p, got, a.Registries(p)})
				for _, secret := range []string{"s3cret", "YWxpY2U6czNjcmV0"} {
					if strings.Contains(string(out), secret) {
						t.Errorf("output carries %q: %s", secret, out)
					}
				}
				if with {
					for k := range tc.store {
						if path := filepath.Join(dir, filepath.FromSlash(k)); !slices.Contains(p.Inputs, path) {
							t.Errorf("Inputs %v lack %s", p.Inputs, path)
						}
					}
				}
			})
		}
	}
}

// A uv project asks the keyring only with keyring-provider = "subprocess"
// and a username, and Poetry not when keyring.enabled is false.
func TestKeyringNotAsked(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		env   map[string]string
	}{
		{"uv without a provider", map[string]string{"pyproject.toml": uvCorp}, map[string]string{"UV_INDEX_CORP_PRIVATE_USERNAME": "alice"}},
		{"uv without a username", map[string]string{"pyproject.toml": uvCorp + "\n[tool.uv]\nkeyring-provider = \"subprocess\"\n"}, nil},
		{"pip disabled", map[string]string{"requirements.txt": "-i https://corp.test/simple\ncorp-utils\n"}, map[string]string{"PIP_KEYRING_PROVIDER": "disabled"}},
		{"poetry keyring disabled", map[string]string{"pyproject.toml": poetryCorp}, map[string]string{"POETRY_KEYRING_ENABLED": "false"}},
		{"poetry config disables it", map[string]string{"pyproject.toml": poetryCorp, "home/.config/pypoetry/config.toml": "[keyring]\nenabled = false\n"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeTree(t, tc.files)
			kr := &fakeKeyring{answers: map[string]string{}}
			doer := authedIndex(t)
			a := New(Options{HTTP: doer, OSV: osv.New(osv.Options{HTTP: doer}), Env: func(k string) string { return tc.env[k] },
				Home: filepath.Join(dir, "home"), SystemConfigDir: filepath.Join(dir, "etc"), GOOS: "linux", Keyring: kr.run})
			manifest := filepath.Join(dir, "pyproject.toml")
			if _, ok := tc.files["requirements.txt"]; ok {
				manifest = filepath.Join(dir, "requirements.txt")
			}
			projects, _ := a.Load(dir, []string{manifest})
			ecosystem.AssessAll(context.Background(), a, projects)
			a.Registries(projects[0])
			if calls := kr.called(); len(calls) > 0 {
				t.Errorf("keyring asked: %q", calls)
			}
		})
	}
}

// pip's default provider asks the keyring only once the index answers
// 401, then sends the request again.
func TestPipKeyringAfter401(t *testing.T) {
	dir := writeTree(t, map[string]string{"requirements.txt": "-i https://alice@corp.test/simple\ncorp-utils>=1\n"})
	kr := &fakeKeyring{answers: map[string]string{"--mode=creds --output=json get https://corp.test/simple/ alice": `{"username":"alice","password":"s3cret"}`}}
	doer := authedIndex(t)
	a := New(Options{HTTP: doer, OSV: osv.New(osv.Options{HTTP: doer}), Env: noEnv,
		Home: filepath.Join(dir, "home"), SystemConfigDir: filepath.Join(dir, "etc"), GOOS: "linux", Keyring: kr.run})
	projects, _ := a.Load(dir, []string{filepath.Join(dir, "requirements.txt")})
	if regs := a.Registries(projects[0]); regs[0].Authenticated {
		t.Errorf("a username alone counts as credentials: %+v", regs)
	}
	if calls := kr.called(); len(calls) > 0 {
		t.Errorf("keyring asked before a 401: %q", calls)
	}
	got := ecosystem.AssessAll(context.Background(), a, projects)[0][0]
	if got.Err != "" || wantedFor(projects[0].Dependencies[0].EffectiveSpec, got) != "1.0" {
		t.Errorf("Assess = %+v", got)
	}
	if regs := a.Registries(projects[0]); !regs[0].Authenticated {
		t.Errorf("registry not authenticated after the keyring answered: %+v", regs)
	}
}

// A username alone is sent, as the tools send it, but does not count as
// credentials.
func TestUsernameAloneIsNotAuthenticated(t *testing.T) {
	dir := writeTree(t, map[string]string{"pyproject.toml": strings.Replace(uvCorp, "https://corp.test", "https://alice@corp.test", 1)})
	a := New(Options{Env: noEnv, Home: filepath.Join(dir, "home"), GOOS: "linux"})
	projects, _ := a.Load(dir, []string{filepath.Join(dir, "pyproject.toml")})
	h, ok := a.credentials(context.Background(), "https://corp.test/simple/")
	if ok || h != fetch.BasicAuth("alice", "") {
		t.Errorf("credentials = %q, %v", h, ok)
	}
	for _, r := range a.Registries(projects[0]) {
		if r.Authenticated {
			t.Errorf("%+v is authenticated", r)
		}
	}
}

func TestUVStoreLookup(t *testing.T) {
	dir := writeTree(t, map[string]string{"creds/credentials.toml": `
[[credential]]
service = "https://corp.test"
username = "alice"
password = "a"

[[credential]]
service = "https://corp.test/simple"
username = "bob"
password = "b"

[[credential]]
service = "https://corp.test/simple"
username = "carol"
password = "c"

[[credential]]
service = "https://tokens.test/simple"
scheme = "bearer"
token = "tok"

[[credential]]
service = "https://corp.test:8443/simple"
username = "dave"
password = "d"

[[credential]]
service = "http://insecure.test"
username = "x"
password = "x"
`})
	env := map[string]string{"UV_CREDENTIALS_DIR": filepath.Join(dir, "creds")}
	a := New(Options{Env: func(k string) string { return env[k] }, GOOS: "linux"})
	for _, tc := range []struct{ index, user, want string }{
		{"https://corp.test/simple/", "bob", fetch.BasicAuth("bob", "b")},
		{"https://corp.test/simple/", "alice", fetch.BasicAuth("alice", "a")},
		// bob and carol are equally specific: uv refuses to choose.
		{"https://corp.test/simple/", "", ""},
		{"https://corp.test/other/", "", fetch.BasicAuth("alice", "a")},
		{"https://corp.test/simpleevil/", "", fetch.BasicAuth("alice", "a")},
		{"https://tokens.test/simple/", "", "Bearer tok"},
		{"https://corp.test:8443/simple/", "", fetch.BasicAuth("dave", "d")},
		{"http://corp.test/simple/", "", ""},
		{"https://other.test/simple/", "", ""},
	} {
		if got := a.uvStoreAuth(tc.index, tc.user); got != tc.want {
			t.Errorf("uvStoreAuth(%s, %q) = %q, want %q", tc.index, tc.user, got, tc.want)
		}
	}
}

func TestUVStateDir(t *testing.T) {
	home := t.TempDir()
	for _, tc := range []struct {
		goos string
		env  map[string]string
		mk   string
		want string
	}{
		{"linux", nil, "", home + "/.local/share/uv/credentials/credentials.toml"},
		{"linux", map[string]string{"XDG_DATA_HOME": "/xdg"}, "", "/xdg/uv/credentials/credentials.toml"},
		{"linux", map[string]string{"XDG_DATA_HOME": "relative"}, "", home + "/.local/share/uv/credentials/credentials.toml"},
		{"darwin", nil, "", home + "/.local/share/uv/credentials/credentials.toml"},
		{"darwin", nil, "Library/Application Support/uv", home + "/Library/Application Support/uv/credentials/credentials.toml"},
		{"windows", map[string]string{"APPDATA": home + "/roaming"}, "", home + "/roaming/uv/credentials/credentials.toml"},
		{"windows", map[string]string{"APPDATA": home + "/roaming"}, "roaming/uv/data", home + "/roaming/uv/data/credentials/credentials.toml"},
		{"linux", map[string]string{"UV_CREDENTIALS_DIR": "/c"}, "", "/c/credentials.toml"},
	} {
		if tc.mk != "" {
			os.MkdirAll(filepath.Join(home, tc.mk), 0o755)
		}
		a := New(Options{Env: func(k string) string { return tc.env[k] }, Home: home, GOOS: tc.goos})
		if got := filepath.ToSlash(a.uvCredentialsFile()); got != filepath.ToSlash(tc.want) {
			t.Errorf("%s %v: %q, want %q", tc.goos, tc.env, got, tc.want)
		}
		if tc.mk != "" {
			os.RemoveAll(filepath.Join(home, strings.Split(tc.mk, "/")[0]))
		}
	}
}

// The keyring command on PATH runs with the arguments guget gives it, its
// output is read, and a slow one is stopped.
func TestKeyringCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as the keyring command")
	}
	bin := t.TempDir()
	script := "#!/bin/sh\nif [ \"$1\" = slow ]; then sleep 5; fi\nprintf '%s\\n' \"$*\"\n"
	if err := os.WriteFile(filepath.Join(bin, "keyring"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"PATH": bin}
	a := New(Options{Env: func(k string) string { return env[k] }, GOOS: runtime.GOOS})
	out, ok := a.keyringRun(context.Background(), "get", "svc", "alice")
	if !ok || string(out) != "get svc alice\n" {
		t.Errorf("keyring printed %q, %v", out, ok)
	}
	old := keyringTimeout
	keyringTimeout = 100 * time.Millisecond
	defer func() { keyringTimeout = old }()
	start := time.Now()
	if _, ok := a.keyringRun(context.Background(), "slow"); ok || time.Since(start) > 3*time.Second {
		t.Errorf("slow keyring: ok=%v after %v", ok, time.Since(start))
	}
	// No keyring on PATH: nothing runs.
	env["PATH"] = t.TempDir()
	if _, ok := New(Options{Env: func(k string) string { return env[k] }}).keyringRun(context.Background(), "get", "svc", "alice"); ok {
		t.Error("ran a keyring that is not on PATH")
	}
}

// A keyring answer is a secret: Assess's error for a refused index never
// carries it, and neither do warnings.
func TestKeyringAnswerStaysOut(t *testing.T) {
	refuse := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "nope", http.StatusUnauthorized) })
	dir := writeTree(t, map[string]string{"pyproject.toml": poetryCorp})
	kr := &fakeKeyring{answers: map[string]string{"--mode creds get https://corp.test/simple": "alice\ntop-secret\n"}}
	doer := twoIndexes(t, newWheelIndex(t, nil), refuse)
	a := New(Options{HTTP: doer, OSV: osv.New(osv.Options{HTTP: doer}), Env: noEnv, Home: filepath.Join(dir, "home"), GOOS: "linux", Keyring: kr.run})
	projects, warnings := a.Load(dir, []string{filepath.Join(dir, "pyproject.toml")})
	got := ecosystem.AssessAll(context.Background(), a, projects)
	out, _ := json.Marshal([]any{projects, got, warnings, a.Registries(projects[0])})
	if strings.Contains(string(out), "top-secret") {
		t.Errorf("output carries the keyring's answer: %s", out)
	}
}
