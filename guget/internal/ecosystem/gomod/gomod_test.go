package gomod

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// writeTree writes files (slash paths relative to dir) and returns dir.
func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func envOf(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func testAdapter(env map[string]string) *Adapter {
	return New(Options{Env: envOf(env)})
}

// offlineAdapter reaches no module proxy: an edit raises nothing.
func offlineAdapter() *Adapter {
	return testAdapter(map[string]string{"GOPROXY": "off"})
}

type depSummary struct {
	Name, Kind, Spec, Resolved, Source string
	Editable                           bool
	Reason                             string
}

func summarize(deps []ecosystem.Dependency) []depSummary {
	out := []depSummary{}
	for _, d := range deps {
		if d.Spec != d.EffectiveSpec {
			panic("EffectiveSpec differs from Spec for " + d.Name)
		}
		out = append(out, depSummary{d.Name, d.Kind, d.Spec, d.Resolved, d.Source, d.Edit.Supported, d.Edit.Reason})
	}
	return out
}

const standaloneMod = `// The service.
module example.com/svc

go 1.24.0

toolchain go1.24.2

tool golang.org/x/tools/cmd/stringer

require github.com/single/line v1.0.0

require (
	github.com/a/b v1.2.3
	"github.com/quoted/mod" "v0.4.0"
	example.com/local v0.1.0
	example.com/forked v1.5.0
	example.com/pinned v1.0.0
	golang.org/x/text v0.14.0 // indirect
	github.com/x/y/v2 v2.0.1-beta.1 // indirect; reason
	gopkg.in/yaml.v2 v2.4.0
)

exclude github.com/a/b v1.2.4

replace example.com/local => ../local

replace example.com/forked => github.com/me/forked v1.5.1

replace example.com/pinned v0.9.0 => example.com/pinned v0.9.1

retract v0.0.1
`

func TestLoadStandaloneModule(t *testing.T) {
	dir := writeTree(t, map[string]string{"go.mod": standaloneMod, "go.sum": ""})
	projects, warnings := testAdapter(nil).Load(dir, []string{filepath.Join(dir, "go.mod")})
	if len(warnings) != 0 {
		t.Fatalf("warnings: %v", warnings)
	}
	if len(projects) != 1 {
		t.Fatalf("got %d projects", len(projects))
	}
	p := projects[0]
	want := ecosystem.Project{
		Ecosystem: ecosystem.Go, Manifest: filepath.Join(dir, "go.mod"), Name: "example.com/svc", Tool: "go",
		Lockfile: filepath.Join(dir, "go.sum"), Platforms: []string{"go 1.24.0", "toolchain go1.24.2"},
	}
	got := p
	got.Dependencies, got.Inputs = nil, nil // Inputs: TestRolesAndInputs
	if !reflect.DeepEqual(got, want) {
		t.Errorf("project = %+v, want %+v", got, want)
	}
	proxy := "https://proxy.golang.org"
	wantDeps := []depSummary{
		{"github.com/single/line", "require", "v1.0.0", "v1.0.0", proxy, true, ""},
		{"github.com/a/b", "require", "v1.2.3", "v1.2.3", proxy, true, ""},
		{"github.com/quoted/mod", "require", "v0.4.0", "v0.4.0", proxy, true, ""},
		{"example.com/local", "require", "v0.1.0", "v0.1.0", "", false, "replaced by ../local"},
		{"example.com/forked", "require", "v1.5.0", "v1.5.0", "", false, "replaced by github.com/me/forked v1.5.1"},
		// The replace names another version, so it does not apply.
		{"example.com/pinned", "require", "v1.0.0", "v1.0.0", proxy, true, ""},
		{"golang.org/x/text", "indirect", "v0.14.0", "v0.14.0", proxy, true, ""},
		{"github.com/x/y/v2", "indirect", "v2.0.1-beta.1", "v2.0.1-beta.1", proxy, true, ""},
		{"gopkg.in/yaml.v2", "require", "v2.4.0", "v2.4.0", proxy, true, ""},
	}
	if g := summarize(p.Dependencies); !reflect.DeepEqual(g, wantDeps) {
		t.Errorf("deps:\n got %+v\nwant %+v", g, wantDeps)
	}
	for _, d := range p.Dependencies {
		if d.VersionOwner != p.Manifest {
			t.Errorf("%s VersionOwner = %s", d.Name, d.VersionOwner)
		}
	}
}

func TestLoadSourceFollowsGoEnvironment(t *testing.T) {
	mod := "module m\n\ngo 1.22\n\nrequire (\n\tcorp.example/lib v1.0.0\n\tgithub.com/pub/lib v1.0.0\n)\n"
	tests := []struct {
		name       string
		env        map[string]string
		proxy      string
		corp, pub  string
		corpReason string
	}{
		{name: "default", corp: "https://proxy.golang.org", pub: "https://proxy.golang.org"},
		{name: "goprivate", env: map[string]string{"GOPRIVATE": "corp.example"}, corp: "direct", pub: "https://proxy.golang.org", corpReason: "private module (GOPRIVATE); guget does not fetch it"},
		{name: "gonoproxy wins", env: map[string]string{"GOPRIVATE": "nothing.example", "GONOPROXY": "*.example"}, corp: "direct", pub: "https://proxy.golang.org", corpReason: "private module (GONOPROXY); guget does not fetch it"},
		{name: "direct ends the list", env: map[string]string{"GOPROXY": "direct,https://goproxy.io/"}, corp: "direct", pub: "direct", corpReason: "GOPROXY names no module proxy; guget asks module proxies only"},
		{name: "scheme-less entry", env: map[string]string{"GOPROXY": "goproxy.cn|direct"}, corp: "https://goproxy.cn", pub: "https://goproxy.cn"},
		{name: "direct only", env: map[string]string{"GOPROXY": "direct"}, corp: "direct", pub: "direct", corpReason: "GOPROXY names no module proxy; guget asks module proxies only"},
		{name: "off", env: map[string]string{"GOPROXY": "off"}, corp: "off", pub: "off", corpReason: "GOPROXY=off; guget asks module proxies only"},
		{name: "option overrides", env: map[string]string{"GOPROXY": "off"}, proxy: "http://127.0.0.1:1", corp: "http://127.0.0.1:1", pub: "http://127.0.0.1:1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeTree(t, map[string]string{"go.mod": mod})
			a := New(Options{Env: envOf(tt.env), Proxy: tt.proxy})
			projects, _ := a.Load(dir, []string{filepath.Join(dir, "go.mod")})
			deps := projects[0].Dependencies
			if deps[0].Source != tt.corp || deps[1].Source != tt.pub {
				t.Errorf("sources = %q, %q; want %q, %q", deps[0].Source, deps[1].Source, tt.corp, tt.pub)
			}
			if got := a.env.route("corp.example/lib").reason; got != tt.corpReason {
				t.Errorf("reason = %q, want %q", got, tt.corpReason)
			}
		})
	}
}

