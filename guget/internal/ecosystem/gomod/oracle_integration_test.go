//go:build integration

package gomod

// These tests compare guget with the real go command on the same projects,
// against one fake module proxy (oracle_harness_integration_test.go). They
// skip when go is not on PATH.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/semver"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
	"github.com/nulifyer/guget/internal/edit"
)

// goMod is a go.mod for path at go version goVersion requiring reqs, each
// "path version".
func goMod(path, goVersion string, reqs ...string) string {
	s := "module " + path + "\n\ngo " + goVersion + "\n"
	if len(reqs) > 0 {
		s += "\nrequire (\n"
		for _, r := range reqs {
			s += "\t" + r + "\n"
		}
		s += ")\n"
	}
	return s
}

// goSource is a Go file of package name importing imports.
func goSource(name string, imports ...string) string {
	s := "package " + name + "\n"
	for _, imp := range imports {
		s += "\nimport _ \"" + imp + "\"\n"
	}
	return s
}

const (
	libPseudo      = "v1.3.2-0.20240110000000-abcdefabcdef"
	libOlderPseudo = "v1.3.2-0.20240105000000-abcdefabcdef"
	notagsPseudo   = "v0.0.0-20240102030405-abcdefabcdef"
)

// oracleModules is the module universe the oracle proxy serves.
func oracleModules() map[string]map[string]oracleVersion {
	simple := func(path string, day int, reqs ...string) oracleVersion {
		return ov(day, map[string]string{"go.mod": goMod(path, "1.21", reqs...), "p.go": goSource("p")})
	}
	lib := "example.com/lib"
	return map[string]map[string]oracleVersion{
		lib: {
			"v1.0.0":      simple(lib, 1),
			"v1.1.0":      simple(lib, 2),
			"v1.2.0-rc.1": simple(lib, 3),
			"v1.2.0":      simple(lib, 4),
			"v1.3.0":      simple(lib, 5),
			"v1.3.1":      ov(6, map[string]string{"go.mod": goMod(lib, "1.21") + "\nretract v1.3.0 // broken build\n", "p.go": goSource("p")}),
			libPseudo:     simple(lib, 10), // listed: the go command ignores it
			libOlderPseudo: {time: oracleEpoch.AddDate(0, 0, 9), unlisted: true,
				files: map[string]string{"go.mod": goMod(lib, "1.21"), "p.go": goSource("p")}},
		},
		lib + "/v2": {
			"v2.0.0": simple(lib+"/v2", 7),
			"v2.1.0": simple(lib+"/v2", 8),
		},
		// No version has a go.mod: the go command takes the +incompatible
		// tags as latest even from v1.
		"example.com/legacy": {
			"v1.0.0":              ov(1, map[string]string{"p.go": goSource("p")}),
			"v1.1.0":              ov(2, map[string]string{"p.go": goSource("p")}),
			"v2.0.0+incompatible": ov(3, map[string]string{"p.go": goSource("p")}),
		},
		"example.com/old": {
			"v1.0.0":              simple("example.com/old", 1),
			"v2.0.0+incompatible": ov(2, map[string]string{"p.go": goSource("p")}),
			"v3.1.0+incompatible": ov(3, map[string]string{"p.go": goSource("p")}),
		},
		"example.com/pre": {
			"v0.1.0-alpha.1": simple("example.com/pre", 1),
			"v0.1.0-beta.1":  simple("example.com/pre", 2),
		},
		"example.com/notags": {
			notagsPseudo: {time: oracleEpoch.AddDate(0, 0, 1), unlisted: true,
				files: map[string]string{"go.mod": goMod("example.com/notags", "1.21"), "p.go": goSource("p")}},
		},
		"example.com/deprecated": {
			"v1.0.0": simple("example.com/deprecated", 1),
			"v1.1.0": ov(2, map[string]string{"go.mod": "// Deprecated: use example.com/lib instead.\n" + goMod("example.com/deprecated", "1.21"), "p.go": goSource("p")}),
		},
		"example.com/needs": {
			"v1.0.0": ov(1, map[string]string{"go.mod": goMod("example.com/needs", "1.21", lib+" v1.1.0"), "p.go": goSource("p", lib)}),
			"v1.1.0": ov(2, map[string]string{"go.mod": goMod("example.com/needs", "1.21", lib+" v1.2.0"), "p.go": goSource("p", lib)}),
		},
		"example.com/chain": {
			"v1.0.0": ov(1, map[string]string{"go.mod": goMod("example.com/chain", "1.21", "example.com/needs v1.0.0"), "p.go": goSource("p", "example.com/needs")}),
		},
		"example.com/extra": {
			"v1.0.0": simple("example.com/extra", 1),
		},
		"example.com/fresh": {
			"v1.0.0": simple("example.com/fresh", 1),
			"v1.1.0": simple("example.com/fresh", 2),
		},
		// Graph modules: unpruned has no go line; repl v1.0.1 replaces
		// v1.0.0; excl requires a version the main module excludes.
		"example.com/unpruned": {
			"v1.0.0": ov(1, map[string]string{"go.mod": "module example.com/unpruned\n\nrequire example.com/chain v1.0.0\n", "p.go": goSource("p")}),
		},
		"example.com/repl": {
			"v1.0.0": simple("example.com/repl", 1, lib+" v1.0.0"),
			"v1.0.1": simple("example.com/repl", 2, lib+" v1.1.0", "example.com/extra v1.0.0"),
		},
		"example.com/excl": {
			"v1.0.0": simple("example.com/excl", 1, lib+" v1.2.0", "example.com/fresh v1.0.0", "example.com/fresh v1.1.0"),
		},
		"example.com/wsdep": {
			"v1.0.0": simple("example.com/wsdep", 1, lib+" v1.0.0"),
			"v1.1.0": simple("example.com/wsdep", 2, "example.com/needs v1.1.0"),
		},
		// pin's versions each require one version of another module, so
		// that minimal version selection orders two versions.
		"example.com/pin": {
			"v1.0.0": simple("example.com/pin", 1, lib+" v1.3.1"),
			"v1.1.0": simple("example.com/pin", 1, lib+" v1.1.0"),
			"v1.2.0": simple("example.com/pin", 1, lib+" v1.2.0"),
			"v1.3.0": simple("example.com/pin", 1, "example.com/old v1.0.0"),
			"v1.4.0": simple("example.com/pin", 1, "example.com/old v3.1.0+incompatible"),
		},
	}
}

