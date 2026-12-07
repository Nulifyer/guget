//go:build integration

package npm

// Oracle tests: each package manager runs against a fake registry served
// from this process, fully offline, and guget's answer is compared with the
// tool's. They need npm, pnpm, yarn 1, and bun on PATH (pnpm and yarn
// through corepack, with pnpm already in corepack's cache) and, for yarn 4,
// GUGET_YARN_BERRY naming a yarn 4 release file (yarn-4.x.cjs, from
// https://repo.yarnpkg.com/<version>/packages/yarnpkg-cli/bin/yarn.js); each
// test skips when its tool is missing.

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
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/updates"
)

type fakeVersion struct {
	deps, opt, peer map[string]string
	deprecated      string
}

// oraclePackages is everything the fake registry serves.
var oraclePackages = map[string]map[string]fakeVersion{
	"left-pad":    {"1.0.0": {}, "1.1.0": {}, "1.3.0": {}, "2.0.0-beta.1": {}},
	"dep-a":       {"1.0.0": {deps: map[string]string{"dep-b": "^2.0.0"}}, "1.2.0": {deps: map[string]string{"dep-b": "^2.1.0"}}},
	"dep-b":       {"2.0.0": {}, "2.1.0": {}, "3.0.0": {}},
	"zeta":        {"1.0.0": {}},
	"alpha":       {"1.0.0": {}},
	"alpha_beta":  {"1.0.0": {}},
	"alpha-beta":  {"1.0.0": {}},
	"@corp/thing": {"1.0.0": {}, "1.5.0": {}},
	"mid":         {"1.0.0": {}},
	"with-peer":   {"1.0.0": {peer: map[string]string{"alpha": "^1.0.0"}}},
	"with-opt":    {"1.0.0": {opt: map[string]string{"mid": "^1.0.0"}}},
	// latest is tagged below the highest release.
	"tagged": {"1.0.0": {}, "1.1.0": {}, "1.2.0": {}},
	// The highest release is deprecated.
	"deprec": {"1.0.0": {}, "1.1.0": {}, "1.2.0": {deprecated: "broken, use 1.1.0"}},
}

var oracleLatest = map[string]string{"left-pad": "1.3.0", "tagged": "1.1.0"}