func TestGoEnvFile(t *testing.T) {
	dir := writeTree(t, map[string]string{"env": "GOPROXY=https://corp.example/proxy\nGOPRIVATE=corp.example\n"})
	a := New(Options{Env: envOf(map[string]string{"GOENV": filepath.Join(dir, "env"), "GOPRIVATE": "other.example"})})
	if r := a.env.route("github.com/x/y"); r.first() != "https://corp.example/proxy" {
		t.Errorf("proxy = %q", r.first())
	}
	// The environment wins over the file.
	if r := a.env.route("corp.example/lib"); r.first() == "" {
		t.Errorf("corp.example/lib should not be private: %+v", r)
	}
	if r := a.env.route("other.example/lib"); r.first() != "" {
		t.Errorf("other.example/lib should be private: %+v", r)
	}
}

// TestGoEnvLayers follows cmd/go/internal/cfg: the environment wins over
// the go env file, which wins over $GOROOT/go.env, even where it sets a key
// to nothing; GOROOT may come from the go env file.
func TestGoEnvLayers(t *testing.T) {
	goroot := writeTree(t, map[string]string{
		"go.env":           "# defaults\nGOPROXY=https://goroot.example\nGOSUMDB=sum.golang.org\nGOTOOLCHAIN=auto\nGOAUTH=netrc\n",
		"pkg/tool/keep.go": "",
	})
	user := writeTree(t, map[string]string{"env": "GOPROXY=https://user.example\nGOAUTH=\nGOROOT=" + goroot + "\n"})
	for _, tt := range []struct {
		name       string
		env        map[string]string
		key, value string
		origin     string
	}{
		{"go.env alone", map[string]string{"GOROOT": goroot}, "GOPROXY", "https://goroot.example", filepath.Join(goroot, "go.env")},
		{"go env file wins", map[string]string{"GOENV": filepath.Join(user, "env")}, "GOPROXY", "https://user.example", filepath.Join(user, "env")},
		{"empty in go env file wins", map[string]string{"GOENV": filepath.Join(user, "env")}, "GOAUTH", "", ""},
		{"go.env fills the rest", map[string]string{"GOENV": filepath.Join(user, "env")}, "GOSUMDB", "sum.golang.org", filepath.Join(goroot, "go.env")},
		{"environment wins", map[string]string{"GOENV": filepath.Join(user, "env"), "GOSUMDB": "off"}, "GOSUMDB", "off", "GOSUMDB"},
		{"no GOROOT", nil, "GOSUMDB", "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := New(Options{Env: envOf(tt.env)})
			if got := a.env.get(tt.key); got != tt.value {
				t.Errorf("get(%s) = %q, want %q", tt.key, got, tt.value)
			}
			if got := a.env.origin(tt.key); got != tt.origin {
				t.Errorf("origin(%s) = %q, want %q", tt.key, got, tt.origin)
			}
		})
	}
	a := New(Options{Env: envOf(map[string]string{"GOROOT": goroot})})
	dir := writeTree(t, map[string]string{"go.mod": "module m\n"})
	projects, _ := a.Load(dir, []string{filepath.Join(dir, "go.mod")})
	if !slices.Contains(projects[0].Inputs, filepath.Join(goroot, "go.env")) {
		t.Errorf("Inputs lack go.env: %q", projects[0].Inputs)
	}
}

