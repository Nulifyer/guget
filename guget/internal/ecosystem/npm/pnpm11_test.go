package npm

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
)

func TestPnpmMajorFromPackageManagerAndDevEngines(t *testing.T) {
	for _, tc := range []struct {
		manifest string
		want     int
	}{
		{`{"packageManager":"pnpm@10.4.0+sha512.abc"}`, 10},
		{`{"packageManager":"pnpm@11.0.0"}`, 11},
		{`{"devEngines":{"packageManager":{"name":"pnpm","version":"^10.2.0"}}}`, 10},
		{`{"devEngines":{"packageManager":[{"name":"yarn","version":"4"},{"name":"pnpm","version":">=11"}]}}`, 11},
		{`{"packageManager":"pnpm@9.15.0","devEngines":{"packageManager":{"name":"pnpm","version":"11"}}}`, 9},
		{`{"packageManager":"yarn@4.5.0"}`, 1 << 30},
		{`{}`, 1 << 30},
	} {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{"package.json": tc.manifest})
		if got := pnpmMajor(ecosystem.Project{Manifest: filepath.Join(dir, "package.json")}); got != tc.want {
			t.Errorf("%s: pnpmMajor = %d, want %d", tc.manifest, got, tc.want)
		}
	}
	// A member takes the pin of the workspace root, which may be known only
	// by its pnpm-workspace.yaml.
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"package.json":              `{"packageManager":"pnpm@10.1.0"}`,
		"pnpm-workspace.yaml":       "packages:\n  - packages/*\n",
		"packages/app/package.json": `{}`,
	})
	p := ecosystem.Project{Manifest: filepath.Join(root, "packages", "app", "package.json"), WorkspaceRoot: filepath.Join(root, "pnpm-workspace.yaml")}
	if got := pnpmMajor(p); got != 10 {
		t.Errorf("member: pnpmMajor = %d, want the root's 10", got)
	}
}

func TestPnpm11RegistriesFromWorkspaceFile(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"pnpm-workspace.yaml": `packages:
  - packages/*
registries:
  https://npm.corp.example/:
    serverType: artifactory
    scopes: ["@corp", "@corp-tools"]
    prefix: work
  https://mirror.example/npm/:
    scopes:
      - "@"
  https://flow.example/: {scopes: ['@flow'], prefix: fl}
  https://pypi.corp.example/simple/:
    ecosystem: pypi
    packages: ["@nope"]
namedRegistries:
  work: https://ignored.example/
  legacy: https://legacy.example/
`,
		"packages/app/package.json": `{}`,
	})
	c := newRegistryClient(Options{Home: t.TempDir(), Env: envMap(nil)})
	cfg := c.config(filepath.Join(root, "packages", "app"), flavorPnpm11)
	for name, want := range map[string]string{
		"@corp/ui":      "https://npm.corp.example/",
		"@corp-tools/x": "https://npm.corp.example/",
		"@flow/x":       "https://flow.example/",
		"left-pad":      "https://mirror.example/npm/",
		"@nope/x":       "https://mirror.example/npm/",
	} {
		if got := cfg.registryFor(name); got != want {
			t.Errorf("registryFor(%s) = %s, want %s", name, got, want)
		}
	}
	for prefix, want := range map[string]string{
		"work": "https://npm.corp.example/", "fl": "https://flow.example/", "legacy": "https://legacy.example/",
		"gh": "https://npm.pkg.github.com/", "npmjs": DefaultRegistry,
	} {
		if got := cfg.named[prefix]; got != want {
			t.Errorf("named %s = %s, want %s", prefix, got, want)
		}
	}

	// The older shape.
	writeFiles(t, root, map[string]string{"pnpm-workspace.yaml": "registries:\n  default: https://registry.npmjs.com\n  \"@corp\": https://npm.corp.example/\n"})
	c = newRegistryClient(Options{Home: t.TempDir(), Env: envMap(nil)})
	cfg = c.config(root, flavorPnpm11)
	if cfg.registry != DefaultRegistry || cfg.registryFor("@corp/x") != "https://npm.corp.example/" {
		t.Errorf("older shape: registry %s, @corp %s", cfg.registry, cfg.registryFor("@corp/x"))
	}
	if !strings.HasSuffix(cfg.origin["@corp"], "pnpm-workspace.yaml") {
		t.Errorf("origin of @corp = %q", cfg.origin["@corp"])
	}
}

