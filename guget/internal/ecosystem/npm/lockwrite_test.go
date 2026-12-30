package npm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm/arbor"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/logging"
)

// lockRegistryServer serves left-pad 1.0.0, 1.1.0 and 2.0.0 with tarballs,
// and counts the requests.
func lockRegistryServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimPrefix(r.URL.Path, "/") != "left-pad" {
			http.NotFound(w, r)
			return
		}
		dist := func(v string) string {
			return fmt.Sprintf(`{"name":"left-pad","version":%q,"license":"MIT","dist":{"tarball":"http://%s/left-pad/-/left-pad-%s.tgz","integrity":"sha512-%s"}}`, v, r.Host, v, v)
		}
		fmt.Fprintf(w, `{"name":"left-pad","dist-tags":{"latest":"1.1.0"},"versions":{"1.0.0":%s,"1.1.0":%s,"2.0.0":%s}}`, dist("1.0.0"), dist("1.1.0"), dist("2.0.0"))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// lockProject writes package.json declaring left-pad at spec and a
// package-lock.json of version lockfileVersion locking it at 1.0.0.
func lockProject(t *testing.T, registry, spec string, lockfileVersion int) string {
	t.Helper()
	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("package.json", `{
  "name": "web",
  "dependencies": {
    "left-pad": "`+spec+`"
  }
}
`)
	write("package-lock.json", fmt.Sprintf(`{
  "name": "web",
  "lockfileVersion": %d,
  "requires": true,
  "packages": {
    "": {
      "name": "web",
      "dependencies": {
        "left-pad": %q
      }
    },
    "node_modules/left-pad": {
      "version": "1.0.0",
      "resolved": "%s/left-pad/-/left-pad-1.0.0.tgz",
      "integrity": "sha512-1.0.0",
      "license": "MIT"
    }
  }
}
`, lockfileVersion, spec, registry))
	return filepath.Join(dir, "package-lock.json")
}

func lockAdapter(t *testing.T, registry string) *Adapter {
	return New(Options{Home: t.TempDir(), Env: envMap(map[string]string{"npm_config_registry": registry})})
}

// A move inside the range is written as npm update writes it, and a
// manifest edit's version as npm install writes it after the edit.
func TestWriteLockMovesAndFollowsManifestEdits(t *testing.T) {
	srv := lockRegistryServer(t)
	lockfile := lockProject(t, srv.URL, "^1.0.0", 3)
	a := lockAdapter(t, srv.URL)

	change, held, ok, why, err := a.WriteLock(context.Background(), lockfile, nil, []ecosystem.LockMove{{Name: "left-pad", Version: "1.1.0", Refresh: true}})
	if err != nil || !ok || len(held) > 0 {
		t.Fatalf("move: ok %v, why %q, held %v, err %v", ok, why, held, err)
	}
	if got := string(change.After); !strings.Contains(got, `"version": "1.1.0"`) || !strings.Contains(got, "left-pad-1.1.0.tgz") || !strings.Contains(got, `"left-pad": "^1.0.0"`) {
		t.Errorf("move wrote:\n%s", got)
	}

	manifest := filepath.Join(filepath.Dir(lockfile), "package.json")
	before, _ := os.ReadFile(manifest)
	edited, err := edit.NewChange(manifest, before, []byte(strings.Replace(string(before), "^1.0.0", "^2.0.0", 1)))
	if err != nil {
		t.Fatal(err)
	}
	change, _, ok, why, err = a.WriteLock(context.Background(), lockfile, []edit.Change{edited}, []ecosystem.LockMove{{Name: "left-pad", Version: "2.0.0"}})
	if err != nil || !ok {
		t.Fatalf("edit: ok %v, why %q, err %v", ok, why, err)
	}
	if got := string(change.After); !strings.Contains(got, `"version": "2.0.0"`) || !strings.Contains(got, `"left-pad": "^2.0.0"`) {
		t.Errorf("edit wrote:\n%s", got)
	}
}