// TestFindGOROOT finds GOROOT above the go command on PATH, through a
// symlink, as the go command finds its own.
func TestFindGOROOT(t *testing.T) {
	name := "go"
	if runtime.GOOS == "windows" {
		name = "go.exe"
	}
	goroot := writeTree(t, map[string]string{"bin/" + name: "", "pkg/tool/keep": ""})
	if err := os.Chmod(filepath.Join(goroot, "bin", name), 0o755); err != nil {
		t.Fatal(err)
	}
	link := t.TempDir()
	if err := os.Symlink(filepath.Join(goroot, "bin", name), filepath.Join(link, name)); err != nil {
		t.Skip("cannot make a symlink:", err)
	}
	t.Setenv("PATH", link)
	e := &goEnv{lookup: func(string) string { return "" }, realEnv: true}
	got, _ := filepath.EvalSymlinks(e.findGOROOT(""))
	want, _ := filepath.EvalSymlinks(goroot)
	if got != want {
		t.Errorf("findGOROOT = %q, want %q", got, want)
	}
}

func TestParseProxyList(t *testing.T) {
	for _, tt := range []struct {
		in   string
		want []proxySpec
		err  bool
	}{
		{in: "https://a.example,https://b.example|direct", want: []proxySpec{{"https://a.example", false}, {"https://b.example", true}, {"direct", false}}},
		{in: "a.example/go|off,https://never.example", want: []proxySpec{{"https://a.example/go", true}, {"off", false}}},
		{in: " , https://a.example/ ,", want: []proxySpec{{"https://a.example", false}}},
		{in: "direct,https://ignored.example", want: []proxySpec{{"direct", false}}},
		{in: "file:///srv/proxy", want: []proxySpec{{"file:///srv/proxy", false}}},
		{in: ",", err: true},
		{in: "bogus", err: true},
		{in: "ftp://a.example", err: true},
	} {
		got, err := parseProxyList(tt.in)
		if (err != nil) != tt.err || !reflect.DeepEqual(got, tt.want) {
			t.Errorf("parseProxyList(%q) = %+v, %v; want %+v, error %v", tt.in, got, err, tt.want, tt.err)
		}
	}
}
func TestLoadWorkspace(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"go.work": `go 1.23

use (
	.
	./packages/api
	./packages/worker // the worker
	./missing
)

replace github.com/pinned/dep v1.0.0 => github.com/pinned/dep v1.0.3

replace github.com/local/dep => ./third_party/dep
`,
		"go.work.sum": "",
		"go.mod":      "module example.com/root\n\ngo 1.23\n\nrequire example.com/api v0.0.0-00010101000000-000000000000\n",
		"packages/api/go.mod": `module example.com/api

go 1.23

require (
	github.com/pinned/dep v1.0.0
	github.com/local/dep v0.2.0
	github.com/other/dep v1.1.0
)
`,
		"packages/api/go.sum": "",
		"packages/worker/go.mod": `module example.com/worker

go 1.23

require example.com/api v0.1.0

replace github.com/other/dep => ../other
`,
		// A module the go.work does not use is standalone.
		"tools/go.mod": "module example.com/tools\n\ngo 1.23\n",
	})
	// The walk skips packages/, so only these reach Load; api is also
	// listed to check it is not loaded twice.
	files := []string{
		filepath.Join(dir, "go.work"),
		filepath.Join(dir, "go.mod"),
		filepath.Join(dir, "packages", "api", "go.mod"),
		filepath.Join(dir, "tools", "go.mod"),
	}
	projects, warnings := testAdapter(nil).Load(dir, files)
	if len(warnings) != 1 || !strings.Contains(warnings[0], "./missing") {
		t.Errorf("warnings = %v", warnings)
	}
	work := filepath.Join(dir, "go.work")
	type summary struct{ Manifest, Name, Lockfile, WorkspaceRoot string }
	var got []summary
	byName := map[string]ecosystem.Project{}
	for _, p := range projects {
		rel := func(s string) string {
			if s == "" {
				return ""
			}
			r, _ := filepath.Rel(dir, s)
			return filepath.ToSlash(r)
		}
		got = append(got, summary{rel(p.Manifest), p.Name, rel(p.Lockfile), rel(p.WorkspaceRoot)})
		byName[p.Name] = p
		if p.Tool != "go" || p.Ecosystem != ecosystem.Go {
			t.Errorf("%s: tool %q ecosystem %q", p.Name, p.Tool, p.Ecosystem)
		}
	}
	want := []summary{
		{"go.mod", "example.com/root", "", "go.work"},
		{"go.work", filepath.Base(dir), "go.work.sum", ""},
		{"packages/api/go.mod", "example.com/api", "packages/api/go.sum", "go.work"},
		{"packages/worker/go.mod", "example.com/worker", "", "go.work"},
		{"tools/go.mod", "example.com/tools", "", ""},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("projects:\n got %+v\nwant %+v", got, want)
	}

	proxy := "https://proxy.golang.org"
	if g, w := summarize(byName[filepath.Base(dir)].Dependencies), []depSummary{
		{"github.com/pinned/dep", "replace", "v1.0.3", "v1.0.3", proxy, true, ""},
		{"github.com/local/dep", "replace", "", "", "", false, "replaced by ./third_party/dep"},
	}; !reflect.DeepEqual(g, w) {
		t.Errorf("go.work deps:\n got %+v\nwant %+v", g, w)
	}
	if byName[filepath.Base(dir)].Dependencies[0].VersionOwner != work {
		t.Errorf("go.work replace owner = %s", byName[filepath.Base(dir)].Dependencies[0].VersionOwner)
	}
	if g, w := summarize(byName["example.com/api"].Dependencies), []depSummary{
		{"github.com/pinned/dep", "require", "v1.0.0", "v1.0.0", "", false, "replaced by github.com/pinned/dep v1.0.3 in go.work"},
		{"github.com/local/dep", "require", "v0.2.0", "v0.2.0", "", false, "replaced by ./third_party/dep in go.work"},
		{"github.com/other/dep", "require", "v1.1.0", "v1.1.0", proxy, true, ""},
	}; !reflect.DeepEqual(g, w) {
		t.Errorf("api deps:\n got %+v\nwant %+v", g, w)
	}
	for _, name := range []string{"example.com/root", "example.com/worker"} {
		dep := byName[name].Dependencies[0]
		if dep.Name != "example.com/api" || dep.Source != "" || dep.Edit.Supported || dep.Edit.Reason != "workspace module" {
			t.Errorf("%s: %+v", name, dep)
		}
	}
}

