package pypi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

func TestParseNetrc(t *testing.T) {
	n := parseNetrc([]byte(`# a comment
machine corp.test login alice password s3cret
machine CORP2.test
  account bob
  password "with space\"quote"
macdef init
  machine evil.test login x password y

machine corp.test login carol password later
default login anon password guest
`))
	want := map[string][2]string{
		"corp.test":  {"carol", "later"},
		"corp2.test": {"bob", `with space"quote`},
	}
	if !reflect.DeepEqual(n.hosts, want) {
		t.Errorf("hosts = %v", n.hosts)
	}
	if n.def == nil || *n.def != [2]string{"anon", "guest"} {
		t.Errorf("default = %v", n.def)
	}
}

func TestEnvNames(t *testing.T) {
	for name, want := range map[string]string{"corp": "CORP", "corp-private": "CORP_PRIVATE", "My.Index_2": "MY_INDEX_2"} {
		if got := uvEnvName(name); got != want {
			t.Errorf("uvEnvName(%q) = %q, want %q", name, got, want)
		}
	}
	for name, want := range map[string]string{
		"corp":         "POETRY_HTTP_BASIC_CORP_USERNAME",
		"corp-private": "POETRY_HTTP_BASIC_CORP_PRIVATE_USERNAME",
		"my.repo":      "POETRY_HTTP_BASIC_MY.REPO_USERNAME",
	} {
		if got := poetryEnvName("http-basic", name, "username"); got != want {
			t.Errorf("poetryEnvName(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestPoetryConfigDir(t *testing.T) {
	cases := []struct {
		goos string
		env  map[string]string
		want string
	}{
		{"linux", nil, "/h/.config/pypoetry"},
		{"linux", map[string]string{"XDG_CONFIG_HOME": "/x"}, "/x/pypoetry"},
		{"darwin", nil, "/h/Library/Application Support/pypoetry"},
		{"windows", map[string]string{"APPDATA": "/appdata"}, "/appdata/pypoetry"},
		{"linux", map[string]string{"POETRY_CONFIG_DIR": "/p"}, "/p"},
	}
	for _, tc := range cases {
		a := New(Options{Env: func(k string) string { return tc.env[k] }, Home: "/h", GOOS: tc.goos})
		if got := filepath.ToSlash(a.poetryConfigDir()); got != tc.want {
			t.Errorf("%s %v: %q, want %q", tc.goos, tc.env, got, tc.want)
		}
	}
}

// authedIndex serves corpPackages on corp.test behind basic auth as alice,
// and pypi.org, which must never see an Authorization header.
func authedIndex(t *testing.T) ecosystem.HTTPDoer {
	private := newWheelIndex(t, corpPackages())
	private.auth = fetch.BasicAuth("alice", "s3cret")
	public := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h := r.Header.Get("Authorization"); h != "" {
			t.Errorf("pypi.org got Authorization %q for %s", h, r.URL)
		}
		newWheelIndex(t, nil).ServeHTTP(w, r)
	})
	return twoIndexes(t, public, private)
}

// credentialCases put alice's credentials for corp.test in each place a
// tool reads them. files without creds is the project alone.
var credentialCases = []struct {
	name     string
	manifest string
	files    map[string]string
	creds    map[string]string // files that hold the credentials
	env      map[string]string // variables that hold them
}{
	{
		name: "url", manifest: "requirements.txt",
		files: map[string]string{"requirements.txt": "--index-url https://${CORP_AUTH}@corp.test/simple\ncorp-utils>=1\n"},
		env:   map[string]string{"CORP_AUTH": "alice:s3cret"},
	},
	{
		name: "netrc", manifest: "requirements.txt",
		files: map[string]string{"requirements.txt": "--index-url https://corp.test/simple\ncorp-utils>=1\n"},
		creds: map[string]string{"home/.netrc": "machine corp.test\n  login alice\n  password s3cret\n"},
	},
	{
		name: "NETRC", manifest: "requirements.txt",
		files: map[string]string{"requirements.txt": "--index-url https://corp.test/simple\ncorp-utils>=1\n"},
		creds: map[string]string{"elsewhere/netrc": "default login alice password s3cret\n"},
		env:   map[string]string{"NETRC": "@/elsewhere/netrc"},
	},
	{
		name: "uv env", manifest: "pyproject.toml",
		files: map[string]string{
			"pyproject.toml": "[project]\nname = \"p\"\ndependencies = [\"corp-utils>=1\"]\n\n[[tool.uv.index]]\nname = \"corp-private\"\nurl = \"https://corp.test/simple\"\ndefault = true\n",
			"uv.lock":        "version = 1\n",
		},
		env: map[string]string{"UV_INDEX_CORP_PRIVATE_USERNAME": "alice", "UV_INDEX_CORP_PRIVATE_PASSWORD": "s3cret"},
	},
	{
		name: "poetry env", manifest: "pyproject.toml",
		files: map[string]string{"pyproject.toml": poetryCorp},
		env:   map[string]string{"POETRY_HTTP_BASIC_CORP_PRIVATE_USERNAME": "alice", "POETRY_HTTP_BASIC_CORP_PRIVATE_PASSWORD": "s3cret"},
	},
	{
		name: "poetry auth.toml", manifest: "pyproject.toml",
		files: map[string]string{"pyproject.toml": poetryCorp},
		creds: map[string]string{
			// auth.toml wins over config.toml, field by field.
			"home/.config/pypoetry/config.toml": "[http-basic.corp-private]\nusername = \"alice\"\npassword = \"stale\"\n",
			"home/.config/pypoetry/auth.toml":   "[http-basic.corp-private]\npassword = \"s3cret\"\n",
		},
	},
	{
		name: "poetry config.toml", manifest: "pyproject.toml",
		files: map[string]string{"pyproject.toml": poetryCorp},
		creds: map[string]string{"poetry-config/config.toml": "[http-basic.corp-private]\nusername = \"alice\"\npassword = \"stale\"\n"},
		// The environment wins over the files.
		env: map[string]string{"POETRY_CONFIG_DIR": "@/poetry-config", "POETRY_HTTP_BASIC_CORP_PRIVATE_PASSWORD": "s3cret"},
	},
}

const poetryCorp = "[tool.poetry]\nname = \"p\"\n[tool.poetry.dependencies]\ncorp-utils = \">=1\"\n\n[[tool.poetry.source]]\nname = \"corp-private\"\nurl = \"https://corp.test/simple\"\npriority = \"primary\"\n"

func TestCredentialSources(t *testing.T) {
	for _, tc := range credentialCases {
		for _, with := range []bool{true, false} {
			t.Run(tc.name+map[bool]string{true: "", false: " without"}[with], func(t *testing.T) {
				files := map[string]string{}
				for k, v := range tc.files {
					files[k] = v
				}
				env := map[string]string{}
				if with {
					for k, v := range tc.creds {
						files[k] = v
					}
				}
				dir := writeTree(t, files)
				if with {
					for k, v := range tc.env {
						env[k] = strings.Replace(v, "@", dir, 1)
					}
				}
				doer := authedIndex(t)
				a := New(Options{HTTP: doer, OSV: osv.New(osv.Options{HTTP: doer}), Env: func(k string) string { return env[k] },
					Home: filepath.Join(dir, "home"), SystemConfigDir: filepath.Join(dir, "etc"), GOOS: "linux"})
				manifest := filepath.Join(dir, tc.manifest)
				projects, warnings := a.Load(dir, []string{manifest})
				if len(warnings) > 0 || len(projects) != 1 {
					t.Fatalf("%d projects, warnings %v", len(projects), warnings)
				}
				p := projects[0]
				got := ecosystem.AssessAll(context.Background(), a, projects)[0][0]
				info, pkgErr := a.Package(context.Background(), p, "corp-utils")
				regs := a.Registries(p)
				var corp ecosystem.Registry
				for _, r := range regs {
					if r.URL == "https://corp.test/simple/" {
						corp = r
					}
				}
				if with {
					if got.Err != "" || wantedFor(projects[0].Dependencies[0].EffectiveSpec, got) != "1.0" {
						t.Errorf("Assess = %+v", got)
					}
					if pkgErr != nil || len(info.Versions) == 0 {
						t.Errorf("Package: %v", pkgErr)
					}
					if !corp.Authenticated {
						t.Errorf("registry %+v is not authenticated", corp)
					}
				} else {
					if !strings.Contains(got.Err, "(the index wants credentials, and none are set up for it)") {
						t.Errorf("Assess without credentials = %+v", got)
					}
					if pkgErr == nil {
						t.Error("Package found corp-utils without credentials")
					}
					if corp.URL == "" || corp.Authenticated {
						t.Errorf("registry %+v", corp)
					}
				}
				// No answer carries the credentials.
				out, _ := json.Marshal([]any{p, got, regs, info, errString(pkgErr)})
				for _, secret := range []string{"s3cret", "alice", "YWxpY2U6czNjcmV0"} {
					if strings.Contains(string(out), secret) {
						t.Errorf("output carries %q: %s", secret, out)
					}
				}
				if with && len(tc.creds) > 0 {
					for k := range tc.creds {
						if path := filepath.Join(dir, filepath.FromSlash(k)); !slices.Contains(p.Inputs, path) && filepath.Base(k) != "netrc" {
							t.Errorf("Inputs %v lack %s", p.Inputs, path)
						}
					}
				}
			})
		}
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// recordingHosts answers corp.test as an index whose files live on
// files.test, and records the Authorization header each host saw.
type recordingHosts struct {
	mu   sync.Mutex
	seen map[string][]string
}

func (h *recordingHosts) Do(req *http.Request) (*http.Response, error) {
	h.mu.Lock()
	h.seen[req.URL.Host] = append(h.seen[req.URL.Host], req.Header.Get("Authorization"))
	h.mu.Unlock()
	rec := httptest.NewRecorder()
	switch req.URL.Host {
	case "corp.test":
		rec.Header().Set("Content-Type", simpleJSON)
		rec.WriteString(`{"meta":{"api-version":"1.1"},"name":"corp-utils","files":[{"filename":"corp_utils-1.0-py3-none-any.whl","url":"https://files.test/corp_utils-1.0-py3-none-any.whl","hashes":{},"core-metadata":true}]}`)
	case "files.test":
		rec.WriteString("Metadata-Version: 2.1\nName: corp-utils\nVersion: 1.0\n")
	default:
		rec.WriteHeader(http.StatusNotFound)
	}
	resp := rec.Result()
	resp.Request = req
	return resp, nil
}

func TestNetrcStaysOnItsHost(t *testing.T) {
	for _, tc := range []struct {
		name, netrc string
		files       string // Authorization files.test should see
	}{
		{"default entry", "machine corp.test login alice password s3cret\ndefault login anon password guest\n", ""},
		{"files host entry", "machine corp.test login alice password s3cret\nmachine files.test login fred password f\n", fetch.BasicAuth("fred", "f")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeTree(t, map[string]string{"requirements.txt": "-i https://corp.test/simple\ncorp-utils\n", "home/.netrc": tc.netrc})
			h := &recordingHosts{seen: map[string][]string{}}
			a := New(Options{HTTP: h, Env: noEnv, Home: filepath.Join(dir, "home"), SystemConfigDir: filepath.Join(dir, "etc"), GOOS: "linux"})
			projects, _ := a.Load(dir, []string{filepath.Join(dir, "requirements.txt")})
			if _, err := a.Dependencies(context.Background(), projects[0], "corp-utils", "1.0"); err != nil {
				t.Fatal(err)
			}
			if want := []string{fetch.BasicAuth("alice", "s3cret")}; !reflect.DeepEqual(h.seen["corp.test"], want) {
				t.Errorf("corp.test saw %q", h.seen["corp.test"])
			}
			if want := []string{tc.files}; !reflect.DeepEqual(h.seen["files.test"], want) {
				t.Errorf("files.test saw %q, want %q", h.seen["files.test"], want)
			}
		})
	}
}

func TestURLCredentialsWinOverNetrc(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"requirements.txt": "-i https://alice:s3cret@corp.test/simple\ncorp-utils\n",
		"home/.netrc":      "machine corp.test login mallory password nope\n",
	})
	a := New(Options{Env: noEnv, Home: filepath.Join(dir, "home"), GOOS: "linux"})
	if _, warnings := a.Load(dir, []string{filepath.Join(dir, "requirements.txt")}); len(warnings) > 0 {
		t.Fatal(warnings)
	}
	if got := a.authorization(context.Background(), "https://corp.test/simple/"); got != fetch.BasicAuth("alice", "s3cret") {
		t.Errorf("authorization = %q", got)
	}
	// Another index on the host still gets the .netrc entry.
	if got := a.authorization(context.Background(), "https://corp.test/other/"); got != fetch.BasicAuth("mallory", "nope") {
		t.Errorf("netrc authorization = %q", got)
	}
}
