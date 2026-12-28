package npm

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

type ownedDep struct {
	manifest, kind, name, owner, effective string
	editable                               bool
}

func checkOwned(t *testing.T, root string, projects map[string]ecosystem.Project, want []ownedDep) {
	t.Helper()
	for _, w := range want {
		d := findDep(t, projects[w.manifest], w.kind, w.name)
		owner, _ := filepath.Rel(root, d.VersionOwner)
		if filepath.ToSlash(owner) != w.owner || d.EffectiveSpec != w.effective || d.Edit.Supported != w.editable {
			t.Errorf("%s %s %s = owner %s effective %q editable %v (%s); want %+v",
				w.manifest, w.kind, w.name, owner, d.EffectiveSpec, d.Edit.Supported, d.Edit.Reason, w)
		}
	}
}

func TestNpmOverrides(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"package.json": `{
  "name": "root",
  "workspaces": ["packages/*"],
  "dependencies": {
    "lodash": "^4.17.21",
    "chalk": "^5.0.0",
    "react": "^18.2.0"
  },
  "overrides": {
    "lodash": "^4.17.21",
    "chalk": "4.1.2",
    "react": "$react",
    "semver@7": "7.5.4",
    "debug": { "ms": "2.1.3" },
    "express>qs": "6.11.0",
    "minimist": "1.2.8",
    "typescript": "5.x"
  }
}
`,
		"packages/app/package.json": `{"name":"app","dependencies":{"minimist":"^1.2.0","semver":"^7.0.0","debug":"^4.0.0","react":"^18.0.0"},
"devDependencies":{"typescript":"~5.3.0"},"peerDependencies":{"minimist":"^1"}}`,
		"package-lock.json": `{"lockfileVersion":3,"packages":{"":{},"node_modules/minimist":{"version":"1.2.8"}}}`,
	})
	a := New(Options{Home: t.TempDir(), Env: envMap(nil)})
	projects := loadDir(t, a, root)
	checkOwned(t, root, projects, []ownedDep{
		{"package.json", "dependencies", "lodash", "package.json", "^4.17.21", true},
		// npm refuses an override that differs from a root dependency.
		{"package.json", "dependencies", "chalk", "package.json", "^5.0.0", true},
		{"package.json", "dependencies", "react", "package.json", "^18.2.0", true},
		{"packages/app/package.json", "dependencies", "minimist", "package.json", "1.2.8", true},
		{"packages/app/package.json", "dependencies", "semver", "packages/app/package.json", "^7.0.0", true},
		{"packages/app/package.json", "dependencies", "debug", "packages/app/package.json", "^4.0.0", true},
		{"packages/app/package.json", "dependencies", "react", "packages/app/package.json", "^18.0.0", true},
		// "5.x" is a hold guget rewrites in its form.
		{"packages/app/package.json", "devDependencies", "typescript", "package.json", "5.x", true},
		{"packages/app/package.json", "peerDependencies", "minimist", "packages/app/package.json", "^1", false},
	})
	if d := findDep(t, projects["packages/app/package.json"], "dependencies", "minimist"); d.Resolved != "1.2.8" {
		t.Errorf("minimist resolved = %q", d.Resolved)
	}
	if d := findDep(t, projects["packages/app/package.json"], "devDependencies", "typescript"); !d.Held {
		t.Errorf("typescript %q from an override is no hold", d.EffectiveSpec)
	}

	path, changed := applyChange(t, a, projects["packages/app/package.json"], "minimist", "1.2.9")
	if path != filepath.Join(root, "package.json") || !slices.Equal(changed, []string{`"minimist": "1.2.8", => "minimist": "1.2.9",`}) {
		t.Errorf("minimist: %s changed %q", path, changed)
	}
	// A root dependency and its matching override move together.
	_, changed = applyChange(t, a, projects["package.json"], "lodash", "4.17.23")
	if !slices.Equal(changed, []string{`"lodash": "^4.17.21", => "lodash": "^4.17.23",`, `"lodash": "^4.17.21", => "lodash": "^4.17.23",`}) {
		t.Errorf("lodash changed %q", changed)
	}
	_, changed = applyChange(t, a, projects["package.json"], "chalk", "5.3.0")
	if !slices.Equal(changed, []string{`"chalk": "^5.0.0", => "chalk": "^5.3.0",`}) {
		t.Errorf("chalk changed %q", changed)
	}
}