// startOracleRegistry serves oraclePackages: package documents and
// tarballs with real integrity hashes.
func startOracleRegistry(t *testing.T) string {
	t.Helper()
	docs := map[string][]byte{}
	tars := map[string][]byte{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.EscapedPath(), "/")
		p = strings.Replace(strings.Replace(p, "%2f", "/", 1), "%2F", "/", 1)
		if tb, ok := tars[p]; ok {
			w.Write(tb)
			return
		}
		if d, ok := docs[p]; ok {
			w.Header().Set("Content-Type", "application/json")
			w.Write(d)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	base := srv.URL + "/"
	for name, versions := range oraclePackages {
		vs := map[string]any{}
		times := map[string]string{"created": "2020-01-01T00:00:00.000Z", "modified": "2024-01-01T00:00:00.000Z"}
		latest := ""
		for version, v := range versions {
			manifest := map[string]any{"name": name, "version": version}
			if v.deps != nil {
				manifest["dependencies"] = v.deps
			}
			if v.opt != nil {
				manifest["optionalDependencies"] = v.opt
			}
			if v.peer != nil {
				manifest["peerDependencies"] = v.peer
			}
			tb := packageTarball(t, manifest)
			path := name + "/-/" + name[strings.LastIndex(name, "/")+1:] + "-" + version + ".tgz"
			tars[path] = tb
			s1, s5 := sha1.Sum(tb), sha512.Sum512(tb)
			manifest["dist"] = map[string]any{
				"tarball": base + path, "shasum": hex.EncodeToString(s1[:]),
				"integrity": "sha512-" + base64.StdEncoding.EncodeToString(s5[:]),
			}
			if v.deprecated != "" {
				manifest["deprecated"] = v.deprecated
			}
			vs[version] = manifest
			times[version] = "2021-01-01T00:00:00.000Z"
			if !strings.Contains(version, "-") && version > latest {
				latest = version
			}
		}
		if l, ok := oracleLatest[name]; ok {
			latest = l
		}
		doc, err := json.Marshal(map[string]any{"name": name, "dist-tags": map[string]string{"latest": latest}, "versions": vs, "time": times})
		if err != nil {
			t.Fatal(err)
		}
		docs[name] = doc
	}
	return base
}

func packageTarball(t *testing.T, manifest map[string]any) []byte {
	body, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	tw.WriteHeader(&tar.Header{Name: "package/package.json", Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
	tw.Write(body)
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

// toolEnv runs one package manager against the fake registry with a fake
// HOME and every cache inside the test's temporary directory.
type toolEnv struct {
	t     *testing.T
	tool  string // npm, pnpm, yarn (1.x), bun, or berry (yarn 4)
	reg   string
	berry string // the yarn 4 release file
	env   []string
}

var oracleTools = []string{"npm", "pnpm", "yarn", "bun", "berry"}

func newToolEnv(t *testing.T, tool, reg string) *toolEnv {
	t.Helper()
	e := &toolEnv{t: t, tool: tool, reg: reg}
	bin := tool
	if tool == "berry" {
		bin = "yarn"
		e.berry = os.Getenv("GUGET_YARN_BERRY")
		if e.berry == "" {
			t.Skip("GUGET_YARN_BERRY does not name a yarn 4 release file")
		}
		if _, err := os.Stat(e.berry); err != nil {
			t.Skipf("GUGET_YARN_BERRY: %v", err)
		}
	}
	if _, err := exec.LookPath(bin); err != nil {
		t.Skipf("%s is not installed", bin)
	}
	if tool != "bun" {
		if _, err := exec.LookPath("node"); err != nil {
			t.Skip("node is not installed")
		}
	}
	tmp := t.TempDir()
	corepack := os.Getenv("COREPACK_HOME")
	if corepack == "" {
		if home, err := os.UserHomeDir(); err == nil {
			// Corepack's cache of pnpm and yarn; read only.
			corepack = filepath.Join(home, ".cache", "node", "corepack")
		}
	}
	e.env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + filepath.Join(tmp, "home"),
		"npm_config_cache=" + filepath.Join(tmp, "cache", "npm"),
		"npm_config_update_notifier=false",
		"XDG_CACHE_HOME=" + filepath.Join(tmp, "cache"),
		"XDG_DATA_HOME=" + filepath.Join(tmp, "data"),
		"XDG_CONFIG_HOME=" + filepath.Join(tmp, "config"),
		"XDG_STATE_HOME=" + filepath.Join(tmp, "state"),
		"BUN_INSTALL_CACHE_DIR=" + filepath.Join(tmp, "cache", "bun"),
		"YARN_CACHE_FOLDER=" + filepath.Join(tmp, "cache", "yarn"),
		"YARN_ENABLE_TELEMETRY=0",
		"DO_NOT_TRACK=1",
		"COREPACK_HOME=" + corepack,
		"COREPACK_ENABLE_STRICT=0",
		"COREPACK_ENABLE_AUTO_PIN=0",
		"COREPACK_ENABLE_DOWNLOAD_PROMPT=0",
		"COREPACK_ENABLE_NETWORK=0",
	}
	if err := os.MkdirAll(filepath.Join(tmp, "home"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := e.run(tmp, bin, "--version"); err != nil {
		t.Skipf("%s does not run offline: %v\n%s", bin, err, out)
	}
	return e
}

func (e *toolEnv) run(dir string, argv ...string) (string, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = e.env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (e *toolEnv) must(dir string, argv ...string) string {
	e.t.Helper()
	out, err := e.run(dir, argv...)
	if err != nil {
		e.t.Fatalf("%s in %s: %v\n%s", strings.Join(argv, " "), dir, err, out)
	}
	return out
}

// configFiles point the tool at the fake registry. extra is appended to
// the file of the same name, or written when there is none.
func (e *toolEnv) configFiles(extra map[string]string) map[string]string {
	files := map[string]string{".npmrc": "registry=" + e.reg + "\n"}
	switch e.tool {
	case "bun":
		files["bunfig.toml"] = "[install]\nregistry = \"" + e.reg + "\"\n"
	case "berry":
		files[".yarnrc.yml"] = fmt.Sprintf("yarnPath: %q\nnpmRegistryServer: %q\nunsafeHttpWhitelist:\n  - \"127.0.0.1\"\nenableGlobalCache: false\nnodeLinker: node-modules\nenableTelemetry: false\n",
			e.berry, strings.TrimSuffix(e.reg, "/"))
		files["yarn.lock"] = ""
	}
	for name, content := range extra {
		files[name] += content
	}
	return files
}

func (e *toolEnv) install(dir string) {
	e.t.Helper()
	switch e.tool {
	case "npm":
		e.must(dir, "npm", "install", "--no-audit", "--no-fund", "--ignore-scripts")
	case "pnpm":
		e.must(dir, "pnpm", "install", "--ignore-scripts")
	case "yarn":
		e.must(dir, "yarn", "install", "--ignore-scripts", "--no-progress")
	case "bun":
		e.must(dir, "bun", "install", "--ignore-scripts")
	case "berry":
		e.must(dir, "yarn", "install", "--mode=skip-build")
	}
}

// frozen installs from the lockfile and fails if the lockfile does not
// match the manifests.
func (e *toolEnv) frozen(dir string) {
	e.t.Helper()
	switch e.tool {
	case "npm":
		e.must(dir, "npm", "ci", "--no-audit", "--no-fund", "--ignore-scripts")
	case "pnpm":
		e.must(dir, "pnpm", "install", "--frozen-lockfile", "--ignore-scripts")
	case "yarn":
		e.must(dir, "yarn", "install", "--frozen-lockfile", "--ignore-scripts", "--no-progress")
	case "bun":
		e.must(dir, "bun", "install", "--frozen-lockfile", "--ignore-scripts")
	case "berry":
		e.must(dir, "yarn", "install", "--immutable", "--mode=skip-build")
	}
}

// kindFlags are each tool's flags for a section. npm and pnpm leave a
// package where it is on a bare add; --save-prod moves it to dependencies.
var kindFlags = map[string]map[string]string{
	"npm":   {"dependencies": "--save-prod", "devDependencies": "--save-dev", "peerDependencies": "--save-peer", "optionalDependencies": "--save-optional"},
	"pnpm":  {"dependencies": "--save-prod", "devDependencies": "-D", "peerDependencies": "--save-peer", "optionalDependencies": "-O"},
	"yarn":  {"devDependencies": "-D", "peerDependencies": "-P", "optionalDependencies": "-O"},
	"bun":   {"devDependencies": "-d", "peerDependencies": "--peer", "optionalDependencies": "--optional"},
	"berry": {"devDependencies": "-D", "peerDependencies": "-P", "optionalDependencies": "-O"},
}

// add runs the tool's own add command: a bare package name, so the tool
// picks the version (its latest) and writes its save prefix.
func (e *toolEnv) add(root, member, pkg, kind string) (string, error) {
	var argv []string
	dir := filepath.Join(root, member)
	switch e.tool {
	case "npm":
		argv = []string{"npm", "install", pkg, "--no-audit", "--no-fund", "--ignore-scripts"}
		if member != "" {
			argv = append(argv, "-w", member)
			dir = root
		}
	case "pnpm":
		argv = []string{"pnpm", "add", pkg, "--ignore-scripts"}
	case "yarn":
		argv = []string{"yarn", "add", pkg, "--ignore-scripts", "--no-progress"}
		if member != "" {
			// yarn 1's add inside a member directory fails to hoist
			// ("expected workspace package to exist"); yarn workspace
			// is the documented form.
			argv = append([]string{"yarn", "workspace", filepath.Base(member)}, argv[1:]...)
			dir = root
		}
	case "bun":
		argv = []string{"bun", "add", pkg}
	case "berry":
		argv = []string{"yarn", "add", pkg}
	}
	if flag := kindFlags[e.tool][kind]; flag != "" {
		argv = append(argv, flag)
	}
	return e.run(dir, argv...)
}

func (e *toolEnv) remove(root, member, pkg string) (string, error) {
	var argv []string
	dir := filepath.Join(root, member)
	switch e.tool {
	case "npm":
		argv = []string{"npm", "uninstall", pkg, "--no-audit", "--no-fund", "--ignore-scripts"}
		if member != "" {
			argv = append(argv, "-w", member)
			dir = root
		}
	case "pnpm":
		argv = []string{"pnpm", "remove", pkg}
	case "yarn":
		argv = []string{"yarn", "remove", pkg, "--ignore-scripts", "--no-progress"}
	case "bun":
		argv = []string{"bun", "remove", pkg}
	case "berry":
		argv = []string{"yarn", "remove", pkg}
	}
	return e.run(dir, argv...)
}

// newProject writes files and the registry configuration to a new
// directory and installs it, so it has a lockfile.
func (e *toolEnv) newProject(files, extra map[string]string) string {
	e.t.Helper()
	dir := e.t.TempDir()
	all := e.configFiles(extra)
	for k, v := range files {
		all[k] = v
	}
	writeFiles(e.t, dir, all)
	e.install(dir)
	return dir
}

// copyProject copies dir without node_modules.
func copyProject(t *testing.T, dir string) string {
	t.Helper()
	dst := t.TempDir()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		if d.IsDir() {
			if d.Name() == "node_modules" || d.Name() == ".yarn" {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

func oracleAdapter(t *testing.T) *Adapter {
	return New(Options{Home: t.TempDir(), Env: func(string) string { return "" }})
}

// loadProject loads dir's workspace and returns the project whose manifest
// is member/package.json.
func loadProject(t *testing.T, a *Adapter, dir, member string) ecosystem.Project {
	t.Helper()
	files := []string{filepath.Join(dir, "package.json")}
	if _, err := os.Stat(filepath.Join(dir, "pnpm-workspace.yaml")); err == nil {
		files = append(files, filepath.Join(dir, "pnpm-workspace.yaml"))
	}
	projects, warnings := a.Load(dir, files)
	if len(warnings) > 0 {
		t.Fatal(warnings)
	}
	want := filepath.Join(dir, member, "package.json")
	for _, p := range projects {
		if p.Manifest == want {
			return p
		}
	}
	t.Fatalf("no project %s", want)
	return ecosystem.Project{}
}

func writeChanges(t *testing.T, changes []edit.Change) {
	t.Helper()
	for _, c := range changes {
		if err := os.WriteFile(c.Path, c.After, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// refreshAndFreeze runs guget's lockfile refresh for project, then a frozen
// install, which fails if the lockfile does not match the manifests.
func refreshAndFreeze(t *testing.T, e *toolEnv, a *Adapter, project ecosystem.Project, root string) {
	t.Helper()
	commands, ok := a.refreshCommands(project, nil)
	if !ok {
		t.Fatalf("no refresh command for %s", project.Lockfile)
	}
	for _, c := range commands {
		e.must(c.Dir, c.Argv...)
	}
	e.frozen(root)
}

func sameFiles(t *testing.T, toolDir, gugetDir string, files []string) {
	t.Helper()
	for _, f := range files {
		want, _ := os.ReadFile(filepath.Join(toolDir, f))
		got, _ := os.ReadFile(filepath.Join(gugetDir, f))
		if string(got) != string(want) {
			t.Errorf("%s differs\nguget:\n%s\ntool:\n%s", f, got, want)
		}
	}
}

// section is the names in one package.json section.
func section(t *testing.T, path, kind string) map[string]string {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(mustRead(t, path), &m); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	json.Unmarshal(m[kind], &out)
	return out
}

func oracleManifest(sections string) string {
	return "{\n  \"name\": \"p\",\n  \"version\": \"1.0.0\"" + sections + "\n}\n"
}

// workspaceFiles is a two-member workspace in the form each tool expects.
func workspaceFiles(tool string) map[string]string {
	ws, lib := ",\n  \"workspaces\": [\n    \"packages/*\"\n  ]", "*"
	files := map[string]string{}
	switch tool {
	case "pnpm":
		ws, lib = "", "workspace:*"
		files["pnpm-workspace.yaml"] = "packages:\n  - packages/*\n"
	case "bun", "berry":
		lib = "workspace:*"
	}
	files["package.json"] = "{\n  \"name\": \"root\",\n  \"version\": \"1.0.0\",\n  \"private\": true" + ws + `,
  "dependencies": {
    "dep-a": "^1.0.0",
    "dep-b": "^3.0.0",
    "with-opt": "^1.0.0",
    "with-peer": "^1.0.0"
  },
  "devDependencies": {
    "left-pad": "^1.0.0"
  }
}
`
	files["packages/app/package.json"] = `{
  "name": "app",
  "version": "0.1.0",
  "dependencies": {
    "dep-a": "1.0.0",
    "lib": "` + lib + `"
  }
}
`
	files["packages/lib/package.json"] = `{
  "name": "lib",
  "version": "0.2.0",
  "dependencies": {
    "zeta": "^1.0.0"
  },
  "devDependencies": {
    "@corp/thing": "^1.0.0"
  }
}
`
	return files
}

type addCase struct {
	name    string
	files   func(tool string) map[string]string
	extra   map[string]map[string]string // per tool: config appended
	member  string
	pkg     string
	version string // the version the tool resolves for a bare add
	kind    string
	refuse  map[string]bool // tools whose add refuses (or ignores) this
	only    map[string]bool // run only for these tools
	compare []string        // files to compare; default package.json
}

func plain(s string) func(string) map[string]string {
	return func(string) map[string]string { return map[string]string{"package.json": s} }
}

var addCases = []addCase{
	{
		// npm sorts with localeCompare ("_" before "-"), the others by code
		// unit ("-" before "_").
		name: "sorted", pkg: "alpha_beta", version: "1.0.0", kind: "dependencies",
		files: plain(oracleManifest(",\n  \"dependencies\": {\n    \"alpha\": \"^1.0.0\",\n    \"alpha-beta\": \"^1.0.0\",\n    \"zeta\": \"^1.0.0\"\n  }")),
	},
	{
		name: "scoped first", pkg: "@corp/thing", version: "1.5.0", kind: "dependencies",
		files: plain(oracleManifest(",\n  \"dependencies\": {\n    \"alpha\": \"^1.0.0\"\n  }")),
	},
	{
		name: "new dev section", pkg: "left-pad", version: "1.3.0", kind: "devDependencies",
		files: plain(oracleManifest(",\n  \"dependencies\": {\n    \"zeta\": \"^1.0.0\"\n  }")),
	},
	{
		name: "peer", pkg: "alpha", version: "1.0.0", kind: "peerDependencies",
		files: plain(oracleManifest(",\n  \"dependencies\": {\n    \"zeta\": \"^1.0.0\"\n  }")),
	},
	{
		name: "optional", pkg: "mid", version: "1.0.0", kind: "optionalDependencies",
		files: plain(oracleManifest(",\n  \"dependencies\": {\n    \"zeta\": \"^1.0.0\"\n  }")),
	},
	{
		// npm and pnpm move the package with --save-prod; yarn 1 refuses;
		// yarn 4 and bun, which have no such flag, keep it in
		// devDependencies, which guget refuses rather than report an add
		// that did not happen.
		name: "move dev to prod", pkg: "left-pad", version: "1.3.0", kind: "dependencies",
		files:  plain(oracleManifest(",\n  \"dependencies\": {\n    \"zeta\": \"^1.0.0\"\n  },\n  \"devDependencies\": {\n    \"left-pad\": \"^1.0.0\"\n  }")),
		refuse: map[string]bool{"yarn": true, "berry": true, "bun": true},
	},
	{
		// Every tool that moves packages moves a dependency to dev.
		name: "move prod to dev", pkg: "zeta", version: "1.0.0", kind: "devDependencies",
		files:  plain(oracleManifest(",\n  \"dependencies\": {\n    \"alpha\": \"^1.0.0\",\n    \"zeta\": \"^1.0.0\"\n  }")),
		refuse: map[string]bool{"yarn": true, "berry": true},
	},
	{
		name: "save prefix setting", pkg: "alpha", version: "1.0.0", kind: "dependencies",
		files: func(tool string) map[string]string {
			files := map[string]string{"package.json": oracleManifest(",\n  \"dependencies\": {\n    \"zeta\": \"^1.0.0\"\n  }")}
			if tool == "pnpm" {
				files["pnpm-workspace.yaml"] = "savePrefix: '~'\n"
			}
			return files
		},
		extra: map[string]map[string]string{
			"npm":   {".npmrc": "save-exact=true\n"},
			"yarn":  {".yarnrc": "save-prefix \"~\"\n"},
			"bun":   {"bunfig.toml": "exact = true\n"},
			"berry": {".yarnrc.yml": "defaultSemverRangePrefix: \"~\"\n"},
		},
	},
	{
		name: "workspace member", pkg: "alpha", version: "1.0.0", kind: "dependencies", member: "packages/app",
		files: func(tool string) map[string]string {
			files := workspaceFiles(tool)
			if tool == "yarn" {
				// yarn 1's add fails its own hoisting check ("expected
				// workspace package to exist") while a member pins another
				// version of a package the root also uses.
				files["packages/app/package.json"] = strings.Replace(files["packages/app/package.json"], `"dep-a": "1.0.0"`, `"dep-a": "^1.0.0"`, 1)
			}
			return files
		},
		compare: []string{"package.json", "packages/app/package.json", "packages/lib/package.json"},
	},
	{
		// catalogMode prefer adds the new entry to the default catalog.
		name: "pnpm catalog prefer", pkg: "alpha", version: "1.0.0", kind: "dependencies", only: map[string]bool{"pnpm": true},
		files: func(string) map[string]string {
			return map[string]string{
				"package.json":        oracleManifest(",\n  \"dependencies\": {\n    \"zeta\": \"catalog:\"\n  }"),
				"pnpm-workspace.yaml": "catalogMode: prefer\n\ncatalog:\n  zeta: ^1.0.0\n",
			}
		},
		compare: []string{"package.json", "pnpm-workspace.yaml"},
	},
	{
		// A bare add uses an existing default catalog entry.
		name: "catalog entry", pkg: "mid", version: "1.0.0", kind: "dependencies", only: map[string]bool{"pnpm": true, "bun": true},
		files: func(tool string) map[string]string {
			if tool == "bun" {
				// bun reads catalogs only in a workspace root.
				return map[string]string{"package.json": "{\n  \"name\": \"p\",\n  \"version\": \"1.0.0\",\n  \"workspaces\": {\n    \"packages\": [\n      \"packages/*\"\n    ],\n    \"catalog\": {\n      \"mid\": \"^1.0.0\",\n      \"zeta\": \"^1.0.0\"\n    }\n  },\n  \"dependencies\": {\n    \"zeta\": \"catalog:\"\n  }\n}\n"}
			}
			return map[string]string{
				"package.json":        oracleManifest(",\n  \"dependencies\": {\n    \"zeta\": \"catalog:\"\n  }"),
				"pnpm-workspace.yaml": "catalog:\n  mid: ^1.0.0\n  zeta: ^1.0.0\n",
			}
		},
		compare: []string{"package.json", "pnpm-workspace.yaml"},
	},
}

// TestAddMatchesTheTool runs each tool's bare add and guget's AddDependency
// with the version the tool resolved on copies of one installed project,
// and requires byte-identical manifests: same spec, same prefix, same
// section, same place in it. guget's lockfile refresh must then pass a
// frozen install.
func TestAddMatchesTheTool(t *testing.T) {
	reg := startOracleRegistry(t)
	for _, tool := range oracleTools {
		t.Run(tool, func(t *testing.T) {
			e := newToolEnv(t, tool, reg)
			for _, tc := range addCases {
				if tc.only != nil && !tc.only[tool] {
					continue
				}
				t.Run(tc.name, func(t *testing.T) {
					e.t = t
					base := e.newProject(tc.files(tool), tc.extra[tool])
					toolDir, gugetDir := copyProject(t, base), copyProject(t, base)
					compare := tc.compare
					if compare == nil {
						compare = []string{"package.json"}
					}

					out, toolErr := e.add(toolDir, tc.member, tc.pkg, tc.kind)
					a := oracleAdapter(t)
					p := loadProject(t, a, gugetDir, tc.member)
					changes, err := a.AddDependency(context.Background(), p, tc.pkg, tc.version, tc.kind)
					if tc.refuse[tool] {
						if err == nil {
							t.Fatalf("guget added %s; %s refuses or ignores it", tc.pkg, tool)
						}
						if toolErr == nil {
							if _, moved := section(t, filepath.Join(toolDir, tc.member, "package.json"), tc.kind)[tc.pkg]; moved {
								t.Fatalf("%s wrote %s to %s, guget refused: %v", tool, tc.pkg, tc.kind, err)
							}
						}
						t.Logf("guget: %v", err)
						return
					}
					if toolErr != nil {
						t.Fatalf("%s add: %v\n%s", tool, toolErr, out)
					}
					if err != nil {
						t.Fatal(err)
					}
					writeChanges(t, changes)
					sameFiles(t, toolDir, gugetDir, compare)
					refreshAndFreeze(t, e, a, p, gugetDir)
				})
			}
		})
	}
}

type removeCase struct {
	name   string
	files  func(tool string) map[string]string
	extra  map[string]map[string]string
	member string
	pkg    string
	kind   string
	only   map[string]bool
	// toolRefuses names tools whose remove refuses this, and why; guget's
	// result is then checked only by a frozen install.
	toolRefuses map[string]string
	compare     []string
}

var removeCases = []removeCase{
	{
		name: "middle entry", pkg: "mid", kind: "dependencies",
		files: plain(oracleManifest(",\n  \"dependencies\": {\n    \"alpha\": \"^1.0.0\",\n    \"mid\": \"^1.0.0\",\n    \"zeta\": \"^1.0.0\"\n  }")),
	},
	{
		// The section goes when it empties, except under yarn 1.
		name: "last dev entry", pkg: "left-pad", kind: "devDependencies",
		files: plain(oracleManifest(",\n  \"dependencies\": {\n    \"zeta\": \"^1.0.0\"\n  },\n  \"devDependencies\": {\n    \"left-pad\": \"^1.0.0\"\n  }")),
	},
	{
		// yarn 4 also drops the peerDependenciesMeta entry; npm keeps it.
		name: "peer with meta", pkg: "alpha", kind: "peerDependencies",
		files:       plain(oracleManifest(",\n  \"dependencies\": {\n    \"zeta\": \"^1.0.0\"\n  },\n  \"peerDependencies\": {\n    \"alpha\": \"^1.0.0\"\n  },\n  \"peerDependenciesMeta\": {\n    \"alpha\": {\n      \"optional\": true\n    }\n  }")),
		toolRefuses: map[string]string{"pnpm": "pnpm remove refuses a package declared only as a peer"},
	},
	{
		name: "workspace member", pkg: "dep-a", kind: "dependencies", member: "packages/app",
		files:   workspaceFiles,
		compare: []string{"package.json", "packages/app/package.json"},
	},
	{
		name: "pnpm catalog kept", pkg: "zeta", kind: "dependencies", only: map[string]bool{"pnpm": true},
		files: func(string) map[string]string {
			return map[string]string{
				"package.json":        oracleManifest(",\n  \"dependencies\": {\n    \"mid\": \"catalog:\",\n    \"zeta\": \"catalog:\"\n  }"),
				"pnpm-workspace.yaml": "catalog:\n  mid: ^1.0.0\n  zeta: ^1.0.0\n",
			}
		},
		compare: []string{"package.json", "pnpm-workspace.yaml"},
	},
	{
		name: "pnpm catalog pruned", pkg: "zeta", kind: "dependencies", only: map[string]bool{"pnpm": true},
		files: func(string) map[string]string {
			return map[string]string{
				"package.json":        oracleManifest(",\n  \"dependencies\": {\n    \"mid\": \"catalog:\",\n    \"zeta\": \"catalog:\"\n  }"),
				"pnpm-workspace.yaml": "cleanupUnusedCatalogs: true\n\ncatalog:\n  mid: ^1.0.0\n  zeta: ^1.0.0\n",
			}
		},
		compare: []string{"package.json", "pnpm-workspace.yaml"},
	},
	{
		name: "bun catalog kept", pkg: "zeta", kind: "dependencies", only: map[string]bool{"bun": true},
		files: plain("{\n  \"name\": \"p\",\n  \"version\": \"1.0.0\",\n  \"workspaces\": [\n    \"packages/*\"\n  ],\n  \"catalog\": {\n    \"mid\": \"^1.0.0\",\n    \"zeta\": \"^1.0.0\"\n  },\n  \"dependencies\": {\n    \"mid\": \"catalog:\",\n    \"zeta\": \"catalog:\"\n  }\n}\n"),
	},
}

// TestRemoveMatchesTheTool runs each tool's remove and guget's
// RemoveDependency on copies of one installed project and requires
// byte-identical manifests, then a frozen install after guget's refresh.
func TestRemoveMatchesTheTool(t *testing.T) {
	reg := startOracleRegistry(t)
	for _, tool := range oracleTools {
		t.Run(tool, func(t *testing.T) {
			e := newToolEnv(t, tool, reg)
			for _, tc := range removeCases {
				if tc.only != nil && !tc.only[tool] {
					continue
				}
				t.Run(tc.name, func(t *testing.T) {
					e.t = t
					base := e.newProject(tc.files(tool), tc.extra[tool])
					toolDir, gugetDir := copyProject(t, base), copyProject(t, base)
					compare := tc.compare
					if compare == nil {
						compare = []string{"package.json"}
					}
					out, toolErr := e.remove(toolDir, tc.member, tc.pkg)
					if why := tc.toolRefuses[tool]; why != "" {
						// guget removes it anyway; the result must still
						// install frozen.
						if toolErr == nil {
							t.Fatalf("%s removed it; expected: %s", tool, why)
						}
						t.Logf("%s refuses (%s); guget removes it", tool, why)
						compare = nil
					} else if toolErr != nil {
						t.Fatalf("%s remove: %v\n%s", tool, toolErr, out)
					}
					a := oracleAdapter(t)
					p := loadProject(t, a, gugetDir, tc.member)
					index := -1
					for i, d := range p.Dependencies {
						if d.Name == tc.pkg && d.Kind == tc.kind {
							index = i
						}
					}
					if index < 0 {
						t.Fatalf("no %s %s", tc.kind, tc.pkg)
					}
					changes, err := a.RemoveDependency(context.Background(), p, index)
					if err != nil {
						t.Fatal(err)
					}
					writeChanges(t, changes)
					sameFiles(t, toolDir, gugetDir, compare)
					refreshAndFreeze(t, e, a, p, gugetDir)
				})
			}
		})
	}
}

// TestUpdateVersionRefreshesAFrozenLockfile changes a range past what the
// lockfile holds and requires guget's refresh to produce a lockfile the
// tool accepts frozen, holding the new version.
func TestUpdateVersionRefreshesAFrozenLockfile(t *testing.T) {
	reg := startOracleRegistry(t)
	for _, tool := range oracleTools {
		t.Run(tool, func(t *testing.T) {
			e := newToolEnv(t, tool, reg)
			dir := e.newProject(workspaceFiles(tool), nil)
			a := oracleAdapter(t)
			for _, member := range []string{"", "packages/app"} {
				p := loadProject(t, a, dir, member)
				change, err := manifestChange(a.UpdateVersion(context.Background(), p, depIndex(t, p, "dep-a"), "1.2.0"))
				if err != nil {
					t.Fatal(err)
				}
				writeChanges(t, []edit.Change{change})
				refreshAndFreeze(t, e, a, p, dir)
			}
			for member, want := range map[string]string{"": "1.2.0", "packages/app": "1.2.0"} {
				p := loadProject(t, oracleAdapter(t), dir, member)
				if got := p.Dependencies[depIndex(t, p, "dep-a")].Resolved; got != want {
					t.Errorf("%s dep-a resolved %q after refresh, want %s", member, got, want)
				}
			}
		})
	}
}

// toolGraph is a dependency graph as a tool lists it: edges between
// name@version nodes and each project's direct dependencies.
type toolGraph struct {
	edges  map[string]map[string]bool
	direct map[string][]string // by project name
}

func newToolGraph() *toolGraph {
	return &toolGraph{edges: map[string]map[string]bool{}, direct: map[string][]string{}}
}

func (g *toolGraph) edge(from, to string) {
	if g.edges[from] == nil {
		g.edges[from] = map[string]bool{}
	}
	g.edges[from][to] = true
}

// render lists what project reaches in graphEdges' form.
func (g *toolGraph) render(project string) []string {
	var out []string
	seen := map[string]bool{}
	queue := append([]string{}, g.direct[project]...)
	for _, d := range queue {
		out = append(out, "* "+d)
	}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if seen[id] {
			continue
		}
		seen[id] = true
		for to := range g.edges[id] {
			out = append(out, id+" -> "+to)
			queue = append(queue, to)
		}
	}
	sort.Strings(out)
	return out
}

var workspaceVersions = map[string]string{"root": "1.0.0", "app": "0.1.0", "lib": "0.2.0"}

type npmLsNode struct {
	Version      string               `json:"version"`
	Dependencies map[string]npmLsNode `json:"dependencies"`
}

// npmLsGraph reads `npm ls --all --json`, which lists the workspaces among
// the root's dependencies and shows a deduplicated node without children.
func npmLsGraph(t *testing.T, out string) *toolGraph {
	var root npmLsNode
	if err := json.Unmarshal([]byte(out), &root); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	g := newToolGraph()
	var walk func(id string, deps map[string]npmLsNode)
	walk = func(id string, deps map[string]npmLsNode) {
		for name, n := range deps {
			child := name + "@" + n.Version
			g.edge(id, child)
			walk(child, n.Dependencies)
		}
	}
	for name, n := range root.Dependencies {
		id := name + "@" + n.Version
		if _, ws := workspaceVersions[name]; ws {
			for dep, d := range n.Dependencies {
				g.direct[name] = append(g.direct[name], dep+"@"+d.Version)
			}
		} else {
			g.direct["root"] = append(g.direct["root"], id)
		}
		walk(id, n.Dependencies)
	}
	return g
}

type pnpmListNode struct {
	Version              string                  `json:"version"`
	Dependencies         map[string]pnpmListNode `json:"dependencies"`
	DevDependencies      map[string]pnpmListNode `json:"devDependencies"`
	OptionalDependencies map[string]pnpmListNode `json:"optionalDependencies"`
}

// pnpmListGraph reads `pnpm list -r --depth Infinity --json`: one entry per
// importer, a workspace package as version "link:<path>".
func pnpmListGraph(t *testing.T, out string) *toolGraph {
	var importers []struct {
		Name string `json:"name"`
		pnpmListNode
	}
	if err := json.Unmarshal([]byte(out), &importers); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	g := newToolGraph()
	id := func(name string, n pnpmListNode) string {
		if strings.HasPrefix(n.Version, "link:") {
			return name + "@" + workspaceVersions[name]
		}
		return name + "@" + n.Version
	}
	var walk func(from string, n pnpmListNode)
	walk = func(from string, n pnpmListNode) {
		for _, deps := range []map[string]pnpmListNode{n.Dependencies, n.DevDependencies, n.OptionalDependencies} {
			for name, c := range deps {
				child := id(name, c)
				if from != "" {
					g.edge(from, child)
				}
				walk(child, c)
			}
		}
	}
	for _, imp := range importers {
		for _, deps := range []map[string]pnpmListNode{imp.Dependencies, imp.DevDependencies, imp.OptionalDependencies} {
			for name, c := range deps {
				g.direct[imp.Name] = append(g.direct[imp.Name], id(name, c))
			}
		}
		walk("", imp.pnpmListNode)
	}
	return g
}

// berryInfoGraph reads `yarn info -AR --json` (yarn 4): one line per
// locator with its resolved dependencies.
func berryInfoGraph(t *testing.T, out string) *toolGraph {
	type entry struct {
		Value    string `json:"value"`
		Children struct {
			Version      string `json:"Version"`
			Dependencies []struct {
				Locator string `json:"locator"`
			} `json:"Dependencies"`
		} `json:"children"`
	}
	id := func(locator string) (string, bool) {
		at := strings.Index(locator[1:], "@") + 1
		name, ref := locator[:at], locator[at+1:]
		if i := strings.LastIndex(ref, "#npm:"); i >= 0 {
			ref = ref[i+1:]
		}
		if strings.HasPrefix(ref, "workspace:") {
			return name + "@" + workspaceVersions[name], true
		}
		return name + "@" + strings.TrimPrefix(ref, "npm:"), false
	}
	g := newToolGraph()
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		var e entry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("%v\n%s", err, line)
		}
		from, ws := id(e.Value)
		name := from[:strings.LastIndex(from, "@")]
		for _, d := range e.Children.Dependencies {
			to, _ := id(d.Locator)
			if ws {
				g.direct[name] = append(g.direct[name], to)
			}
			g.edge(from, to)
		}
	}
	return g
}

// listedPackages reads the packages yarn 1 or bun lists: both print the
// hoisted node_modules tree, not who requires what, so only the set of
// installed name@version pairs is comparable.
func listedPackages(t *testing.T, tool, out string) []string {
	set := map[string]bool{}
	switch tool {
	case "yarn":
		type tree struct {
			Name     string `json:"name"`
			Shadow   bool   `json:"shadow"`
			Children []tree `json:"children"`
		}
		var walk func([]tree)
		walk = func(ts []tree) {
			for _, n := range ts {
				if !n.Shadow {
					set[n.Name] = true
				}
				walk(n.Children)
			}
		}
		for _, line := range strings.Split(out, "\n") {
			var msg struct {
				Type string `json:"type"`
				Data struct {
					Trees []tree `json:"trees"`
				} `json:"data"`
			}
			if json.Unmarshal([]byte(line), &msg) == nil && msg.Type == "tree" {
				walk(msg.Data.Trees)
			}
		}
	case "bun":
		for _, line := range strings.Split(out, "\n") {
			i := strings.Index(line, "── ")
			if i < 0 {
				continue
			}
			set[strings.TrimSpace(line[i+len("── "):])] = true
		}
	}
	var pkgs []string
	for id := range set {
		name := id[:strings.LastIndex(id, "@")]
		if _, ws := workspaceVersions[name]; !ws {
			pkgs = append(pkgs, id)
		}
	}
	sort.Strings(pkgs)
	return pkgs
}

// TestGraphMatchesTheTool installs the same workspace with each tool and
// compares guget's per-project graphs with the tool's own listing: every
// edge and direct dependency for npm, pnpm, and yarn 4, and the set of
// installed packages for yarn 1 and bun, whose listings show only the
// hoisted node_modules tree.
func TestGraphMatchesTheTool(t *testing.T) {
	reg := startOracleRegistry(t)
	for _, tool := range oracleTools {
		t.Run(tool, func(t *testing.T) {
			e := newToolEnv(t, tool, reg)
			dir := e.newProject(workspaceFiles(tool), nil)
			a := oracleAdapter(t)
			members := map[string]string{"root": "", "app": "packages/app", "lib": "packages/lib"}
			graphs := map[string]ecosystem.Graph{}
			for name, member := range members {
				g, err := a.Graph(context.Background(), loadProject(t, a, dir, member))
				if err != nil {
					t.Fatal(err)
				}
				graphs[name] = g
			}
			var listed *toolGraph
			switch tool {
			case "npm":
				listed = npmLsGraph(t, e.must(dir, "npm", "ls", "--all", "--json"))
			case "pnpm":
				listed = pnpmListGraph(t, e.must(dir, "pnpm", "list", "-r", "--depth", "Infinity", "--json"))
			case "berry":
				listed = berryInfoGraph(t, e.must(dir, "yarn", "info", "-AR", "--json"))
			}
			if listed != nil {
				for name, g := range graphs {
					got, want := graphEdges(g), listed.render(name)
					if strings.Join(got, "\n") != strings.Join(want, "\n") {
						t.Errorf("%s graph:\n%s\n%s lists:\n%s", name, strings.Join(got, "\n"), tool, strings.Join(want, "\n"))
					}
				}
				return
			}
			var out string
			if tool == "yarn" {
				out = e.must(dir, "yarn", "list", "--json", "--no-progress")
			} else {
				out = e.must(dir, "bun", "pm", "ls", "--all")
			}
			union := map[string]bool{}
			for _, g := range graphs {
				for _, n := range g.Nodes {
					if _, ws := workspaceVersions[n.Name]; !ws {
						union[n.Name+"@"+n.Version] = true
					}
				}
			}
			var got []string
			for id := range union {
				got = append(got, id)
			}
			sort.Strings(got)
			if want := listedPackages(t, tool, out); strings.Join(got, " ") != strings.Join(want, " ") {
				t.Errorf("guget's graphs hold %v\n%s installs %v", got, tool, want)
			}
		})
	}
}

// TestAssessMatchesNpmOutdated installs old exact versions, widens the
// ranges, and compares what updates.Choose offers from guget's assessment
// with npm outdated.
//
// u leaves the range (Info.UpdatePastSpec), so its native notion is npm
// outdated's latest: the latest tag, or a newer version the range itself
// allows, which npm update could install. a is capped by the latest tag,
// so it equals npm's latest.
//
// Inside the range, the choice that decides npm update's lockfile move is
// compared with wanted. npm picks wanted the way npm install does: the
// latest tag when the range allows it, a version that is not deprecated
// over one that is. guget's in-range choice takes the newest version the
// range allows instead, so wanted must be a listed version the range
// matches, and the choice may pass it only for one of those two
// preferences.
func TestAssessMatchesNpmOutdated(t *testing.T) {
	e := newToolEnv(t, "npm", startOracleRegistry(t))
	pins := map[string][2]string{
		"tagged":      {"1.0.0", "^1.0.0"},
		"deprec":      {"1.0.0", "^1.0.0"},
		"left-pad":    {"1.0.0", "^1.0.0"},
		"dep-b":       {"2.0.0", ">=2.0.0 <3"},
		"@corp/thing": {"1.0.0", "~1.0.0 || ^1.2.0"},
	}
	manifest := func(i int) string {
		var names []string
		for name := range pins {
			names = append(names, name)
		}
		sort.Strings(names)
		var lines []string
		for _, name := range names {
			lines = append(lines, fmt.Sprintf("    %q: %q", name, pins[name][i]))
		}
		return oracleManifest(",\n  \"dependencies\": {\n" + strings.Join(lines, ",\n") + "\n  }")
	}
	dir := e.newProject(map[string]string{"package.json": manifest(0)}, nil)
	writeFiles(t, dir, map[string]string{"package.json": manifest(1)})

	out, _ := e.run(dir, "npm", "outdated", "--json") // exits 1 when anything is outdated
	var outdated map[string]struct {
		Wanted string `json:"wanted"`
		Latest string `json:"latest"`
	}
	if err := json.Unmarshal([]byte(out), &outdated); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	a := oracleAdapter(t)
	p := loadProject(t, a, dir, "")
	results := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})[0]
	for i, dep := range p.Dependencies {
		want, ok := outdated[dep.Name]
		if !ok {
			t.Errorf("npm outdated does not list %s", dep.Name)
			continue
		}
		got := results[i]
		if got.Err != "" {
			t.Errorf("%s: %s", dep.Name, got.Err)
			continue
		}
		in := updates.Input{
			V:           Versioning{},
			Versions:    got.Versions,
			Floors:      []updates.Floor{{Version: dep.Resolved, Spec: dep.EffectiveSpec, Pinned: dep.Pinned, Held: dep.Held}},
			Recommended: got.Recommended,
		}
		o := updates.Choose(in, updates.CompatibleStable) // inside the range
		in.PastSpec = a.Info().UpdatePastSpec
		u := updates.Choose(in, updates.CompatibleStable)
		if o.Latest != want.Latest {
			t.Errorf("%s %s: guget's latest %q, npm outdated latest %q", dep.Name, dep.Spec, o.Latest, want.Latest)
		}
		if dep.Held {
			// A range narrowed on purpose holds u inside it, where npm's
			// wanted is: u chooses there as the in-range choice does.
			if u.Candidate != o.Candidate {
				t.Errorf("%s %s is pinned: u's target %q, the in-range choice %q (npm wants %q)", dep.Name, dep.Spec, u.Candidate, o.Candidate, want.Wanted)
			}
		} else if inRange, _ := (Versioning{}).Matches(dep.EffectiveSpec, u.Candidate); u.Candidate != want.Latest &&
			(!inRange || !ecosystem.Newer(Versioning{}, u.Candidate, want.Latest)) {
			t.Errorf("%s %s: u's target %q, npm outdated latest %q", dep.Name, dep.Spec, u.Candidate, want.Latest)
		}
		wanted := listed(got.Versions, want.Wanted)
		if m, _ := (Versioning{}).Matches(dep.EffectiveSpec, want.Wanted); wanted == nil || wanted.Unlisted || !m {
			t.Errorf("%s %s: npm wants %q, which guget does not list as a version the range matches", dep.Name, dep.Spec, want.Wanted)
			continue
		}
		switch candidate := listed(got.Versions, o.Candidate); {
		case candidate == nil || ecosystem.Newer(Versioning{}, want.Wanted, o.Candidate):
			t.Errorf("%s %s: guget offers %q, older than npm's wanted %q", dep.Name, dep.Spec, o.Candidate, want.Wanted)
		case o.Candidate != want.Wanted && want.Wanted != got.Recommended && candidate.Deprecated == "":
			t.Errorf("%s %s: guget offers %q, npm wants %q, which is neither the latest tag nor avoiding a deprecation",
				dep.Name, dep.Spec, o.Candidate, want.Wanted)
		}
	}
	t.Logf("%d dependencies agree with npm outdated", len(p.Dependencies))
}

// listed is the entry of versions for version, or nil.
func listed(versions []ecosystem.PublishedVersion, version string) *ecosystem.PublishedVersion {
	for i := range versions {
		if versions[i].Version == version {
			return &versions[i]
		}
	}
	return nil
}

// TestVersioningMatchesNodeSemver checks Floor against node-semver's
// minVersion and that Rewrite's result admits the new version, keeps the
// spec's operators, and has the new version as its floor at the spec's own
// precision ("1.x" becomes "2.x", floor 2.0.0), using the node-semver inside
// npm.
func TestVersioningMatchesNodeSemver(t *testing.T) {
	semverDir := npmSemverDir(t)
	specs := []string{
		"1.2.3", "^1.2.3", "~1.2.3", ">=1.2.3", "=1.2.3", "v1.2.3", "^0.0.1", "~0.1.0-beta.1", "^1.2.3-rc.1",
		">1.2.3", "<2", "1.x", "*", "^1.2", "~1", "^1.2.3 || ^2", "1.2.3 - 2", "latest", "workspace:*", "npm:x@1",
		"1.2.x", "~1.2", "1", "1.2", "1.*",
	}
	// A spec written to a major or a minor keeps that precision.
	partialMin := map[string]string{"1.x": "2.0.0", "~1": "2.0.0", "1": "2.0.0", "1.*": "2.0.0", "1.2.x": "2.4.0", "~1.2": "2.4.0", "1.2": "2.4.0"}
	type row struct {
		Spec      string `json:"spec"`
		Floor     string `json:"floor"`
		Rewritten string `json:"rewritten"`
	}
	v := Versioning{}
	var rows []row
	for _, s := range specs {
		r := row{Spec: s, Floor: v.Floor(s)}
		if out, ok := v.Rewrite(s, "2.4.6"); ok {
			r.Rewritten = out
		}
		rows = append(rows, r)
	}
	dir := t.TempDir()
	data, _ := json.Marshal(rows)
	writeFiles(t, dir, map[string]string{"rows.json": string(data), "check.cjs": `
const semver = require(process.argv[3])
const rows = JSON.parse(require('fs').readFileSync(process.argv[2], 'utf8'))
const out = rows.map(r => {
  let min = null
  try { const m = semver.minVersion(r.spec); min = m && m.version } catch (e) {}
  let rewritten = null
  if (r.rewritten) {
    const m = semver.minVersion(r.rewritten)
    rewritten = { min: m && m.version, sat: semver.satisfies('2.4.6', r.rewritten), sameOp: new semver.Range(r.rewritten).set.length === new semver.Range(r.spec).set.length }
  }
  return { min, rewritten }
})
console.log(JSON.stringify(out))
`})
	cmd := exec.Command("node", "check.cjs", "rows.json", semverDir)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	var results []struct {
		Min       *string `json:"min"`
		Rewritten *struct {
			Min    string `json:"min"`
			Sat    bool   `json:"sat"`
			SameOp bool   `json:"sameOp"`
		} `json:"rewritten"`
	}
	if err := json.Unmarshal(out, &results); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	floors := 0
	for i, r := range rows {
		res := results[i]
		if r.Floor != "" {
			floors++
			if res.Min == nil || *res.Min != strings.TrimPrefix(r.Floor, "v") {
				t.Errorf("Floor(%q) = %q, node-semver minVersion %v", r.Spec, r.Floor, res.Min)
			}
		}
		if r.Rewritten != "" {
			wantMin := "2.4.6"
			if m, ok := partialMin[r.Spec]; ok {
				wantMin = m
			}
			if res.Rewritten == nil || res.Rewritten.Min != wantMin || !res.Rewritten.Sat || !res.Rewritten.SameOp {
				t.Errorf("Rewrite(%q, 2.4.6) = %q: node-semver %+v", r.Spec, r.Rewritten, res.Rewritten)
			}
		}
	}
	t.Logf("%d specs, %d floors checked", len(specs), floors)
}

// npmSemverDir finds the node-semver inside the npm on PATH.
func npmSemverDir(t *testing.T) string {
	t.Helper()
	npm, err := exec.LookPath("npm")
	if err != nil {
		t.Skip("npm is not installed")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	var candidates []string
	if cli, err := filepath.EvalSymlinks(npm); err == nil {
		candidates = append(candidates,
			filepath.Join(filepath.Dir(filepath.Dir(cli)), "node_modules", "semver"),
			// Windows: npm.cmd sits beside the bundled node_modules\npm.
			filepath.Join(filepath.Dir(cli), "node_modules", "npm", "node_modules", "semver"))
	}
	if out, err := exec.Command(npm, "root", "-g", "--logs-max=0").Output(); err == nil {
		candidates = append(candidates, filepath.Join(strings.TrimSpace(string(out)), "npm", "node_modules", "semver"))
	}
	for _, dir := range candidates {
		if _, err := os.Stat(filepath.Join(dir, "package.json")); err == nil {
			return dir
		}
	}
	t.Fatalf("no node-semver inside npm (looked in %v)", candidates)
	return ""
}