// A lockfile guget cannot write is left to npm, with the reason, and a
// registry without the version fails the write.
func TestWriteLockLeavesWhatItCannotWrite(t *testing.T) {
	srv := lockRegistryServer(t)
	a := lockAdapter(t, srv.URL)
	old := lockProject(t, srv.URL, "^1.0.0", 1)
	if _, _, ok, why, err := a.WriteLock(context.Background(), old, nil, []ecosystem.LockMove{{Name: "left-pad", Version: "1.1.0", Refresh: true}}); ok || why == "" || err != nil {
		t.Errorf("lockfileVersion 1: ok %v, why %q, err %v", ok, why, err)
	}
	lockb := filepath.Join(t.TempDir(), "bun.lockb")
	if err := os.WriteFile(lockb, []byte("#!/usr/bin/env bun\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, why, _ := a.WriteLock(context.Background(), lockb, nil, nil); ok || why != bunLockbWhy {
		t.Errorf("bun.lockb: ok %v, why %q", ok, why)
	}
	// A lockfile that is not there is never created.
	if c, _, ok, why, err := a.WriteLock(context.Background(), filepath.Join(t.TempDir(), "package-lock.json"), nil, nil); ok || why != "" || err != nil || c.Path != "" {
		t.Errorf("missing lockfile: ok %v, why %q, err %v, change %q", ok, why, err, c.Path)
	}
	lockfile := lockProject(t, srv.URL, "^1.0.0", 3)
	_, _, _, _, err := a.WriteLock(context.Background(), lockfile, nil, []ecosystem.LockMove{{Name: "left-pad", Version: "1.9.0", Refresh: true}})
	if err == nil {
		t.Errorf("a version the registry lacks: no error")
	}
	legacy := lockProject(t, srv.URL, "^1.0.0", 3)
	if err := os.WriteFile(filepath.Join(filepath.Dir(legacy), ".npmrc"), []byte("legacy-peer-deps=true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, why, err := a.WriteLock(context.Background(), legacy, nil, []ecosystem.LockMove{{Name: "left-pad", Version: "1.1.0", Refresh: true}}); ok || why != "legacy-peer-deps is set" || err != nil {
		t.Errorf("legacy-peer-deps: ok %v, why %q, err %v", ok, why, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, _, _, err := a.WriteLock(ctx, lockfile, nil, []ecosystem.LockMove{{Name: "left-pad", Version: "1.1.0", Refresh: true}}); !errors.Is(err, context.Canceled) {
		t.Errorf("ended context: err %v", err)
	}
}

// UpdateVersion names what moves in a lockfile guget writes: npm
// update's move inside the range, and the version a manifest edit writes.
func TestUpdateVersionNamesTheLockMoves(t *testing.T) {
	srv := lockRegistryServer(t)
	lockfile := lockProject(t, srv.URL, "^1.0.0", 3)
	dir := filepath.Dir(lockfile)
	a := lockAdapter(t, srv.URL)
	projects, problems := a.Load(dir, []string{filepath.Join(dir, "package.json")})
	if len(problems) > 0 || len(projects) != 1 {
		t.Fatalf("load: %v, %d projects", problems, len(projects))
	}
	p := projects[0]
	ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})
	up, err := a.UpdateVersion(context.Background(), nil, p, 0, "1.1.0")
	if err != nil || len(up.Changes) != 0 || len(up.Lock) != 1 || !up.Lock[0].Refresh || up.Lock[0].Version != "1.1.0" {
		t.Errorf("inside the range: %+v, %v", up, err)
	}
	up, err = a.UpdateVersion(context.Background(), nil, p, 0, "2.0.0")
	if err != nil || len(up.Changes) != 1 || len(up.Lock) != 1 || up.Lock[0].Refresh || up.Lock[0].Version != "2.0.0" {
		t.Errorf("past the range: %+v, %v", up, err)
	}
}

// With npm missing and Bun on PATH, a package-lock.json project restores
// with bun install --no-save, which installs what the lockfile locks and
// writes no bun.lock.
func TestInstallFallsBackToBunWithoutNPM(t *testing.T) {
	old := LookPath
	t.Cleanup(func() { LookPath = old })
	project := ecosystem.Project{Tool: "npm", Manifest: filepath.Join("web", "package.json"), Lockfile: filepath.Join("web", "package-lock.json")}
	for _, c := range []struct {
		have []string
		want string
	}{
		{[]string{"npm", "bun"}, "npm install --no-audit --no-fund"},
		{[]string{"bun"}, "bun install --no-save"},
		{nil, "npm install --no-audit --no-fund"},
	} {
		LookPath = func(name string) (string, error) {
			for _, h := range c.have {
				if h == name {
					return name, nil
				}
			}
			return "", errors.New("not found")
		}
		commands, ok := installCommands(project)
		if !ok || strings.Join(commands[0].Argv, " ") != c.want {
			t.Errorf("with %v: %v %v, want %s", c.have, commands, ok, c.want)
		}
		// npm's install names Bun too, for the error when neither runs.
		if c.want != "bun install --no-save" && strings.Join(commands[0].Or, " ") != "bun" {
			t.Errorf("with %v: Or %v", c.have, commands[0].Or)
		}
	}
}

// A file: dependency's directory is not a workspace: its lockfile entry,
// flags included, stays as npm keeps it. A root without a name is named
// after its folder.
func TestWriteLockKeepsFileDependencyAndFolderName(t *testing.T) {
	srv := lockRegistryServer(t)
	dir := filepath.Join(t.TempDir(), "web")
	if err := os.MkdirAll(filepath.Join(dir, "rules"), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("package.json", `{"dependencies":{"left-pad":"^1.0.0"},"devDependencies":{"local-rules":"file:rules"}}`)
	write("rules/package.json", `{"name":"local-rules","version":"0.0.0"}`)
	write("package-lock.json", fmt.Sprintf(`{
  "name": "web",
  "lockfileVersion": 3,
  "requires": true,
  "packages": {
    "": {
      "dependencies": {
        "left-pad": "^1.0.0"
      },
      "devDependencies": {
        "local-rules": "file:rules"
      }
    },
    "node_modules/left-pad": {
      "version": "1.0.0",
      "resolved": "%s/left-pad/-/left-pad-1.0.0.tgz",
      "integrity": "sha512-1.0.0",
      "license": "MIT"
    },
    "node_modules/local-rules": {
      "resolved": "rules",
      "link": true
    },
    "rules": {
      "name": "local-rules",
      "version": "0.0.0",
      "dev": true
    }
  }
}
`, srv.URL))
	a := lockAdapter(t, srv.URL)
	change, _, ok, why, err := a.WriteLock(context.Background(), filepath.Join(dir, "package-lock.json"), nil, []ecosystem.LockMove{{Name: "left-pad", Version: "1.1.0", Refresh: true}})
	if err != nil || !ok {
		t.Fatalf("ok %v, why %q, err %v", ok, why, err)
	}
	got := string(change.After)
	if !strings.HasPrefix(got, "{\n  \"name\": \"web\",\n") {
		t.Errorf("name not the folder's:\n%.60s", got)
	}
	if !strings.Contains(got, "\"version\": \"0.0.0\",\n      \"dev\": true\n") {
		t.Errorf("the file: dependency lost its dev flag:\n%s", got)
	}
}

// An edit npm refuses only because of the old lockfile is written, with one
// info line in the log: the edited packages go to the versions asked for, an
// unrelated one stays locked unless the same run moves it. An edit whose own
// versions do not fit together is left to npm, with npm's reason and no line.
func TestWriteLockRemovesOldEntriesNpmRefuses(t *testing.T) {
	registry := []fakePkg{
		fpkg("lint", rel("8.0.0", 0), rel("10.0.0", 0)),
		fpkg("a-plugin", rel("6.0.0", 0).peers("lint", "^8.0.0", "a-parser", "^6.0.0").with("utils", "^6.0.0"), rel("8.0.0", 0).peers("lint", "^8.5.0 || ^10.0.0", "a-parser", "^8.0.0").with("utils", "^8.0.0")),
		fpkg("a-parser", rel("6.0.0", 0).peers("lint", "^8.0.0"), rel("8.0.0", 0).peers("lint", "^8.5.0 || ^10.0.0")),
		fpkg("hooks", rel("4.0.0", 0).peers("lint", "^8.0.0"), rel("7.0.0", 0).peers("lint", "^8.0.0 || ^10.0.0")),
		fpkg("utils", rel("6.0.0", 0).peers("lint", "^8.0.0"), rel("8.0.0", 0).peers("lint", "^8.5.0 || ^10.0.0")),
		fpkg("http", rel("1.0.0", 0), rel("1.1.0", 0)),
	}
	lock, err := os.ReadFile(filepath.Join("arbor", "testdata", "reinstall-peers-that-move-together", "lock0.json"))
	if err != nil {
		t.Fatal(err)
	}
	manifest := func(parser, plugin, hooks, lint string) string {
		return fmt.Sprintf(`{"name":"app","version":"1.0.0","dependencies":{"http":"^1.0.0"},"devDependencies":{"a-parser":%q,"a-plugin":%q,"hooks":%q,"lint":%q}}`, parser, plugin, hooks, lint)
	}
	pin := func(name, version string) ecosystem.LockMove { return ecosystem.LockMove{Name: name, Version: version} }
	moved := []ecosystem.LockMove{pin("a-parser", "8.0.0"), pin("a-plugin", "8.0.0"), pin("lint", "10.0.0")}
	for _, tc := range []struct {
		name, after string
		moves       []ecosystem.LockMove
		locked      map[string]string // nil when left to npm
	}{
		{"an unrelated package stays", manifest("^8.0.0", "^8.0.0", "^7.0.0", "^10.0.0"), append([]ecosystem.LockMove{pin("hooks", "7.0.0")}, moved...),
			map[string]string{"a-parser": "8.0.0", "a-plugin": "8.0.0", "hooks": "7.0.0", "lint": "10.0.0", "utils": "8.0.0", "http": "1.0.0"}},
		{"the run moves it too", manifest("^8.0.0", "^8.0.0", "^7.0.0", "^10.0.0"), append([]ecosystem.LockMove{pin("hooks", "7.0.0"), {Name: "http", Version: "1.1.0", Refresh: true}}, moved...),
			map[string]string{"a-parser": "8.0.0", "hooks": "7.0.0", "lint": "10.0.0", "http": "1.1.0"}},
		{"hooks 4 needs lint 8", manifest("^8.0.0", "^8.0.0", "^4.0.0", "^10.0.0"), moved, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saved := logging.Current()
			t.Cleanup(func() { logging.Restore(saved) })
			var log strings.Builder
			logging.SetOutput(&log)
			logging.SetLevel(logging.LevelInfo)
			logging.SetColor(false)

			dir := t.TempDir()
			before := manifest("^6.0.0", "^6.0.0", "^4.0.0", "^8.0.0")
			writeScenarioFiles(t, dir, map[string]string{"package.json": before, "package-lock.json": string(lock)})
			a := New(Options{HTTP: handlerDoer{newFakeNpm(fakeRegistryURL, registry...)}, Home: t.TempDir(), Env: envMap(map[string]string{"npm_config_registry": fakeRegistryURL})})
			changes := []edit.Change{{Path: filepath.Join(dir, "package.json"), Before: []byte(before), After: []byte(tc.after)}}
			change, held, ok, why, err := a.WriteLock(context.Background(), filepath.Join(dir, "package-lock.json"), changes, tc.moves)
			const line = "package-lock.json: old entries removed to resolve: "
			if tc.locked == nil {
				if ok || err == nil || !strings.Contains(err.Error(), "app wants a-parser@^8.0.0 (8.0.0), and a-parser@6.0.0 is in the way (npm's ERESOLVE)") {
					t.Errorf("ok %v, why %q, err %v; want the first refusal", ok, why, err)
				}
				if strings.Contains(log.String(), line) {
					t.Errorf("log:\n%s", log.String())
				}
				return
			}
			if err != nil || !ok || len(held) > 0 {
				t.Fatalf("ok %v, why %q, held %v, err %v", ok, why, held, err)
			}
			got, err := arbor.ParseObject(change.After)
			if err != nil {
				t.Fatal(err)
			}
			for name, want := range tc.locked {
				if v := got.Obj("packages").Obj("node_modules/" + name).String("version"); v != want {
					t.Errorf("%s is locked at %q, want %s", name, v, want)
				}
			}
			if n := strings.Count(log.String(), line+"a-parser, a-plugin, hooks, lint\n"); n != 1 {
				t.Errorf("the log has the line %d times:\n%s", n, log.String())
			}
		})
	}
}

// npm resolves this tree forever: a peers on p 2, and the c it brings in on
// p 3. The lockfile is left to restore with the reason, and no lockfile.
func TestWriteLockLeavesATreeThatDoesNotSettle(t *testing.T) {
	registry := []fakePkg{
		fpkg("top", rel("1.0.0", 0).with("a", "~1.0.0")),
		fpkg("a", rel("1.0.0", 0).with("c", "~3.0.0").peers("p", "2.x")),
		fpkg("c", rel("3.0.0", 0).peers("p", "^3.1.0")),
		fpkg("p", rel("2.0.0", 0), rel("3.1.0", 0)),
	}
	const before, after = `{"name":"app","version":"1.0.0"}`, `{"name":"app","version":"1.0.0","dependencies":{"top":"^1.0.0"}}`
	dir := t.TempDir()
	writeScenarioFiles(t, dir, map[string]string{"package.json": before,
		"package-lock.json": `{"name":"app","version":"1.0.0","lockfileVersion":3,"requires":true,"packages":{"":{"name":"app","version":"1.0.0"}}}`})
	a := New(Options{HTTP: handlerDoer{newFakeNpm(fakeRegistryURL, registry...)}, Home: t.TempDir(), Env: envMap(map[string]string{"npm_config_registry": fakeRegistryURL})})
	changes := []edit.Change{{Path: filepath.Join(dir, "package.json"), Before: []byte(before), After: []byte(after)}}
	change, held, ok, why, err := a.WriteLock(context.Background(), filepath.Join(dir, "package-lock.json"), changes, []ecosystem.LockMove{{Name: "top", Version: "1.0.0"}})
	if err != nil || ok || !strings.HasPrefix(why, "the tree does not settle: node_modules/") {
		t.Errorf("ok %v, why %q, err %v", ok, why, err)
	}
	if change.Path != "" || change.After != nil || len(held) > 0 {
		t.Errorf("a lockfile was written: %q, held %v", change.After, held)
	}
}
