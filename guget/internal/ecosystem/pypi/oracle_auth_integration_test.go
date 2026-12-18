//go:build integration

package pypi

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
	"github.com/nulifyer/guget/internal/updates"
)

// pipReport runs pip install --dry-run --report on args and returns the
// version of each project it would install, by normalized name.
func pipReport(env []string, dir, python string, args ...string) (map[string]string, string, error) {
	argv := append([]string{python, "-m", "pip", "install", "--dry-run", "--quiet", "--no-deps", "--ignore-installed",
		"--no-input", "--report", "-"}, args...)
	out, err := runErr(env, dir, argv...)
	if err != nil {
		return nil, out, err
	}
	var rep struct {
		Install []struct {
			Metadata struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"metadata"`
		} `json:"install"`
	}
	if i := strings.IndexByte(out, '{'); i < 0 || json.Unmarshal([]byte(out[i:]), &rep) != nil {
		return nil, out, err
	}
	picks := map[string]string{}
	for _, in := range rep.Install {
		picks[normalize(in.Metadata.Name)] = in.Metadata.Version
	}
	return picks, out, nil
}

// uvCompile runs uv pip compile on a requirements file and returns its pins.
func uvCompile(env []string, dir, uv, file string, args ...string) (map[string]string, string, error) {
	argv := append([]string{uv, "pip", "compile", "--quiet", "--no-deps", "--no-header", "--no-annotate", file}, args...)
	out, err := runErr(env, dir, argv...)
	if err != nil {
		return nil, out, err
	}
	picks := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if name, version, ok := strings.Cut(strings.TrimSpace(line), "=="); ok {
			picks[normalize(name)] = version
		}
	}
	return picks, out, nil
}

// lockedVersion is the version a uv.lock or poetry.lock in dir gives name.
func lockedVersion(t *testing.T, dir, lockName, name string) string {
	t.Helper()
	path := filepath.Join(dir, lockName)
	l, err := parseTOMLLock(path, []byte(readFile(t, path)))
	if err != nil || len(l[normalize(name)]) != 1 {
		t.Fatalf("%s: %v", path, err)
	}
	return l[normalize(name)][0].version
}

// TestCredentialsMatchTheTools serves the oracle index behind basic auth
// and puts the credentials, for each case, where one tool reads them. The
// tool and guget must agree on the version with them, and both fail
// without them.
func TestCredentialsMatchTheTools(t *testing.T) {
	python := tool(t, "python3")
	uv := tool(t, "uv")
	index := oracleIndex(t)
	index.auth = fetch.BasicAuth("alice", "s3cret")
	srv := httptest.NewServer(index)
	defer srv.Close()
	plain := srv.URL + "/simple/"
	withUser := strings.Replace(plain, "://", "://alice:s3cret@", 1)
	host := hostOf(plain)
	netrc := "machine " + host + "\n  login alice\n  password s3cret\n"
	uvProject := "[project]\nname = \"demo\"\nversion = \"0.1.0\"\nrequires-python = \">=3.9\"\ndependencies = [\"requests>=2.31\"]\n\n" +
		"[[tool.uv.index]]\nname = \"corp.private\"\nurl = \"" + plain + "\"\ndefault = true\n"
	poetryProject := "[tool.poetry]\nname = \"demo\"\nversion = \"0.1.0\"\ndescription = \"\"\nauthors = [\"A <a@example.com>\"]\npackage-mode = false\n\n" +
		"[tool.poetry.dependencies]\npython = \"^3.9\"\nrequests = \">=2.31\"\n\n[[tool.poetry.source]]\nname = \"corp-private\"\nurl = \"" + plain + "\"\npriority = \"primary\"\n"

	type tc struct {
		name, tool string
		// manifest and its content; for "without" the credentials go.
		manifest, content, bare string
		creds                   map[string]string // files, under home
		env                     map[string]string // values may use @ for home
	}
	cases := []tc{
		{name: "pip url", tool: "pip", manifest: "requirements.txt",
			content: "--index-url " + withUser + "\nrequests>=2.31\n", bare: "--index-url " + plain + "\nrequests>=2.31\n"},
		{name: "uv url", tool: "uv", manifest: "requirements.txt",
			content: "--index-url " + withUser + "\nrequests>=2.31\n", bare: "--index-url " + plain + "\nrequests>=2.31\n"},
		{name: "pip netrc", tool: "pip", manifest: "requirements.txt", content: "--index-url " + plain + "\nrequests>=2.31\n",
			creds: map[string]string{"netrc": netrc}, env: map[string]string{"NETRC": "@/netrc"}},
		{name: "pip ~/.netrc", tool: "pip", manifest: "requirements.txt", content: "--index-url " + plain + "\nrequests>=2.31\n",
			creds: map[string]string{".netrc": netrc}},
		{name: "uv netrc", tool: "uv", manifest: "requirements.txt", content: "--index-url " + plain + "\nrequests>=2.31\n",
			creds: map[string]string{"netrc": netrc}, env: map[string]string{"NETRC": "@/netrc"}},
		{name: "uv lock netrc", tool: "uv lock", manifest: "pyproject.toml", content: uvProject,
			creds: map[string]string{"netrc": netrc}, env: map[string]string{"NETRC": "@/netrc"}},
		{name: "uv lock UV_INDEX", tool: "uv lock", manifest: "pyproject.toml", content: uvProject,
			env: map[string]string{"UV_INDEX_CORP_PRIVATE_USERNAME": "alice", "UV_INDEX_CORP_PRIVATE_PASSWORD": "s3cret"}},
		{name: "poetry env", tool: "poetry", manifest: "pyproject.toml", content: poetryProject,
			env: map[string]string{"POETRY_HTTP_BASIC_CORP_PRIVATE_USERNAME": "alice", "POETRY_HTTP_BASIC_CORP_PRIVATE_PASSWORD": "s3cret"}},
		{name: "poetry auth.toml", tool: "poetry", manifest: "pyproject.toml", content: poetryProject,
			creds: map[string]string{"poetry-config/auth.toml": "[http-basic.corp-private]\nusername = \"alice\"\npassword = \"s3cret\"\n"}},
		{name: "poetry config.toml", tool: "poetry", manifest: "pyproject.toml", content: poetryProject,
			creds: map[string]string{"poetry-config/config.toml": "[http-basic.corp-private]\nusername = \"alice\"\npassword = \"s3cret\"\n"}},
		{name: "poetry netrc", tool: "poetry", manifest: "pyproject.toml", content: poetryProject,
			creds: map[string]string{".netrc": netrc}},
	}
	for _, c := range cases {
		for _, with := range []bool{true, false} {
			t.Run(c.name+map[bool]string{true: "", false: " without"}[with], func(t *testing.T) {
				if c.tool == "poetry" {
					tool(t, "poetry")
				}
				home := t.TempDir()
				env := toolEnv(t, home, plain)
				gugetEnv := map[string]string{"POETRY_CONFIG_DIR": filepath.Join(home, "poetry-config")}
				content := c.content
				if with {
					for name, body := range c.creds {
						writeFile(t, filepath.Join(home, filepath.FromSlash(name)), body)
					}
					for k, v := range c.env {
						v = strings.Replace(v, "@", home, 1)
						env = append(env, k+"="+v)
						gugetEnv[k] = v
					}
				} else if c.bare != "" {
					content = c.bare
				}
				dir := filepath.Join(home, "work")
				manifest := filepath.Join(dir, c.manifest)
				writeFile(t, manifest, content)

				// What the tool picks for requests, or "" when it fails.
				var pick, out string
				var err error
				switch c.tool {
				case "pip":
					var picks map[string]string
					picks, out, err = pipReport(env, dir, python, "-r", manifest)
					pick = picks["requests"]
				case "uv":
					var picks map[string]string
					picks, out, err = uvCompile(env, dir, uv, manifest)
					pick = picks["requests"]
				case "uv lock":
					if out, err = runErr(env, dir, uv, "lock"); err == nil {
						pick = lockedVersion(t, dir, "uv.lock", "requests")
					}
				case "poetry":
					if out, err = runErr(env, dir, tool(t, "poetry"), "lock"); err == nil {
						pick = lockedVersion(t, dir, "poetry.lock", "requests")
					}
				}
				if with && (err != nil || pick == "") {
					t.Fatalf("%s failed with credentials: %v\n%s", c.tool, err, out)
				}
				if !with && err == nil {
					t.Fatalf("%s succeeded without credentials:\n%s", c.tool, out)
				}

				a := oracleAdapter(srv, home, gugetEnv)
				p := loadOne(t, a, manifest)
				r := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})[0][0]
				got := chosen(p.Dependencies[0].EffectiveSpec, r).Candidate
				t.Logf("%s: tool %q, guget %q %s", c.name, pick, got, r.Err)
				if with {
					if r.Err != "" || got != pick {
						t.Errorf("guget chose %q (%s); %s picks %q", got, r.Err, c.tool, pick)
					}
				} else if !strings.Contains(r.Err, "401 Unauthorized (credentials missing") {
					t.Errorf("guget without credentials: %+v", r)
				}
				for _, s := range []string{"s3cret", fetch.BasicAuth("alice", "s3cret")} {
					if strings.Contains(r.Err, s) {
						t.Errorf("error carries a secret: %s", r.Err)
					}
				}
			})
		}
	}
}

// TestIncludesMatchPip compares the requirements guget reads through -r
// and -c, and the versions updates.Choose picks for them, with what pip
// install --dry-run and uv pip compile select for the same files. u leaves
// the requirements (Info.UpdatePastSpec) but not the constraints, so its
// target is what the tools select when the requirements name no version
// and the constraints stay.
func TestIncludesMatchPip(t *testing.T) {
	python := tool(t, "python3")
	uv := tool(t, "uv")
	srv := httptest.NewServer(oracleIndex(t))
	defer srv.Close()
	home := t.TempDir()
	env := toolEnv(t, home, srv.URL+"/simple/")
	dir := filepath.Join(home, "work")
	files := map[string]string{
		"requirements.txt": "-r dev/requirements-dev.txt\n-c constraints/pins.txt\nrequests>=2.30\n",
		// An option in an included file applies to every file.
		"dev/requirements-dev.txt": "--requirement=../base.txt\npytest\n",
		"base.txt":                 "--index-url " + srv.URL + "/simple/\nFlask>=2\nrich\n",
		// Constraints narrow what is required; ruff is not.
		"constraints/pins.txt": "requests<2.32\nFlask<3\nruff<0.4.5\n-r more.txt\n",
		"constraints/more.txt": "pytest<8.1\n",
	}
	for name, body := range files {
		writeFile(t, filepath.Join(dir, filepath.FromSlash(name)), body)
	}
	top := filepath.Join(dir, "requirements.txt")
	pip, out, err := pipReport(env, dir, python, "-r", top)
	if err != nil {
		t.Fatalf("pip: %v\n%s", err, out)
	}
	uvPicks, out, err := uvCompile(env, dir, uv, top)
	if err != nil {
		t.Fatalf("uv: %v\n%s", err, out)
	}
	a := oracleAdapter(srv, home, nil)
	p := loadOne(t, a, top)
	results := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})[0]
	got := map[string]string{}
	for i, d := range p.Dependencies {
		if results[i].Err != "" {
			t.Fatalf("%s: %s", d.Name, results[i].Err)
		}
		got[normalize(d.Name)] = chosen(d.EffectiveSpec, results[i]).Candidate
	}
	t.Logf("pip %v\nuv %v\nguget %v", pip, uvPicks, got)
	for name, picks := range map[string]map[string]string{"pip": pip, "uv": uvPicks} {
		if len(picks) != len(got) {
			t.Errorf("%s installs %v; guget reads %v", name, picks, got)
		}
		for n, v := range picks {
			if got[n] != v {
				t.Errorf("%s: %s picks %s, guget wants %q", n, name, v, got[n])
			}
		}
	}
	// The same files with bare names: what u may reach.
	bare := filepath.Join(home, "bare")
	for name, body := range files {
		body = strings.NewReplacer("requests>=2.30", "requests", "Flask>=2", "Flask").Replace(body)
		writeFile(t, filepath.Join(bare, filepath.FromSlash(name)), body)
	}
	bareTop := filepath.Join(bare, "requirements.txt")
	pipBare, out, err := pipReport(env, bare, python, "-r", bareTop)
	if err != nil {
		t.Fatalf("pip, bare names: %v\n%s", err, out)
	}
	uvBare, out, err := uvCompile(env, bare, uv, bareTop)
	if err != nil {
		t.Fatalf("uv, bare names: %v\n%s", err, out)
	}
	u := map[string]string{}
	for i, d := range p.Dependencies {
		u[normalize(d.Name)] = updates.Choose(updates.Input{V: Versioning{}, Versions: results[i].Versions,
			Floors: []updates.Floor{{Spec: d.EffectiveSpec, Constraints: d.Constraints}}, PastSpec: a.Info().UpdatePastSpec}, updates.CompatibleStable).Candidate
	}
	for name, picks := range map[string]map[string]string{"pip": pipBare, "uv": uvBare} {
		for n, v := range picks {
			if u[n] != v {
				t.Errorf("%s: %s picks %s with bare names, u's target %q", n, name, v, u[n])
			}
		}
	}
	owners := map[string]string{"flask": "base.txt", "rich": "base.txt", "pytest": "requirements-dev.txt", "requests": "requirements.txt"}
	for _, d := range p.Dependencies {
		if want := owners[normalize(d.Name)]; filepath.Base(d.VersionOwner) != want {
			t.Errorf("%s is owned by %s, want %s", d.Name, d.VersionOwner, want)
		}
	}
}