// pnpm 11 reads only the workspace root's .npmrc, ignores npm_config_*
// variables, and takes pnpm_config_registry; a project pinned to pnpm 10
// keeps pnpm 10's rules.
func TestPnpm11IgnoresWhatPnpm11Ignores(t *testing.T) {
	files := map[string]string{
		"pnpm-workspace.yaml":       "packages:\n  - packages/*\n",
		".npmrc":                    "@root:registry=https://root.example/\n",
		"packages/app/package.json": `{"name":"app","dependencies":{"@member/x":"^1.0.0","@root/y":"^1.0.0"}}`,
		"packages/app/.npmrc":       "@member:registry=https://member.example/\n",
	}
	env := envMap(map[string]string{"npm_config_registry": "https://npm-env.example/"})

	root := t.TempDir()
	writeFiles(t, root, files)
	writeFiles(t, root, map[string]string{"package.json": `{"name":"r","packageManager":"pnpm@11.1.0"}`})
	a := New(Options{Home: t.TempDir(), Env: env})
	p := loadDir(t, a, root)["packages/app/package.json"]
	cfg := a.client.projectConfig(p)
	if cfg.registry != DefaultRegistry || cfg.registryFor("@member/x") != DefaultRegistry || cfg.registryFor("@root/y") != "https://root.example/" {
		t.Errorf("pnpm 11: registry %s, @member %s, @root %s", cfg.registry, cfg.registryFor("@member/x"), cfg.registryFor("@root/y"))
	}
	if cfg.gate.min != 24*time.Hour {
		t.Errorf("pnpm 11 default release age = %v, want a day", cfg.gate.min)
	}
	if inputs := p.Inputs; !slices.Contains(inputs, filepath.Join(root, ".npmrc")) || !slices.Contains(inputs, filepath.Join(root, "pnpm-workspace.yaml")) {
		t.Errorf("pnpm 11 inputs = %q", inputs)
	}

	a = New(Options{Home: t.TempDir(), Env: envMap(map[string]string{"npm_config_registry": "https://npm-env.example/", "pnpm_config_registry": "https://pnpm-env.example"})})
	if got := a.client.projectConfig(loadDir(t, a, root)["packages/app/package.json"]).registry; got != "https://pnpm-env.example/" {
		t.Errorf("pnpm_config_registry: registry = %s", got)
	}

	root = t.TempDir()
	writeFiles(t, root, files)
	writeFiles(t, root, map[string]string{"package.json": `{"name":"r","packageManager":"pnpm@10.4.0"}`})
	a = New(Options{Home: t.TempDir(), Env: env})
	cfg = a.client.projectConfig(loadDir(t, a, root)["packages/app/package.json"])
	if cfg.registry != "https://npm-env.example/" || cfg.registryFor("@member/x") != "https://member.example/" || cfg.gate.min != 0 {
		t.Errorf("pnpm 10: registry %s, @member %s, gate %v", cfg.registry, cfg.registryFor("@member/x"), cfg.gate.min)
	}
}

func TestPnpm11ReleaseAge(t *testing.T) {
	for _, tc := range []struct {
		yaml string
		env  map[string]string
		want time.Duration
	}{
		{"packages: []\n", nil, 24 * time.Hour},
		{"minimumReleaseAge: 0\n", nil, 0},
		{"minimumReleaseAge: 60\n", nil, time.Hour},
		{"minimumReleaseAge: 60\n", map[string]string{"pnpm_config_minimum_release_age": "120"}, 2 * time.Hour},
		{"minimumReleaseAge: 60\n", map[string]string{"npm_config_min_release_age": "5"}, time.Hour},
	} {
		root := t.TempDir()
		writeFiles(t, root, map[string]string{"pnpm-workspace.yaml": tc.yaml})
		cfg := newRegistryClient(Options{Home: t.TempDir(), Env: envMap(tc.env)}).config(root, flavorPnpm11)
		if cfg.gate.min != tc.want {
			t.Errorf("%q %v: gate = %v, want %v", tc.yaml, tc.env, cfg.gate.min, tc.want)
		}
	}
	// The global config.yaml sets it below pnpm-workspace.yaml.
	home, root := t.TempDir(), t.TempDir()
	writeFiles(t, home, map[string]string{".config/pnpm/config.yaml": "minimumReleaseAge: 30\nminimumReleaseAgeExclude: ['@corp/*']\n"})
	cfg := newRegistryClient(Options{Home: home, Env: envMap(map[string]string{"XDG_CONFIG_HOME": filepath.Join(home, ".config")})}).config(root, flavorPnpm11)
	if cfg.gate.min != 30*time.Minute || !cfg.gate.exempt("@corp/x", "") {
		t.Errorf("global gate = %+v", cfg.gate)
	}
}