// A go.work that uses a directory without a go.mod is named by its workspace
// path, as other messages name files.
func TestLoadNamesTheGoWorkOfAMissingModuleByItsWorkspacePath(t *testing.T) {
	root := writeTree(t, map[string]string{"svc/go.work": "go 1.21\n\nuse ./gone\n"})
	_, warnings := testAdapter(nil).Load(root, []string{filepath.Join(root, "svc", "go.work")})
	if want := []string{"svc/go.work uses ./gone, which has no go.mod"}; !slices.Equal(warnings, want) {
		t.Errorf("warnings %q, want %q", warnings, want)
	}
}

func TestLoadBadFilesWarn(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"bad/go.mod":      "module x\n\nrequire github.com/a/b master\n",
		"garbled/go.mod":  "module x\nrequire (\n",
		"badwork/go.work": "use (\n",
		"ok/go.mod":       "module ok\n",
	})
	var files []string
	for _, f := range []string{"bad/go.mod", "garbled/go.mod", "badwork/go.work", "ok/go.mod", "gone/go.mod"} {
		files = append(files, filepath.Join(dir, filepath.FromSlash(f)))
	}
	projects, warnings := testAdapter(nil).Load(dir, files)
	if len(projects) != 1 || projects[0].Name != "ok" || projects[0].Dependencies == nil {
		t.Errorf("projects = %+v", projects)
	}
	if len(warnings) != 4 {
		t.Errorf("warnings = %q", warnings)
	}
}