func TestPnpmOverridesBeatCatalogs(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"pnpm-workspace.yaml": `packages:
  - packages/*
catalog:
  zod: ^3.22.0
overrides:
  zod: 3.23.8   # pinned
  "foo@1": 1.0.1
  "a>b": 1.0.0
  '@types/node': ^20.11.0
`,
		"package.json":              `{"name":"r","packageManager":"pnpm@10.4.0","pnpm":{"overrides":{"@types/node":"^18.0.0","left-pad":"1.3.0"}}}`,
		"packages/app/package.json": `{"name":"app","dependencies":{"zod":"catalog:","left-pad":"^1.0.0","foo":"^1.0.0"},"devDependencies":{"@types/node":"^20.0.0"}}`,
	})
	a := New(Options{Home: t.TempDir(), Env: envMap(nil)})
	projects := loadDir(t, a, root)
	app := projects["packages/app/package.json"]
	checkOwned(t, root, projects, []ownedDep{
		{"packages/app/package.json", "dependencies", "zod", "pnpm-workspace.yaml", "3.23.8", true},
		{"packages/app/package.json", "dependencies", "left-pad", "package.json", "1.3.0", true},
		{"packages/app/package.json", "dependencies", "foo", "packages/app/package.json", "^1.0.0", true},
		{"packages/app/package.json", "devDependencies", "@types/node", "pnpm-workspace.yaml", "^20.11.0", true},
	})
	for _, tc := range []struct{ name, version, want string }{
		{"zod", "3.24.0", `zod: 3.23.8   # pinned => zod: 3.24.0   # pinned`},
		{"@types/node", "20.12.0", `'@types/node': ^20.11.0 => '@types/node': ^20.12.0`},
		{"left-pad", "1.3.1", `{"name":"r","packageManager":"pnpm@10.4.0","pnpm":{"overrides":{"@types/node":"^18.0.0","left-pad":"1.3.0"}}} => {"name":"r","packageManager":"pnpm@10.4.0","pnpm":{"overrides":{"@types/node":"^18.0.0","left-pad":"1.3.1"}}}`},
	} {
		_, changed := applyChange(t, a, app, tc.name, tc.version)
		if len(changed) != 1 || changed[0] != tc.want {
			t.Errorf("%s changed %q, want %q", tc.name, changed, tc.want)
		}
	}
}

func TestYarnResolutions(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"package.json": `{"name":"y","private":true,"workspaces":["packages/*"],
"resolutions":{"**/left-pad":"1.3.0","some-parent/is-odd":"3.0.1"}}`,
		"packages/app/package.json": `{"name":"app","dependencies":{"left-pad":"^1.0.0","is-odd":"^3.0.0"}}`,
		"yarn.lock":                 "# yarn lockfile v1\n\n\nleft-pad@1.3.0, left-pad@^1.0.0:\n  version \"1.3.0\"\n",
	})
	a := New(Options{Home: t.TempDir(), Env: envMap(nil)})
	projects := loadDir(t, a, root)
	app := projects["packages/app/package.json"]
	checkOwned(t, root, projects, []ownedDep{
		{"packages/app/package.json", "dependencies", "left-pad", "package.json", "1.3.0", true},
		{"packages/app/package.json", "dependencies", "is-odd", "packages/app/package.json", "^3.0.0", true},
	})
	if d := findDep(t, app, "dependencies", "left-pad"); d.Resolved != "1.3.0" {
		t.Errorf("resolved = %q", d.Resolved)
	}
	_, changed := applyChange(t, a, app, "left-pad", "1.3.1")
	if len(changed) != 1 || !strings.HasSuffix(changed[0], `=> "resolutions":{"**/left-pad":"1.3.1","some-parent/is-odd":"3.0.1"}}`) {
		t.Errorf("changed %q", changed)
	}
}

// yarn 1 applies no resolution to the dependencies of a root without
// workspaces (recorded: resolutions-leave-the-roots-own and
// resolutions-glob-leave-the-roots-own): each keeps its own spec, and an
// update edits it.
func TestYarnResolutionsLeaveTheRootsOwn(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"package.json": `{"name":"y","dependencies":{"left-pad":"^1.0.0"},"resolutions":{"**/left-pad":"1.3.0"}}`,
		"yarn.lock":    "# yarn lockfile v1\n\n\nleft-pad@^1.0.0:\n  version \"1.3.0\"\n",
	})
	a := New(Options{Home: t.TempDir(), Env: envMap(nil)})
	projects := loadDir(t, a, root)
	if d := findDep(t, projects["package.json"], "dependencies", "left-pad"); d.Via == ecosystem.ViaOverride || d.EffectiveSpec != "^1.0.0" {
		t.Errorf("left-pad via %q, effective %q", d.Via, d.EffectiveSpec)
	}
}