func TestPnpm11IgnoresPackageJSONOverrides(t *testing.T) {
	a, p := toolProject(t, "pnpm", map[string]string{
		"package.json":        `{"name":"p","pnpm":{"overrides":{"left-pad":"1.3.0"}},"dependencies":{"left-pad":"^1.0.0","zod":"^3.0.0"}}`,
		"pnpm-workspace.yaml": "overrides:\n  zod: 3.23.8\n",
	})
	if d := findDep(t, p, "dependencies", "left-pad"); d.Via != "" || d.EffectiveSpec != "^1.0.0" {
		t.Errorf("pnpm.overrides applied under pnpm 11: %+v", d)
	}
	if d := findDep(t, p, "dependencies", "zod"); d.Via != ecosystem.ViaOverride || d.EffectiveSpec != "3.23.8" {
		t.Errorf("pnpm-workspace.yaml override = %+v", d)
	}
	if _, changed := applyChange(t, a, p, "zod", "3.24.0"); len(changed) != 1 || changed[0] != "zod: 3.23.8 => zod: 3.24.0" {
		t.Errorf("zod changed %q", changed)
	}
}

// pnpm 11's auth files: ~/.npmrc, then <pnpm config>/auth.ini, then the
// workspace root's .npmrc, each winning over the one before; then
// pnpm_config_//host/ variables and _auth.
func TestPnpm11Credentials(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	conf := filepath.Join(home, "pnpm-config")
	writeFiles(t, home, map[string]string{
		".npmrc": "//user.example/:_authToken=${USER_TOKEN}\n//shared.example/:_authToken=from-user\n" +
			"//gh.example/:@org-a:_authToken=org-a\n//gh.example/:_authToken=fallback\n_authToken=unscoped\n",
		"pnpm-config/auth.ini":    "//shared.example/:_authToken=from-auth-ini\n//ini.example/:_auth=aW5pOnBhc3M=\n",
		"pnpm-config/config.yaml": "_auth:\n  https://json.example:\n    \"@\":\n      authToken: ${JSON_TOKEN}\n    \"@jo\":\n      authToken: jo-token\n",
	})
	writeFiles(t, root, map[string]string{
		"pnpm-workspace.yaml": "packages: []\n",
		".npmrc": "//shared.example/:_authToken=from-project\n//committed.example/:_authToken=${CI_TOKEN}\n" +
			"//literal.example/:_authToken=plain\n@evil:registry=https://evil.example/${CI_TOKEN}/\n",
	})
	env := map[string]string{
		"PNPM_CONFIG_HOME": conf, "USER_TOKEN": "user", "CI_TOKEN": "secret", "JSON_TOKEN": "json",
	}
	environ := []string{"pnpm_config_//env.example/:_authToken=from-env", "npm_config_//env.example/:_authToken=from-npm-env", "pnpm_config_registry=ignored-here"}
	c := newRegistryClient(Options{Home: home, Env: envMap(env), Environ: func() []string { return environ }})
	cfg := c.config(root, flavorPnpm11)
	for _, tc := range []struct{ registry, name, want string }{
		{"https://user.example/", "", "Bearer user"},
		{"https://shared.example/", "", "Bearer from-project"},
		{"https://ini.example/", "", "Basic aW5pOnBhc3M="},
		{"https://committed.example/", "", ""}, // ${VAR} in the committed .npmrc is not expanded
		{"https://literal.example/", "", "Bearer plain"},
		{"https://gh.example/", "@org-a/x", "Bearer org-a"},
		{"https://gh.example/", "@org-b/x", "Bearer fallback"},
		{"https://gh.example/", "", "Bearer fallback"},
		{DefaultRegistry, "", "Bearer unscoped"}, // an unscoped token belongs to its file's registry
		{"https://env.example/", "", "Bearer from-env"},
		{"https://json.example/", "", "Bearer json"},
		{"https://json.example/", "@jo/x", "Bearer jo-token"},
	} {
		if got := cfg.authFor(tc.registry, tc.name); got != tc.want {
			t.Errorf("authFor(%s, %q) = %q, want %q", tc.registry, tc.name, got, tc.want)
		}
	}
	if got := cfg.registryFor("@evil/x"); strings.Contains(got, "secret") {
		t.Errorf("a committed registry URL expanded a variable: %s", got)
	}
	// _auth in config.yaml routes only where nothing else chose a registry.
	if cfg.registry != "https://json.example/" || cfg.registryFor("@jo/x") != "https://json.example/" {
		t.Errorf("_auth routes: registry %s, @jo %s", cfg.registry, cfg.registryFor("@jo/x"))
	}

	// pnpm_config__auth routes win over pnpm-workspace.yaml.
	writeFiles(t, root, map[string]string{"pnpm-workspace.yaml": "registries:\n  default: https://ws.example/\n"})
	env["pnpm_config__auth"] = `{"https://ci-proxy.example":{"@":{"authToken":"ci"}}}`
	c = newRegistryClient(Options{Home: home, Env: envMap(env)})
	if cfg := c.config(root, flavorPnpm11); cfg.registry != "https://ci-proxy.example/" || cfg.authorization(cfg.registry) != "Bearer ci" {
		t.Errorf("pnpm_config__auth: registry %s auth %q", cfg.registry, cfg.authorization(cfg.registry))
	}
	delete(env, "pnpm_config__auth")
	c = newRegistryClient(Options{Home: home, Env: envMap(env)})
	if got := c.config(root, flavorPnpm11).registry; got != "https://ws.example/" {
		t.Errorf("pnpm-workspace.yaml over config.yaml _auth: registry %s", got)
	}

	// npmrcAuthFile naming the project .npmrc trusts it.
	env["PNPM_CONFIG_NPMRC_AUTH_FILE"] = filepath.Join(root, ".npmrc")
	c = newRegistryClient(Options{Home: home, Env: envMap(env)})
	if got := c.config(root, flavorPnpm11).authorization("https://committed.example/"); got != "Bearer secret" {
		t.Errorf("trusted project .npmrc: %q", got)
	}
}