func TestLoadRelativeFiles(t *testing.T) {
	dir := writeTree(t, map[string]string{"sub/go.mod": "module sub\n"})
	projects, warnings := testAdapter(nil).Load(dir, []string{"sub/go.mod"})
	if len(warnings) != 0 || len(projects) != 1 || projects[0].Manifest != filepath.Join(dir, "sub", "go.mod") {
		t.Errorf("projects = %+v, warnings = %v", projects, warnings)
	}
}

func TestWants(t *testing.T) {
	a := testAdapter(nil)
	for name, want := range map[string]bool{"go.mod": true, "go.work": true, "go.sum": false, "go.work.sum": false, "package.json": false} {
		if a.Wants(name) != want {
			t.Errorf("Wants(%q) = %v", name, !want)
		}
	}
	if a.ID() != ecosystem.Go {
		t.Errorf("ID = %q", a.ID())
	}
}

func TestVersioning(t *testing.T) {
	v := testAdapter(nil).Versioning()
	for _, tt := range []struct {
		a, b string
		c    int
		ok   bool
	}{
		{"v1.2.3", "v1.10.0", -1, true},
		{"v2.0.0+incompatible", "v1.9.9", 1, true},
		{"v1.0.0-rc.1", "v1.0.0", -1, true},
		{"v0.0.0-20230101000000-abcdefabcdef", "v0.0.1", -1, true},
		{"1.2.3", "v1.2.3", 0, false},
		{"v1.2.3", "latest", 0, false},
	} {
		c, ok := v.Compare(tt.a, tt.b)
		if ok != tt.ok || (ok && (c < 0) != (tt.c < 0)) || (ok && (c > 0) != (tt.c > 0)) {
			t.Errorf("Compare(%s, %s) = %d, %v", tt.a, tt.b, c, ok)
		}
	}
	if v.Floor("v1.2.3") != "v1.2.3" || v.Floor("master") != "" {
		t.Error("Floor")
	}
	if s, ok := v.Rewrite("v1.2.3", "v1.4.0"); !ok || s != "v1.4.0" {
		t.Error("Rewrite")
	}
}