// oracle is one oracle run: the proxy, the real go command, and a guget
// adapter that reads the same proxy.
type oracle struct {
	t    *testing.T
	tool *goTool
	a    *Adapter
	// run runs a command the way o.a does: with the go tool's environment.
	run func(context.Context, ecosystem.Command) ([]byte, error)
}

func newOracle(t *testing.T) *oracle {
	srv := newOracleProxy(t, oracleModules())
	g := newGoTool(t, srv.URL)
	o := &oracle{t: t, tool: g}
	o.run = func(ctx context.Context, c ecosystem.Command) ([]byte, error) {
		cmd := exec.CommandContext(ctx, c.Argv[0], c.Argv[1:]...)
		cmd.Dir = c.Dir
		cmd.Env = append(append([]string{}, g.env...), c.Env...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("%v: %s", err, stderr.String())
		}
		return out, nil
	}
	o.a = New(Options{
		HTTP: srv.Client(), Proxy: srv.URL, Env: envOf(map[string]string{}),
		OSV: oracleOSV(t),
		Run: o.run,
	})
	return o
}

// oracleOSV is an OSV client that fails the test when asked anything.
func oracleOSV(t *testing.T) *osv.Client {
	return osv.New(osv.Options{HTTP: doerFunc(func(*http.Request) (*http.Response, error) {
		t.Error("a module on a test proxy was sent to OSV")
		return nil, errors.New("no OSV in oracle tests")
	})})
}

// with is o reporting to t, for use in a subtest.
func (o *oracle) with(t *testing.T) *oracle {
	tool := *o.tool
	tool.t = t
	return &oracle{t: t, tool: &tool, a: o.a}
}

// project writes files into a new directory and loads its go.mod.
func (o *oracle) project(files map[string]string) (string, ecosystem.Project) {
	dir := writeTree(o.t, files)
	return dir, o.load(dir)
}

func (o *oracle) load(dir string) ecosystem.Project {
	o.t.Helper()
	projects, warnings := o.a.Load(dir, []string{filepath.Join(dir, "go.mod")})
	if len(warnings) > 0 || len(projects) != 1 {
		o.t.Fatalf("Load: %v %v", projects, warnings)
	}
	return projects[0]
}

// apply writes planned changes to disk.
func (o *oracle) apply(changes []edit.Change, err error) {
	o.t.Helper()
	if err != nil {
		o.t.Fatal(err)
	}
	for _, c := range changes {
		if err := os.WriteFile(c.Path, c.After, 0o644); err != nil {
			o.t.Fatal(err)
		}
	}
}

// refresh runs the project's refreshCommands as guget would: without the
// oracle's -mod=mod.
func (o *oracle) refresh(project ecosystem.Project, changed []int) {
	o.t.Helper()
	commands, ok := o.a.refreshCommands(project, changed)
	if !ok {
		o.t.Fatalf("refreshCommands(%s) = not ok", project.Manifest)
	}
	for _, c := range commands {
		o.t.Logf("refresh: %s %v", strings.Join(c.Argv, " "), c.Env)
		if out, err := o.tool.run(c.Dir, append([]string{"GOFLAGS=-modcacherw"}, c.Env...), c.Argv[1:]...); err != nil {
			o.t.Fatalf("%s: %v\n%s", strings.Join(c.Argv, " "), err, out)
		}
	}
}