func TestPnpm11TokenHelper(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	writeFiles(t, home, map[string]string{
		".npmrc": "//helped.example/:tokenHelper=" + filepath.Join(home, "helper") + "\n" +
			"//helped.example/:_authToken=static\n" +
			"//failing.example/:tokenHelper=" + filepath.Join(home, "fails") + "\n" +
			"//relative.example/:tokenHelper=helper\n",
	})
	writeFiles(t, root, map[string]string{
		"pnpm-workspace.yaml": "packages: []\n",
		".npmrc":              "//project.example/:tokenHelper=" + filepath.Join(home, "helper") + "\n",
	})
	var runs atomic.Int32
	c := newRegistryClient(Options{Home: home, Env: envMap(nil)})
	c.runHelper = func(_ context.Context, program string) (string, error) {
		runs.Add(1)
		switch filepath.Base(program) {
		case "helper":
			return "fresh-token\n", nil
		default:
			return "", errors.New("exit status 1")
		}
	}
	cfg := c.config(root, flavorPnpm11)
	if runs.Load() != 0 {
		t.Fatal("a token helper ran before any request needed it")
	}
	if !cfg.hasCredential("https://helped.example/", "") || cfg.hasCredential("https://project.example/", "") || cfg.hasCredential("https://relative.example/", "") {
		t.Error("a helper counts as a credential only from a user-level file, with an absolute path")
	}
	if runs.Load() != 0 {
		t.Fatal("hasCredential ran a token helper")
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := cfg.authorization("https://helped.example/"); got != "Bearer fresh-token" {
				t.Errorf("helper auth = %q; a helper wins over a static token", got)
			}
		}()
	}
	wg.Wait()
	if runs.Load() != 1 {
		t.Errorf("helper ran %d times, want once", runs.Load())
	}
	if got := cfg.authorization("https://failing.example/"); got != "" || cfg.hasCredential("https://failing.example/", "") {
		t.Errorf("a failed helper is no credential: %q", got)
	}

	for out, want := range map[string]string{"abc": "Bearer abc", "Basic eHk6eg==\n": "Basic eHk6eg==", "Token abc": "Token abc", "  \n": ""} {
		h := &tokenHelper{path: "/x", run: func(context.Context, string) (string, error) { return out, nil }}
		if got := h.header(); got != want {
			t.Errorf("helper printing %q: header %q, want %q", out, got, want)
		}
	}
}