func TestYarnBerryCatalogsAndRegistry(t *testing.T) {
	var mu sync.Mutex
	var asked []string
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.Path+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		if r.Method == http.MethodPost {
			io.WriteString(w, `{}`)
			return
		}
		io.WriteString(w, `{"dist-tags":{"latest":"18.3.1"},"versions":{"18.3.1":{}}}`)
	}))
	defer registry.Close()
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		".npmrc": "registry=https://ignored.example/\n",
		".yarnrc.yml": `nodeLinker: node-modules
npmRegistryServer: "` + registry.URL + `"
npmAuthToken: "${MIRROR_TOKEN}"
packageExtensions:
  "catalog@*":
    dependencies:
      react: "*"
catalog:
  react: ^18.3.1 # default catalog
catalogs:
  legacy:
    lodash: "^4.17.0"
`,
		"package.json": `{"name":"b","packageManager":"yarn@4.10.3","dependencies":{"react":"catalog:","lodash":"catalog:legacy","left-pad":"catalog:missing"}}`,
		"yarn.lock":    "__metadata:\n  version: 8\n  cacheKey: 10c0\n\n\"react@npm:^18.3.1\":\n  version: 18.3.1\n  resolution: \"react@npm:18.3.1\"\n",
	})
	a := New(Options{Home: t.TempDir(), Env: envMap(map[string]string{"MIRROR_TOKEN": "mt"})})
	projects := loadDir(t, a, root)
	p := projects["package.json"]
	checkOwned(t, root, projects, []ownedDep{
		{"package.json", "dependencies", "react", ".yarnrc.yml", "^18.3.1", true},
		{"package.json", "dependencies", "lodash", ".yarnrc.yml", "^4.17.0", true},
		{"package.json", "dependencies", "left-pad", "package.json", "catalog:missing", false},
	})
	react := findDep(t, p, "dependencies", "react")
	if react.Resolved != "18.3.1" || react.Source != registry.URL+"/" {
		t.Errorf("react resolved %q source %q", react.Resolved, react.Source)
	}
	ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})
	mu.Lock()
	defer mu.Unlock()
	if !slices.Contains(asked, "/react Bearer mt") {
		t.Errorf("requests = %q; want react from the .yarnrc.yml registry with its token", asked)
	}

	_, changed := applyChange(t, a, p, "react", "18.3.2")
	if !slices.Equal(changed, []string{`react: ^18.3.1 # default catalog => react: ^18.3.2 # default catalog`}) {
		t.Errorf("react changed %q", changed)
	}
	_, changed = applyChange(t, a, p, "lodash", "4.17.21")
	if !slices.Equal(changed, []string{`lodash: "^4.17.0" => lodash: "^4.17.21"`}) {
		t.Errorf("lodash changed %q", changed)
	}
}

func TestReplaceYAMLEntryNeedsTopLevelHeader(t *testing.T) {
	data := "npmScopes:\n  catalog:\n    react: ^1.0.0\ncatalogs:\n  other:\n    react: ^1.0.0\n  legacy:\n    react: ^1.0.0\n"
	got, err := replaceYAMLEntry([]byte(data), []string{"catalogs", "legacy"}, "react", "^2.0.0")
	want := "npmScopes:\n  catalog:\n    react: ^1.0.0\ncatalogs:\n  other:\n    react: ^1.0.0\n  legacy:\n    react: ^2.0.0\n"
	if err != nil || string(got) != want {
		t.Errorf("got %q, %v", got, err)
	}
	if _, err := replaceYAMLEntry([]byte(data), []string{"catalog"}, "react", "^2.0.0"); err == nil {
		t.Error("a nested catalog: key is not the top-level catalog")
	}
}

// An edit through an override or a resolution names its move, so the
// lockfile's writer writes it or says why it leaves it; without the move
// the front end left the lockfile behind with no why.
func TestOverrideEditsMoveTheLockfile(t *testing.T) {
	for _, c := range []struct {
		name  string
		files map[string]string
		lock  string
	}{
		{"yarn 1", map[string]string{
			"package.json":              `{"name":"y","private":true,"workspaces":["packages/*"],"resolutions":{"**/a":"1.0.0"}}`,
			"packages/app/package.json": `{"name":"app","dependencies":{"a":"^1.0.0"}}`,
			"yarn.lock":                 yarnV1Header + "\n\na@1.0.0, a@^1.0.0:\n  version \"1.0.0\"\n",
		}, "yarn.lock"},
		{"yarn 2+", map[string]string{
			"package.json": `{"name":"y","packageManager":"yarn@4.19.0","dependencies":{"a":"^1.0.0"},"resolutions":{"a":"1.0.0"}}`,
			"yarn.lock":    berryLock0,
		}, "yarn.lock"},
		{"npm", map[string]string{
			"package.json":              `{"name":"r","workspaces":["packages/*"],"overrides":{"a":"1.0.0"}}`,
			"packages/app/package.json": `{"name":"app","dependencies":{"a":"^1.0.0"}}`,
			"package-lock.json":         `{"lockfileVersion":3,"packages":{"":{}}}`,
		}, "package-lock.json"},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			writeFiles(t, root, c.files)
			a := New(Options{Home: t.TempDir(), Env: envMap(nil)})
			for _, p := range loadDir(t, a, root) {
				i := slices.IndexFunc(p.Dependencies, func(d ecosystem.Dependency) bool { return d.Name == "a" })
				if i < 0 {
					continue
				}
				if d := p.Dependencies[i]; d.Via != ecosystem.ViaOverride || filepath.Base(p.Lockfile) != c.lock {
					t.Fatalf("a via %q, lockfile %s", d.Via, p.Lockfile)
				}
				u, err := a.UpdateVersion(context.Background(), nil, p, i, "1.1.0")
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(u.Lock, []ecosystem.LockMove{{Name: "a", Version: "1.1.0"}}) {
					t.Errorf("Lock = %v", u.Lock)
				}
				return
			}
			t.Fatal("no project depends on a")
		})
	}
}