func TestRefreshCommands(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"plain/go.mod": "", "plain/go.sum": "",
		"nosum/go.mod": "",
		"vend/go.mod":  "", "vend/go.sum": "", "vend/vendor/modules.txt": "",
		"ws/go.work": "", "ws/go.work.sum": "", "ws/vendor/modules.txt": "",
		"ws/m/go.mod": "", "ws/m/go.sum": "", "ws/m/vendor/modules.txt": "",
		"ws2/go.work": "", "ws2/m/go.mod": "", "ws2/m/go.sum": "",
	})
	p := func(rel string) string { return filepath.Join(dir, filepath.FromSlash(rel)) }
	cmd := func(rel string, argv ...string) string {
		return rel + ": " + strings.Join(argv, " ")
	}
	tests := []struct {
		name    string
		project ecosystem.Project
		want    []string // "dir: argv [| env]"
	}{
		{"module", ecosystem.Project{Manifest: p("plain/go.mod"), Lockfile: p("plain/go.sum")},
			[]string{cmd("plain", "go", "mod", "tidy")}},
		{"no go.sum", ecosystem.Project{Manifest: p("nosum/go.mod")}, nil},
		{"vendored module", ecosystem.Project{Manifest: p("vend/go.mod"), Lockfile: p("vend/go.sum")},
			[]string{cmd("vend", "go", "mod", "tidy"), cmd("vend", "go", "mod", "vendor")}},
		{"vendored member of vendored workspace", ecosystem.Project{Manifest: p("ws/m/go.mod"), Lockfile: p("ws/m/go.sum"), WorkspaceRoot: p("ws/go.work")},
			[]string{cmd("ws/m", "go", "mod", "tidy"), cmd("ws/m", "go", "mod", "vendor") + " | GOWORK=off", cmd("ws", "go", "work", "vendor")}},
		{"vendored workspace", ecosystem.Project{Manifest: p("ws/go.work"), Lockfile: p("ws/go.work.sum")},
			[]string{cmd("ws", "go", "work", "vendor")}},
		{"workspace", ecosystem.Project{Manifest: p("ws2/go.work")}, nil},
		{"member", ecosystem.Project{Manifest: p("ws2/m/go.mod"), Lockfile: p("ws2/m/go.sum"), WorkspaceRoot: p("ws2/go.work")},
			[]string{cmd("ws2/m", "go", "mod", "tidy")}},
	}
	a := testAdapter(nil)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			commands, ok := a.refreshCommands(tt.project, []int{0})
			if ok != (tt.want != nil) {
				t.Fatalf("ok = %v", ok)
			}
			var got []string
			for _, c := range commands {
				rel, _ := filepath.Rel(dir, c.Dir)
				s := cmd(filepath.ToSlash(rel), c.Argv...)
				if len(c.Env) == 0 || c.Env[0] != "GOTOOLCHAIN=local" {
					t.Errorf("%s: Env = %q", s, c.Env)
				} else if len(c.Env) > 1 {
					s += " | " + strings.Join(c.Env[1:], " ")
				}
				got = append(got, s)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

func TestRolesAndInputs(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"go.work":           "go 1.23\n\nuse (\n\t.\n\t./packages/b\n)\n\nreplace github.com/x/y v1.0.0 => github.com/x/y v1.0.1\n",
		"go.mod":            "module example.com/a\n\nrequire (\n\tgithub.com/d/d v1.0.0\n\tgithub.com/i/i v1.0.0 // indirect\n)\n",
		"packages/b/go.mod": "module example.com/b\n",
		"solo/go.mod":       "module solo\n",
		"env":               "GOPROXY=https://proxy.golang.org\n",
	})
	a := New(Options{Env: envOf(map[string]string{"GOENV": filepath.Join(dir, "env")})})
	projects, warnings := a.Load(dir, []string{filepath.Join(dir, "go.work"), filepath.Join(dir, "go.mod"), filepath.Join(dir, "solo", "go.mod")})
	if len(warnings) != 0 {
		t.Fatal(warnings)
	}
	byManifest := map[string]ecosystem.Project{}
	for _, p := range projects {
		rel, _ := filepath.Rel(dir, p.Manifest)
		byManifest[filepath.ToSlash(rel)] = p
	}
	roles := map[string]ecosystem.Role{}
	for _, d := range byManifest["go.mod"].Dependencies {
		roles[d.Name] = d.Role
		if d.Via != "" || d.VersionRef != "" {
			t.Errorf("%s: Via %q VersionRef %q", d.Name, d.Via, d.VersionRef)
		}
	}
	if roles["github.com/d/d"] != ecosystem.RoleRuntime || roles["github.com/i/i"] != ecosystem.RoleIndirect {
		t.Errorf("roles = %v", roles)
	}
	if r := byManifest["go.work"].Dependencies[0].Role; r != ecosystem.RoleRuntime {
		t.Errorf("go.work replace role = %q", r)
	}

	abs := func(rels ...string) []string {
		var out []string
		for _, r := range rels {
			out = append(out, filepath.Join(dir, filepath.FromSlash(r)))
		}
		return out
	}
	for manifest, want := range map[string][]string{
		"go.work":           abs("go.work", "go.work.sum", "go.mod", "packages/b/go.mod", "env"),
		"go.mod":            abs("go.mod", "go.sum", "go.work", "go.work.sum", "packages/b/go.mod", "env"),
		"packages/b/go.mod": abs("packages/b/go.mod", "packages/b/go.sum", "go.work", "go.work.sum", "go.mod", "env"),
		"solo/go.mod":       abs("solo/go.mod", "solo/go.sum", "env"),
	} {
		if got := byManifest[manifest].Inputs; !reflect.DeepEqual(got, want) {
			t.Errorf("%s Inputs:\n got %q\nwant %q", manifest, got, want)
		}
	}
}