func TestRunTokenHelper(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "helper")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho token-from-script\necho noise >&2\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := runTokenHelper(context.Background(), script); err != nil || out != "token-from-script\n" {
		t.Errorf("runTokenHelper = %q, %v", out, err)
	}
	failing := filepath.Join(dir, "failing")
	if err := os.WriteFile(failing, []byte("#!/bin/sh\necho leaked-secret\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := runTokenHelper(context.Background(), failing); err == nil || out != "" || strings.Contains(err.Error(), "leaked-secret") {
		t.Errorf("failing helper = %q, %v; want an error that does not quote its output", out, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	slow := filepath.Join(dir, "slow")
	if err := os.WriteFile(slow, []byte("#!/bin/sh\nexec sleep 10\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := runTokenHelper(ctx, slow); err == nil || time.Since(start) > 5*time.Second {
		t.Errorf("slow helper: %v after %v", err, time.Since(start))
	}
}

// recordingRouter serves each host from its own handler and records every
// request as "host path".
type recordingRouter struct {
	mu       sync.Mutex
	seen     []string
	handlers map[string]http.Handler
}

func (r *recordingRouter) Do(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	r.seen = append(r.seen, req.URL.Host+" "+req.URL.RequestURI())
	h := r.handlers[req.URL.Host]
	r.mu.Unlock()
	if h == nil {
		return nil, errors.New("no route to " + req.URL.Host)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Result(), nil
}

func (r *recordingRouter) heard(host, fragment string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, s := range r.seen {
		unescaped, _ := url.PathUnescape(s)
		if strings.HasPrefix(s, host+" ") && strings.Contains(unescaped, fragment) {
			out = append(out, s)
		}
	}
	return out
}

// A scope pnpm-workspace.yaml routes to a private registry, and a package
// from a named registry, are asked of their registry alone: never of
// registry.npmjs.org, and never of OSV.
func TestPnpm11PrivateRoutesStayPrivate(t *testing.T) {
	doc := `{"dist-tags":{"latest":"2.1.0"},"versions":{"2.0.0":{},"2.1.0":{}}}`
	registry := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/-/") {
			http.NotFound(w, r) // no bulk advisories or search, as on many private registries
			return
		}
		io.WriteString(w, doc)
	})
	router := &recordingRouter{handlers: map[string]http.Handler{
		"registry.npmjs.org": registry, "npm.corp.example": registry, "npm.work.example": registry,
	}}
	client, asked := fakeOSV(t)
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"package.json": `{"name":"app","dependencies":{"@corp/secret":"^2.0.0","inner-lib":"work:^2.0.0","left-pad":"^2.0.0"}}`,
		"pnpm-workspace.yaml": `registries:
  https://npm.corp.example/:
    scopes: ["@corp"]
  https://npm.work.example/:
    prefix: work
`,
		"pnpm-lock.yaml": "lockfileVersion: '9.0'\nimporters:\n  .:\n    dependencies:\n      '@corp/secret':\n        specifier: ^2.0.0\n        version: 2.0.0\n" +
			"      inner-lib:\n        specifier: work:^2.0.0\n        version: 2.0.0\n      left-pad:\n        specifier: ^2.0.0\n        version: 2.0.0\n",
	})
	a := New(Options{HTTP: router, Home: t.TempDir(), Env: envMap(nil), OSV: client})
	p := loadDir(t, a, root)["package.json"]
	if p.Tool != "pnpm" {
		t.Fatalf("tool = %s", p.Tool)
	}
	if d := findDep(t, p, "dependencies", "inner-lib"); d.Source != "https://npm.work.example/" || d.EffectiveSpec != "^2.0.0" || d.Resolved != "2.0.0" || !d.Edit.Supported {
		t.Errorf("named-registry dependency = %+v", d)
	}
	if d := findDep(t, p, "dependencies", "@corp/secret"); d.Source != "https://npm.corp.example/" {
		t.Errorf("@corp/secret source = %s", d.Source)
	}
	results := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})[0]
	for _, name := range []string{"@corp/secret", "inner-lib", "left-pad"} {
		if got := depResult(t, p, results, name); got.Err != "" || latestFor(got) != "2.1.0" {
			t.Errorf("%s = %+v", name, got)
		}
	}
	for _, name := range []string{"@corp/secret", "inner-lib"} {
		if !ecosystem.Deliberate(depResult(t, p, results, name).AdvisoryErr) {
			t.Errorf("%s advisories should be skipped deliberately: %+v", name, depResult(t, p, results, name))
		}
	}
	ctx := context.Background()
	if _, err := a.Package(ctx, p, "inner-lib"); err != nil {
		t.Errorf("Package(inner-lib): %v", err)
	}
	if _, err := a.Package(ctx, p, "@corp/secret"); err != nil {
		t.Errorf("Package(@corp/secret): %v", err)
	}
	if _, err := a.Dependencies(ctx, p, "inner-lib", "2.0.0"); err != nil {
		t.Errorf("Dependencies(inner-lib): %v", err)
	}
	if _, err := a.Search(ctx, p, "@corp/secret", 5); err != nil {
		t.Errorf("Search(@corp/secret): %v", err)
	}
	for _, name := range []string{"corp", "secret", "inner-lib"} {
		if hits := router.heard("registry.npmjs.org", name); len(hits) > 0 {
			t.Errorf("%s reached the public registry: %q", name, hits)
		}
	}
	if len(router.heard("npm.corp.example", "@corp/secret")) == 0 || len(router.heard("npm.work.example", "inner-lib")) == 0 {
		t.Errorf("private registries were not asked: %q", router.seen)
	}
	for _, q := range asked() {
		if strings.Contains(q, "corp") || strings.Contains(q, "inner-lib") {
			t.Errorf("OSV was asked about %s", q)
		}
	}
	if got := asked(); !slices.Contains(got, "npm:left-pad@2.0.0") {
		t.Errorf("OSV heard %q; the public package should reach it, or this check is vacuous", got)
	}

	// The update keeps the named registry's prefix.
	if _, changed := applyChange(t, a, p, "inner-lib", "2.1.0"); len(changed) != 1 || !strings.Contains(changed[0], `"inner-lib":"work:^2.1.0"`) {
		t.Errorf("inner-lib changed %q", changed)
	}
	got := a.Registries(p)
	if !slices.ContainsFunc(got, func(r ecosystem.Registry) bool {
		return r.Name == "work" && r.Scope == "work:" && r.URL == "https://npm.work.example/"
	}) {
		t.Errorf("registries = %+v; want the named registry", got)
	}
}

// Under pnpm 10, a prefix that is not a known protocol names no registry
// package, so the name goes nowhere.
func TestUnknownProtocolIsNotARegistryPackage(t *testing.T) {
	_, p := toolProject(t, "pnpm", map[string]string{
		"package.json": `{"name":"p","packageManager":"pnpm@10.4.0","dependencies":{"inner-lib":"work:^2.0.0","j":"jsr:^1.0.0"}}`,
	})
	for _, name := range []string{"inner-lib", "j"} {
		if d := findDep(t, p, "dependencies", name); d.Source != "" || d.Edit.Supported {
			t.Errorf("%s = %+v", name, d)
		}
	}
}