// accepts checks that the go command builds dir, lists its packages and
// tests, and verifies its modules, with go.mod and go.sum read-only.
func (o *oracle) accepts(dir string) {
	o.t.Helper()
	readonly := []string{"GOFLAGS=-modcacherw -mod=readonly"}
	for _, args := range [][]string{{"build", "./..."}, {"list", "-deps", "-test", "./..."}, {"mod", "verify"}} {
		if out, err := o.tool.run(dir, readonly, args...); err != nil {
			o.t.Errorf("go %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
}

func indexByName(t *testing.T, project ecosystem.Project, name string) int {
	t.Helper()
	for i, d := range project.Dependencies {
		if d.Name == name {
			return i
		}
	}
	t.Fatalf("%s does not declare %s", project.Manifest, name)
	return -1
}

// goListModule is the part of `go list -m -json` the oracle compares.
type goListModule struct {
	Path       string
	Version    string
	Versions   []string
	Time       time.Time
	Main       bool
	Indirect   bool
	Update     *goListModule
	Retracted  []string
	Deprecated string
}

func (o *oracle) listModules(dir string, args ...string) []goListModule {
	o.t.Helper()
	out := o.tool.must(dir, append([]string{"list", "-m", "-json"}, args...)...)
	var mods []goListModule
	dec := json.NewDecoder(strings.NewReader(out))
	for dec.More() {
		var m goListModule
		if err := dec.Decode(&m); err != nil {
			o.t.Fatalf("go list output: %v\n%s", err, out)
		}
		mods = append(mods, m)
	}
	return mods
}

// TestOraclePackageVersions compares the versions Package lists, their
// order, times, retractions, and deprecations, and the version Search
// recommends, with `go list -m -versions` and `go list -m path@latest`.
func TestOraclePackageVersions(t *testing.T) {
	o := newOracle(t)
	dir, project := o.project(map[string]string{
		"go.mod":  goMod("example.com/app", "1.21") + "\nexclude example.com/fresh v1.1.0\n",
		"main.go": goSource("app"),
	})
	ctx := context.Background()
	for _, path := range []string{"example.com/lib", "example.com/lib/v2", "example.com/old", "example.com/pre",
		"example.com/deprecated", "example.com/needs", "example.com/notags", "example.com/fresh"} {
		t.Run(path, func(t *testing.T) {
			o := o.with(t)
			info, err := o.a.Package(ctx, project, path)
			if err != nil {
				t.Fatal(err)
			}
			var all, kept []string // oldest first, as go list prints them
			for i := len(info.Versions) - 1; i >= 0; i-- {
				v := info.Versions[i]
				all = append(all, v.Version)
				if v.Deprecated == "" {
					kept = append(kept, v.Version)
				}
				if v.Prerelease != (semver.Prerelease(v.Version) != "") {
					t.Errorf("%s Prerelease = %v", v.Version, v.Prerelease)
				}
			}
			withRetracted := o.listModules(dir, "-versions", "-retracted", path)[0].Versions
			without := o.listModules(dir, "-versions", path)[0].Versions
			latest := o.listModules(dir, path+"@latest")[0]
			t.Logf("guget %v; go list -versions -retracted %v; @latest %s", all, withRetracted, latest.Version)
			if path == "example.com/notags" {
				// The go command lists no versions of an untagged module;
				// guget offers the pseudo-version `go get` would pick.
				if len(withRetracted) != 0 || !reflect.DeepEqual(all, []string{latest.Version}) {
					t.Errorf("untagged: guget %v, go list %v, @latest %s", all, withRetracted, latest.Version)
				}
			} else {
				if !reflect.DeepEqual(all, withRetracted) {
					t.Errorf("versions with retracted:\nguget %v\ngo    %v", all, withRetracted)
				}
				if !reflect.DeepEqual(kept, without) {
					t.Errorf("versions without retracted:\nguget %v\ngo    %v", kept, without)
				}
			}
			for _, v := range info.Versions {
				m := o.listModules(dir, "-retracted", path+"@"+v.Version)[0]
				if !v.Published.Equal(m.Time) {
					t.Errorf("%s Published = %v, go says %v", v.Version, v.Published, m.Time)
				}
				want := ""
				if len(m.Retracted) > 0 {
					want = "retracted: " + strings.Join(m.Retracted, " ")
				}
				if v.Deprecated != want {
					t.Errorf("%s Deprecated = %q, want %q", v.Version, v.Deprecated, want)
				}
			}
			if deprecation := o.listModules(dir, "-u", path+"@"+latest.Version)[0].Deprecated; info.Deprecated != deprecation {
				t.Errorf("Deprecated = %q, go says %q", info.Deprecated, deprecation)
			}
			results, err := o.a.Search(ctx, project, path, 10)
			if err != nil || len(results) != 1 {
				t.Fatalf("Search = %v, %v", results, err)
			}
			if results[0].Latest != latest.Version {
				t.Errorf("Search Latest = %s, go @latest = %s", results[0].Latest, latest.Version)
			}
		})
	}
}

// TestOracleOrdering checks Versioning.Compare against minimal version
// selection: when the main module requires one version and a dependency
// another, the go command selects the higher, and so must Compare.
func TestOracleOrdering(t *testing.T) {
	o := newOracle(t)
	for _, tc := range []struct{ path, mine, pin, pinned string }{
		{"example.com/lib", libPseudo, "v1.0.0", "v1.3.1"},
		{"example.com/lib", "v1.2.0-rc.1", "v1.1.0", "v1.1.0"},
		{"example.com/lib", "v1.2.0-rc.1", "v1.2.0", "v1.2.0"},
		{"example.com/old", "v2.0.0+incompatible", "v1.3.0", "v1.0.0"},
		{"example.com/old", "v2.0.0+incompatible", "v1.4.0", "v3.1.0+incompatible"},
	} {
		t.Run(tc.mine+" vs "+tc.pinned, func(t *testing.T) {
			o := o.with(t)
			dir := writeTree(t, map[string]string{
				"go.mod":  goMod("example.com/app", "1.21", tc.path+" "+tc.mine, "example.com/pin "+tc.pin),
				"main.go": goSource("app"),
			})
			var selected string
			for _, m := range o.listModules(dir, "all") {
				if m.Path == tc.path {
					selected = m.Version
				}
			}
			c, ok := o.a.Versioning().Compare(tc.mine, tc.pinned)
			want := tc.mine
			if c < 0 {
				want = tc.pinned
			}
			if !ok || selected != want {
				t.Errorf("go selects %s; Compare(%s, %s) = %d, %v", selected, tc.mine, tc.pinned, c, ok)
			}
		})
	}
}

// TestOracleAssess compares Assess's Latest, retraction, and deprecation
// with `go list -m -u -retracted -json all`.
func TestOracleAssess(t *testing.T) {
	o := newOracle(t)
	for _, tc := range []struct {
		name string
		reqs []string
		tail string
	}{
		{"releases", []string{"example.com/lib v1.1.0", "example.com/old v2.0.0+incompatible", "example.com/deprecated v1.0.0", "example.com/lib/v2 v2.0.0"}, ""},
		{"retracted current", []string{"example.com/lib v1.3.0"}, ""},
		{"prerelease current", []string{"example.com/lib v1.2.0-rc.1", "example.com/pre v0.1.0-alpha.1"}, ""},
		{"pseudo current", []string{"example.com/lib " + libPseudo, "example.com/notags " + notagsPseudo}, ""},
		// A newer pseudo-version in @v/list is no update: the go command
		// ignores pseudo-versions there.
		{"older pseudo current", []string{"example.com/lib " + libOlderPseudo}, ""},
		{"incompatible available", []string{"example.com/old v1.0.0", "example.com/legacy v1.0.0"}, ""},
		{"excluded update", []string{"example.com/fresh v1.0.0"}, "\nexclude example.com/fresh v1.1.0\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := o.with(t)
			dir, project := o.project(map[string]string{
				"go.mod":  goMod("example.com/app", "1.21", tc.reqs...) + tc.tail,
				"main.go": goSource("app"),
			})
			got := ecosystem.AssessAll(context.Background(), o.a, []ecosystem.Project{project})[0]
			byPath := map[string]goListModule{}
			for _, m := range o.listModules(dir, "-u", "-retracted", "all") {
				byPath[m.Path] = m
			}
			for i, dep := range project.Dependencies {
				m, ok := byPath[dep.Name]
				if !ok {
					t.Errorf("go list has no %s", dep.Name)
					continue
				}
				res := got[i]
				if res.Err != "" {
					t.Errorf("%s: %s", dep.Name, res.Err)
					continue
				}
				want := m.Version
				if m.Update != nil {
					want = m.Update.Version
				}
				if latest := latestFor(dep.Resolved, res); latest != want {
					t.Errorf("%s %s: a = %s, go list -u says %s", dep.Name, dep.Resolved, latest, want)
				}
				// Matches is go get -u within the current major: the newest
				// listed version it accepts is go's update whenever that
				// update keeps the major and +incompatible status. The
				// candidates are the tagged versions and go's own update,
				// which is the proxy's @latest pseudo-version when no tag
				// reaches the current one.
				current := dep.Resolved
				best := current
				candidates := append(o.listModules(dir, "-versions", dep.Name)[0].Versions, want)
				for _, v := range candidates {
					if strings.Contains(tc.tail, "exclude "+dep.Name+" "+v+"\n") {
						continue
					}
					match, ok := o.a.Versioning().Matches(current, v)
					if !ok {
						t.Errorf("Matches(%s, %s) cannot judge", current, v)
					}
					if match && semver.Compare(v, best) > 0 {
						best = v
					}
				}
				sameLine := semver.Major(want) == semver.Major(current) &&
					(semver.Build(want) == "+incompatible") == (semver.Build(current) == "+incompatible")
				switch {
				case sameLine && best != want:
					t.Errorf("%s %s: newest version Matches accepts is %s, go list -u says %s", dep.Name, current, best, want)
				case !sameLine && (semver.Major(best) != semver.Major(current) || best == want):
					t.Errorf("%s %s: Matches left the major version: %s (go list -u says %s)", dep.Name, current, best, want)
				}
				wantDep := m.Deprecated
				if len(m.Retracted) > 0 {
					wantDep = "retracted: " + strings.Join(m.Retracted, " ")
				}
				if res.Deprecated != wantDep {
					t.Errorf("%s %s: Deprecated = %q, go says %q", dep.Name, dep.Resolved, res.Deprecated, wantDep)
				}
			}
		})
	}
}

// TestOracleGoListIncompatibleLatest checks a for modules guget asks the
// go command about (GUGET_GO_LIST) against `go list -m -u`: the go
// command's @latest decides whether +incompatible versions count.
func TestOracleGoListIncompatibleLatest(t *testing.T) {
	o := newOracle(t)
	// guget sees GOPROXY=direct and asks the go command, which reaches the
	// test proxy through its own environment.
	o.a = New(Options{Env: envOf(map[string]string{"GOPROXY": "direct", "GOSUMDB": "off"}), GoList: true,
		HTTP: doerFunc(func(r *http.Request) (*http.Response, error) {
			t.Errorf("guget fetched %s itself", r.URL)
			return nil, errors.New("no HTTP")
		}),
		OSV: oracleOSV(t), Run: o.run})
	dir, project := o.project(map[string]string{
		"go.mod":  goMod("example.com/app", "1.21", "example.com/old v1.0.0", "example.com/legacy v1.0.0", "example.com/lib v1.1.0"),
		"main.go": goSource("app"),
	})
	if len(project.Dependencies) != 3 {
		t.Fatalf("dependencies = %+v", project.Dependencies)
	}
	got := ecosystem.AssessAll(context.Background(), o.a, []ecosystem.Project{project})[0]
	byPath := map[string]goListModule{}
	for _, m := range o.listModules(dir, "-u", "all") {
		byPath[m.Path] = m
	}
	for i, dep := range project.Dependencies {
		res := got[i]
		if res.Err != "" || res.Source != sourceGoList {
			t.Errorf("%s: source %q, error %q", dep.Name, res.Source, res.Err)
			continue
		}
		m := byPath[dep.Name]
		want := m.Version
		if m.Update != nil {
			want = m.Update.Version
		}
		if latest := latestFor(dep.Resolved, res); latest != want {
			t.Errorf("%s %s: a = %s, go list -u says %s", dep.Name, dep.Resolved, latest, want)
		}
		t.Logf("%s %s: go list -u says %s", dep.Name, dep.Resolved, want)
	}
}

// requirements is a go.mod's requirements as "path version [indirect]",
// sorted: what the go command acts on, whatever the layout.
func requirements(t *testing.T, data string) []string {
	t.Helper()
	f, err := modfile.Parse("go.mod", []byte(data), nil)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range f.Require {
		s := r.Mod.Path + " " + r.Mod.Version
		if r.Indirect {
			s += " indirect"
		}
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// TestOracleAddDependency compares AddDependency with the go command's own
// way of adding a module the code imports, `go get` then `go mod tidy`, on
// identical copies of a tidy project. `go get` alone marks every module it
// adds // indirect, even an imported one, and puts it with the indirect
// requirements; `go mod tidy` then makes it direct and moves it to where the
// go command keeps direct requirements. guget writes that final line at
// once, so the go.mod files are equal byte for byte. The exception is a lone
// block mixing direct and indirect requirements, which the go command splits
// in two and guget leaves alone: there the requirements are compared.
func TestOracleAddDependency(t *testing.T) {
	o := newOracle(t)
	const add, version = "example.com/extra", "v1.0.0" // its only version, which tidy picks
	// needs requires lib, and chain requires needs, so they make real
	// indirect requirements.
	for _, tc := range []struct {
		name, gomod string
		imports     []string
		mixed       bool
	}{
		{"into the direct block", "module example.com/app\n\ngo 1.21\n\nrequire (\n\texample.com/deprecated v1.0.0\n\texample.com/needs v1.0.0\n)\n\nrequire example.com/lib v1.1.0 // indirect\n",
			[]string{"example.com/deprecated", "example.com/needs"}, false},
		{"end of the direct block", "module example.com/app\n\ngo 1.21\n\nrequire (\n\texample.com/chain v1.0.0\n\texample.com/deprecated v1.0.0\n)\n\nrequire (\n\texample.com/lib v1.1.0 // indirect\n\texample.com/needs v1.0.0 // indirect\n)\n",
			[]string{"example.com/chain", "example.com/deprecated"}, false},
		{"single direct line", "module example.com/app\n\ngo 1.21\n\nrequire example.com/needs v1.0.0\n\nrequire example.com/lib v1.1.0 // indirect\n",
			[]string{"example.com/needs"}, false},
		{"no requirements", "module example.com/app\n\ngo 1.21\n\nexclude example.com/lib v1.0.0\n", nil, false},
		{"commented block", "module example.com/app\n\ngo 1.21\n\n// Pinned for the build.\nrequire (\n\texample.com/deprecated v1.0.0\n\texample.com/needs v1.0.0\n)\n\nrequire example.com/lib v1.1.0 // indirect\n",
			[]string{"example.com/deprecated", "example.com/needs"}, false},
		{"commented line", "module example.com/app\n\ngo 1.21\n\nrequire example.com/lib v1.1.0 // the one we need\n\nexclude example.com/lib v1.0.0\n",
			[]string{"example.com/lib"}, false},
		{"go 1.27 two blocks", "module example.com/app\n\ngo 1.27\n\nrequire (\n\texample.com/needs v1.0.0\n\texample.com/old v2.0.0+incompatible\n)\n\nrequire example.com/lib v1.1.0 // indirect\n",
			[]string{"example.com/needs", "example.com/old"}, false},
		{"lone mixed block", "module example.com/app\n\ngo 1.21\n\nrequire (\n\texample.com/lib v1.1.0 // indirect\n\texample.com/needs v1.0.0\n)\n",
			[]string{"example.com/needs"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := o.with(t)
			files := map[string]string{"go.mod": tc.gomod, "app.go": goSource("app", tc.imports...)}
			gugetDir, project := o.project(files)
			goDir := writeTree(t, files)
			if !tc.mixed {
				o.tool.must(goDir, "mod", "tidy")
				if after := readFile(t, filepath.Join(goDir, "go.mod")); after != tc.gomod {
					t.Fatalf("the fixture is not tidy; go mod tidy writes:\n%s", after)
				}
			}
			getDir := copyDir(t, goDir)
			for _, dir := range []string{goDir, getDir} {
				if err := os.WriteFile(filepath.Join(dir, "add.go"), []byte(goSource("app", add)), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			// The go command adds a direct requirement itself when tidy
			// finds an import no requirement provides.
			o.tool.must(goDir, "mod", "tidy")
			o.tool.must(getDir, "get", add+"@"+version)
			o.tool.must(getDir, "mod", "tidy")

			o.apply(o.a.AddDependency(context.Background(), project, add, version, KindRequire))
			got := readFile(t, filepath.Join(gugetDir, "go.mod"))
			tidied, gotten := readFile(t, filepath.Join(goDir, "go.mod")), readFile(t, filepath.Join(getDir, "go.mod"))
			if g, w := requirements(t, got), requirements(t, gotten); !reflect.DeepEqual(g, w) {
				t.Errorf("requirements:\nguget          %q\ngo get, tidy   %q", g, w)
			}
			if !tc.mixed && got != tidied {
				t.Errorf("go.mod:\n--- guget\n%s--- go mod tidy\n%s", got, tidied)
			}
		})
	}
}

// TestOracleRemoveDependency compares RemoveDependency with `go mod edit
// -droprequire` on identical copies of a go.mod, byte for byte.
func TestOracleRemoveDependency(t *testing.T) {
	o := newOracle(t)
	for _, tc := range []struct{ name, gomod, drop string }{
		{"middle of a block with a comment", "module example.com/main\n\ngo 1.21\n\nrequire (\n\texample.com/deprecated v1.0.0\n\t// Why we need it.\n\texample.com/lib v1.1.0\n\texample.com/old v2.0.0+incompatible\n)\n", "example.com/lib"},
		{"block of two becomes a line", "module example.com/main\n\ngo 1.21\n\nrequire (\n\texample.com/lib v1.1.0\n\texample.com/old v2.0.0+incompatible // keep\n)\n\nexclude example.com/lib v1.0.0\n", "example.com/lib"},
		{"block of two with a comment", "module example.com/main\n\ngo 1.21\n\nrequire (\n\texample.com/lib v1.1.0\n\t// Old but needed.\n\texample.com/old v2.0.0+incompatible\n)\n", "example.com/lib"},
		{"block of one goes", "module example.com/main\n\ngo 1.21\n\nrequire (\n\texample.com/lib v1.1.0\n)\n\nexclude example.com/lib v1.0.0\n", "example.com/lib"},
		{"single line between statements", "module example.com/main\n\ngo 1.21\n\nrequire example.com/lib v1.1.0\n\nrequire example.com/pre v0.1.0-beta.1 // indirect\n", "example.com/lib"},
		{"last statement", "module example.com/main\n\ngo 1.21\n\nrequire example.com/lib v1.1.0\n\n// The one indirect.\nrequire example.com/pre v0.1.0-beta.1 // indirect\n", "example.com/pre"},
		{"indirect from its block", "module example.com/main\n\ngo 1.21\n\nrequire example.com/lib v1.1.0\n\nrequire (\n\texample.com/fresh v1.0.0 // indirect\n\texample.com/old v2.0.0+incompatible // indirect\n\texample.com/pre v0.1.0-beta.1 // indirect\n)\n", "example.com/pre"},
		{"replace stays", "module example.com/main\n\ngo 1.21\n\nrequire (\n\texample.com/lib v1.1.0\n\texample.com/old v2.0.0+incompatible\n)\n\nreplace example.com/lib => example.com/lib v1.2.0\n", "example.com/lib"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := o.with(t)
			files := map[string]string{"go.mod": tc.gomod}
			gugetDir, project := o.project(files)
			goDir := writeTree(t, files)
			o.tool.must(goDir, "mod", "edit", "-droprequire="+tc.drop)
			o.apply(o.a.RemoveDependency(context.Background(), project, indexByName(t, project, tc.drop)))
			got, want := readFile(t, filepath.Join(gugetDir, "go.mod")), readFile(t, filepath.Join(goDir, "go.mod"))
			if got != want {
				t.Errorf("go.mod:\n--- guget\n%s--- go mod edit\n%s", got, want)
			}
		})
	}
}

// TestOracleRefresh edits a tidy module with guget, runs refreshCommands,
// and checks that the go command then builds and verifies it with go.mod
// and go.sum read-only, and that both files equal what the go command's own
// way of making the change leaves.
func TestOracleRefresh(t *testing.T) {
	o := newOracle(t)
	base := map[string]string{
		"go.mod":  goMod("example.com/app", "1.21", "example.com/lib v1.1.0", "example.com/needs v1.0.0"),
		"main.go": goSource("app", "example.com/lib"),
		"uses.go": goSource("app", "example.com/needs"),
	}
	setup := func(t *testing.T) (gugetDir, goDir string) {
		o := o.with(t)
		gugetDir = writeTree(t, base)
		o.tool.must(gugetDir, "mod", "tidy")
		return gugetDir, copyDir(t, gugetDir)
	}
	same := func(t *testing.T, gugetDir, goDir string) {
		t.Helper()
		for _, name := range []string{"go.mod", "go.sum"} {
			if got, want := readFile(t, filepath.Join(gugetDir, name)), readFile(t, filepath.Join(goDir, name)); got != want {
				t.Errorf("%s:\n--- guget\n%s--- go\n%s", name, got, want)
			}
		}
	}

	t.Run("update", func(t *testing.T) {
		o := o.with(t)
		gugetDir, goDir := setup(t)
		project := o.load(gugetDir)
		change, err := manifestChange(o.a.UpdateVersion(context.Background(), project, indexByName(t, project, "example.com/needs"), "v1.1.0"))
		o.apply([]edit.Change{change}, err)
		project = o.load(gugetDir)
		o.refresh(project, []int{indexByName(t, project, "example.com/needs")})
		o.accepts(gugetDir)
		o.tool.must(goDir, "get", "example.com/needs@v1.1.0")
		o.tool.must(goDir, "mod", "tidy")
		same(t, gugetDir, goDir)
	})

	t.Run("add imported", func(t *testing.T) {
		o := o.with(t)
		gugetDir, goDir := setup(t)
		for _, dir := range []string{gugetDir, goDir} {
			if err := os.WriteFile(filepath.Join(dir, "fresh.go"), []byte(goSource("app", "example.com/extra")), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		o.apply(o.a.AddDependency(context.Background(), o.load(gugetDir), "example.com/extra", "v1.0.0", KindRequire))
		project := o.load(gugetDir)
		o.refresh(project, []int{indexByName(t, project, "example.com/extra")})
		o.accepts(gugetDir)
		o.tool.must(goDir, "mod", "tidy")
		same(t, gugetDir, goDir)
	})

	t.Run("add not yet imported", func(t *testing.T) {
		o := o.with(t)
		gugetDir, goDir := setup(t)
		o.apply(o.a.AddDependency(context.Background(), o.load(gugetDir), "example.com/fresh", "v1.0.0", KindRequire))
		project := o.load(gugetDir)
		o.refresh(project, []int{indexByName(t, project, "example.com/fresh")})
		o.accepts(gugetDir)
		if reqs := requirements(t, readFile(t, filepath.Join(gugetDir, "go.mod"))); !slices.Contains(reqs, "example.com/fresh v1.0.0 indirect") {
			t.Errorf("the added module did not survive the refresh: %q", reqs)
		}
		o.tool.must(goDir, "get", "example.com/fresh@v1.0.0")
		same(t, gugetDir, goDir)
	})

	t.Run("remove", func(t *testing.T) {
		o := o.with(t)
		gugetDir, goDir := setup(t)
		for _, dir := range []string{gugetDir, goDir} {
			if err := os.Remove(filepath.Join(dir, "uses.go")); err != nil {
				t.Fatal(err)
			}
		}
		project := o.load(gugetDir)
		o.apply(o.a.RemoveDependency(context.Background(), project, indexByName(t, project, "example.com/needs")))
		o.refresh(o.load(gugetDir), nil)
		o.accepts(gugetDir)
		o.tool.must(goDir, "mod", "edit", "-droprequire=example.com/needs")
		o.tool.must(goDir, "mod", "tidy")
		same(t, gugetDir, goDir)
	})

	t.Run("first requirement creates go.sum", func(t *testing.T) {
		o := o.with(t)
		files := map[string]string{"go.mod": goMod("example.com/app", "1.21"), "main.go": goSource("app", "example.com/fresh")}
		gugetDir, project := o.project(files)
		goDir := writeTree(t, files)
		if project.Lockfile != "" {
			t.Fatalf("Lockfile = %s", project.Lockfile)
		}
		o.apply(o.a.AddDependency(context.Background(), project, "example.com/fresh", "v1.0.0", KindRequire))
		project = o.load(gugetDir)
		o.refresh(project, []int{indexByName(t, project, "example.com/fresh")})
		o.accepts(gugetDir)
		o.tool.must(goDir, "get", "example.com/fresh@v1.0.0")
		o.tool.must(goDir, "mod", "tidy")
		same(t, gugetDir, goDir)
	})
}

// TestOracleGraph compares Graph with `go list -m all` (the selected
// versions) and `go mod graph` (what each selected version requires), for a
// module and for a workspace.
func TestOracleGraph(t *testing.T) {
	o := newOracle(t)
	check := func(t *testing.T, o *oracle, dir string, project ecosystem.Project, direct []string) {
		t.Helper()
		before := map[string]string{}
		for _, name := range []string{"go.mod", "go.sum", "go.work", "go.work.sum"} {
			data, _ := os.ReadFile(filepath.Join(dir, name))
			before[name] = string(data)
		}
		graph, err := o.a.Graph(context.Background(), project)
		if err != nil {
			t.Fatal(err)
		}
		for name, data := range before {
			if after, _ := os.ReadFile(filepath.Join(dir, name)); string(after) != data {
				t.Errorf("Graph changed %s", name)
			}
		}
		if graph.From != "go.mod files" {
			t.Errorf("From = %q", graph.From)
		}
		var nodes []string
		for _, n := range graph.Nodes {
			nodes = append(nodes, n.Name+"@"+n.Version)
		}
		var listed []string
		for _, m := range o.listModules(dir, "all") {
			if !m.Main {
				listed = append(listed, m.Path+"@"+m.Version)
			}
		}
		sort.Strings(listed)
		if !reflect.DeepEqual(nodes, listed) {
			t.Errorf("nodes:\nguget %v\ngo    %v", nodes, listed)
		}
		selected := map[string]string{}
		for _, n := range graph.Nodes {
			selected[n.Name] = n.Version
		}
		edges := map[string][]string{}
		for _, line := range strings.Split(strings.TrimSpace(o.tool.must(dir, "mod", "graph")), "\n") {
			from, to, _ := strings.Cut(line, " ")
			path, _, _ := strings.Cut(to, "@")
			if _, ok := selected[path]; ok {
				edges[from] = append(edges[from], path+"@"+selected[path])
			}
		}
		var gotDirect []string
		for _, n := range graph.Nodes {
			var got []string
			for _, j := range n.Requires {
				got = append(got, graph.Nodes[j.Node].Name+"@"+graph.Nodes[j.Node].Version)
			}
			want := edges[n.Name+"@"+n.Version]
			sort.Strings(want)
			want = slices.Compact(want)
			if len(got) > 0 || len(want) > 0 {
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%s@%s requires:\nguget %v\ngo    %v", n.Name, n.Version, got, want)
				}
			}
			if n.Direct {
				gotDirect = append(gotDirect, n.Name)
			}
		}
		if !reflect.DeepEqual(gotDirect, direct) {
			t.Errorf("direct = %v, want %v", gotDirect, direct)
		}
		l, workspace, err := o.a.graphLoader(project)
		if err != nil {
			t.Fatal(err)
		}
		mg, err := l.moduleGraph(context.Background(), workspace)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := mg.lines(), modGraphLines(o.tool.must(dir, "mod", "graph")); !reflect.DeepEqual(got, want) {
			t.Errorf("go mod graph lines:\nguget\n%s\ngo\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		t.Logf("%d nodes agree with go list -m all and go mod graph", len(graph.Nodes))
	}

	t.Run("module", func(t *testing.T) {
		o := o.with(t)
		dir := writeTree(t, map[string]string{
			"go.mod":  goMod("example.com/app", "1.21", "example.com/chain v1.0.0", "example.com/needs v1.1.0"),
			"main.go": goSource("app", "example.com/chain", "example.com/needs"),
		})
		o.tool.must(dir, "mod", "tidy")
		check(t, o, dir, o.load(dir), []string{"example.com/chain", "example.com/needs"})
	})

	// unpruned has no go line, so the go command loads everything below
	// it; the main module replaces repl with another version and local
	// with a directory, and excludes fresh v1.0.0, which excl requires.
	t.Run("pruning, replace, exclude", func(t *testing.T) {
		o := o.with(t)
		dir := writeTree(t, map[string]string{
			"go.mod": goMod("example.com/app", "1.21",
				"example.com/unpruned v1.0.0", "example.com/repl v1.0.0", "example.com/excl v1.0.0",
				"example.com/local v1.0.0", "example.com/pin v1.2.0 // indirect") +
				"\nreplace example.com/repl v1.0.0 => example.com/repl v1.0.1\n" +
				"\nreplace example.com/local => ./local\n" +
				"\nexclude example.com/fresh v1.0.0\n",
			"local/go.mod": goMod("example.com/local", "1.21", "example.com/deprecated v1.0.0"),
			"main.go":      goSource("app"),
		})
		check(t, o, dir, o.load(dir), []string{"example.com/excl", "example.com/local", "example.com/repl", "example.com/unpruned"})
	})

	t.Run("workspace", func(t *testing.T) {
		o := o.with(t)
		dir := writeTree(t, map[string]string{
			"go.work":  "go 1.21\n\nuse (\n\t./a\n\t./b\n)\n",
			"a/go.mod": goMod("example.com/a", "1.21", "example.com/needs v1.0.0"),
			"a/a.go":   goSource("a", "example.com/needs"),
			"b/go.mod": goMod("example.com/b", "1.21", "example.com/lib v1.2.0"),
			"b/b.go":   goSource("b", "example.com/lib"),
		})
		for _, m := range []string{"a", "b"} {
			if out, err := o.tool.run(filepath.Join(dir, m), []string{"GOWORK=off"}, "mod", "tidy"); err != nil {
				t.Fatalf("tidy %s: %v\n%s", m, err, out)
			}
		}
		// The go command refuses -mod=mod in workspace mode.
		o.tool.env = append(slices.Clip(o.tool.env), "GOFLAGS=-modcacherw")
		projects, warnings := o.a.Load(dir, []string{filepath.Join(dir, "go.work")})
		if len(warnings) > 0 {
			t.Fatal(warnings)
		}
		for _, p := range projects {
			if filepath.Base(p.Manifest) == "go.work" {
				check(t, o, dir, p, []string{"example.com/lib", "example.com/needs"})
				return
			}
		}
		t.Fatal("no go.work project")
	})

	// a asks for wsdep v1.0.0 and b for v1.1.0: in a workspace the go
	// command loads v1.1.0 again with its requirements followed, so needs
	// v1.1.0's requirements are in the graph.
	t.Run("workspace moves a version", func(t *testing.T) {
		o := o.with(t)
		dir := writeTree(t, map[string]string{
			"go.work":     "go 1.21\n\nuse (\n\t./a\n\t./b\n)\n\nreplace example.com/extra v1.0.0 => ./fork\n",
			"a/go.mod":    goMod("example.com/a", "1.21", "example.com/wsdep v1.0.0"),
			"b/go.mod":    goMod("example.com/b", "1.21", "example.com/wsdep v1.1.0", "example.com/extra v1.0.0"),
			"fork/go.mod": goMod("example.com/extra", "1.21", "example.com/fresh v1.1.0"),
		})
		o.tool.env = append(slices.Clip(o.tool.env), "GOFLAGS=-modcacherw")
		projects, warnings := o.a.Load(dir, []string{filepath.Join(dir, "go.work")})
		if len(warnings) > 0 {
			t.Fatal(warnings)
		}
		for _, p := range projects {
			if filepath.Base(p.Manifest) == "go.work" {
				check(t, o, dir, p, []string{"example.com/extra", "example.com/wsdep"})
				return
			}
		}
		t.Fatal("no go.work project")
	})
}