func TestInfoAndPackageURL(t *testing.T) {
	info := testAdapter(nil).Info()
	if info.DisplayName != "Go" || !reflect.DeepEqual(info.Manifests, []string{"go.mod", "go.work"}) ||
		info.Registries["proxy.golang.org"] != "goproxy" {
		t.Errorf("Info = %+v", info)
	}
	for _, tt := range []struct {
		name string
		env  map[string]string
		dep  ecosystem.Dependency
		want string
	}{
		{"public", nil, ecosystem.Dependency{Name: "github.com/a/b", Source: "https://proxy.golang.org"}, "https://pkg.go.dev/github.com/a/b"},
		{"private", map[string]string{"GOPRIVATE": "github.com/a"}, ecosystem.Dependency{Name: "github.com/a/b", Source: "direct"}, ""},
		{"corporate proxy", map[string]string{"GOPROXY": "https://goproxy.corp.example"}, ecosystem.Dependency{Name: "github.com/a/b", Source: "https://goproxy.corp.example"}, ""},
		{"replaced", nil, ecosystem.Dependency{Name: "github.com/a/b"}, ""},
	} {
		if got := testAdapter(tt.env).PackageURL(tt.dep); got != tt.want {
			t.Errorf("%s: PackageURL = %q, want %q", tt.name, got, tt.want)
		}
	}
}
