package npm

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

// lockedPeerDocs are a project's react and box, which brings in inner, whose
// peer is react: box 2 has an inner for react 18, and none has one for 19.
// loose brings in inner without asking for react itself, and patched one whose
// range has a version for react 18.
var lockedPeerDocs = map[string]string{
	"react":   `"17.0.0":{},"18.0.0":{},"19.0.0":{}`,
	"box":     `"1.0.0":{"dependencies":{"inner":"~1.0.0"},"peerDependencies":{"react":">=17"}},"2.0.0":{"dependencies":{"inner":"~2.0.0"},"peerDependencies":{"react":">=17"}}`,
	"loose":   `"1.0.0":{"dependencies":{"inner":"~1.0.0"}}`,
	"patched": `"1.0.0":{"dependencies":{"inner":"^1.0.0"},"peerDependencies":{"react":">=17"}}`,
	"inner":   `"1.0.0":{"peerDependencies":{"react":"^17.0.0"}},"1.1.0":{"peerDependencies":{"react":"^17.0.0 || ^18.0.0"}},"2.0.0":{"peerDependencies":{"react":"^17.0.0 || ^18.0.0"}}`,
}

func lockedPeerRegistry(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		versions, ok := lockedPeerDocs[name]
		if r.Method == http.MethodPost || !ok {
			io.WriteString(w, `{}`)
			return
		}
		latest := versions[strings.LastIndex(versions, `.0":{`)-3:]
		fmt.Fprintf(w, `{"name":%q,"dist-tags":{"latest":%q},"versions":{%s}}`, name, latest[:5], versions)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/"
}

// lockedPeerFiles is a project of tool ("pnpm@11.0.0") with react 17 and holder,
// which brings in inner 1.0.0, and its lockfile.
func lockedPeerFiles(tool, holder string) map[string]string {
	files := map[string]string{"package.json": `{"name":"app","packageManager":"` + tool + `","dependencies":{"` + holder + `":"1.0.0","react":"^17.0.0"}}`}
	asks := map[string]string{"box": "~1.0.0", "loose": "~1.0.0", "patched": "^1.0.0"}[holder]
	peers := holder != "loose"
	if strings.HasPrefix(tool, "npm") {
		own := ""
		if peers {
			own = `,"peerDependencies":{"react":">=17"}`
		}
		files["package-lock.json"] = `{"name":"app","lockfileVersion":3,"requires":true,"packages":{"":{"name":"app","dependencies":{"` + holder + `":"1.0.0","react":"^17.0.0"}},` +
			`"node_modules/` + holder + `":{"version":"1.0.0","dependencies":{"inner":"` + asks + `"}` + own + `},` +
			`"node_modules/inner":{"version":"1.0.0","peerDependencies":{"react":"^17.0.0"}},"node_modules/react":{"version":"17.0.0"}}}`
		return files
	}
	own := ""
	if peers {
		own = "    peerDependencies:\n      react: '>=17'\n"
	}
	files["pnpm-lock.yaml"] = `lockfileVersion: '9.0'

settings:
  autoInstallPeers: true
  excludeLinksFromLockfile: false

importers:

  .:
    dependencies:
      ` + holder + `:
        specifier: 1.0.0
        version: 1.0.0(react@17.0.0)
      react:
        specifier: ^17.0.0
        version: 17.0.0

packages:

  ` + holder + `@1.0.0:
    resolution: {integrity: sha512-a}
` + own + `
  inner@1.0.0:
    resolution: {integrity: sha512-b}
    peerDependencies:
      react: ^17.0.0

  react@17.0.0:
    resolution: {integrity: sha512-c}

snapshots:

  ` + holder + `@1.0.0(react@17.0.0):
    dependencies:
      inner: 1.0.0(react@17.0.0)
      react: 17.0.0

  inner@1.0.0(react@17.0.0):
    dependencies:
      react: 17.0.0

  react@17.0.0: {}
`
	return files
}

// The peer range of a package no project declares holds an update where the
// tool's install then fails, and only there. docs/ecosystems/npm.md has what
// each tool was seen to do.
func TestALockedPackagesPeerHoldsWhereTheInstallFails(t *testing.T) {
	const (
		held    = `inner 1.0.0 -> "" limit "react ^17.0.0"`
		lifted  = `box 1.0.0 -> ">=2.0.0" limit ""`
		strict  = "strictPeerDependencies: true\n"
		npm11   = "npm@11.0.0"
		allowed = strict + "peerDependencyRules:\n  allowedVersions:\n    react: '*'\n"
	)
	for _, tc := range []struct {
		name, tool, holder string
		npmrc, workspace   string
		to, want           string
	}{
		{"npm", npm11, "box", "", "", "19.0.0", ""},
		{"npm strict-peer-deps", npm11, "box", "strict-peer-deps=true\n", "", "19.0.0", held},
		{"npm strict-peer-deps with a version that lifts it", npm11, "box", "strict-peer-deps=true\n", "", "18.0.0", lifted},
		{"npm strict-peer-deps with force", npm11, "box", "strict-peer-deps=true\nforce=true\n", "", "19.0.0", ""},
		{"npm strict-peer-deps with legacy-peer-deps", npm11, "box", "strict-peer-deps=true\nlegacy-peer-deps=true\n", "", "19.0.0", ""},
		{"npm puts react 17 below loose", npm11, "loose", "strict-peer-deps=true\n", "", "19.0.0", ""},
		{"npm takes another inner", npm11, "patched", "strict-peer-deps=true\n", "", "18.0.0", ""},
		{"npm has no inner to take", npm11, "patched", "strict-peer-deps=true\n", "", "19.0.0", `inner 1.1.0 -> "" limit "react ^17.0.0 || ^18.0.0"`},

		{"pnpm 10", "pnpm@10.34.10", "box", "", "", "19.0.0", ""},
		{"pnpm 11", "pnpm@11.29.1", "box", "", "autoInstallPeers: false\n", "19.0.0", ""},
		{"pnpm 10 strict", "pnpm@10.34.10", "box", "", strict, "19.0.0", held},
		{"pnpm 11 strict", "pnpm@11.29.1", "box", "", strict, "19.0.0", held},
		{"pnpm 12 strict", "pnpm@12.30.1", "box", "", strict, "19.0.0", held},
		{"pnpm strict with a version that lifts it", "pnpm@12.30.1", "box", "", strict, "18.0.0", lifted},
		{"pnpm strict without autoInstallPeers", "pnpm@12.30.1", "box", "", strict + "autoInstallPeers: false\n", "19.0.0", held},
		{"pnpm strict with ignoreMissing", "pnpm@12.30.1", "box", "", strict + "peerDependencyRules:\n  ignoreMissing:\n    - '*'\n", "19.0.0", held},
		{"pnpm strict with allowedVersions", "pnpm@12.30.1", "box", "", allowed, "19.0.0", ""},
		{"pnpm strict with allowAny", "pnpm@12.30.1", "box", "", strict + "peerDependencyRules:\n  allowAny:\n    - react\n", "19.0.0", ""},
		{"pnpm gives inner the project's react", "pnpm@12.30.1", "loose", "", strict, "19.0.0", held},
		{"pnpm keeps the inner it locked", "pnpm@12.30.1", "patched", "", strict, "18.0.0", held},
		{"pnpm 10 reads .npmrc", "pnpm@10.34.10", "box", "strict-peer-dependencies=true\n", "", "19.0.0", held},
		{"pnpm 11 does not", "pnpm@11.29.1", "box", "strict-peer-dependencies=true\n", "", "19.0.0", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			files := lockedPeerFiles(tc.tool, tc.holder)
			files[".npmrc"] = "registry=" + lockedPeerRegistry(t) + "\n" + tc.npmrc
			if tc.workspace != "" {
				files["pnpm-workspace.yaml"] = tc.workspace
			}
			writeFiles(t, root, files)
			a := New(Options{Home: t.TempDir(), Env: envMap(nil), OSV: osv.New(osv.Options{API: "http://127.0.0.1:1"})})
			app := loadDir(t, a, root)["package.json"]
			ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{app})
			at := peerDeclaration(app, "react")
			show := func(blockers []ecosystem.Blocker) string {
				var out []string
				for _, b := range blockers {
					name := b.Name
					if b.Dep >= 0 {
						name = app.Dependencies[b.Dep].Name
					} else if b.Project != filepath.Join(root, "package.json") {
						t.Errorf("project %q", b.Project)
					}
					out = append(out, fmt.Sprintf("%s %s -> %q limit %q", name, b.Requested, b.Minimum, b.Limit))
				}
				return strings.Join(out, "; ")
			}
			if got := show(a.Blockers(app, at, ecosystem.PublishedVersion{Version: tc.to})); got != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
			limits, failed := a.AddLimits(context.Background(), app, "react", tc.to, "", false)
			if got := show(limits); got != tc.want || len(failed) > 0 {
				t.Errorf("a named version: got %s, unread %v\nwant %s", got, failed, tc.want)
			}
			a.Companions(app, at, ecosystem.PublishedVersion{Version: tc.to}, false) // it asks Blockers too
		})
	}
}

// Under pnpm a workspace member takes a peer it does not declare from the
// root, so what the member installs holds the root's react.
func TestAMembersPackageHoldsThePeerTheRootHas(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		".npmrc":              "registry=" + lockedPeerRegistry(t) + "\n",
		"package.json":        `{"name":"root","packageManager":"pnpm@12.30.1","dependencies":{"react":"^17.0.0"}}`,
		"m/package.json":      `{"name":"m","dependencies":{"box":"1.0.0"}}`,
		"own/package.json":    `{"name":"own","dependencies":{"box":"1.0.0","react":"^17.0.0"}}`,
		"pnpm-workspace.yaml": "packages:\n  - m\n  - own\nstrictPeerDependencies: true\n",
		"pnpm-lock.yaml": `lockfileVersion: '9.0'

importers:

  .:
    dependencies:
      react:
        specifier: ^17.0.0
        version: 17.0.0

  m:
    dependencies:
      box:
        specifier: 1.0.0
        version: 1.0.0(react@17.0.0)

  own:
    dependencies:
      box:
        specifier: 1.0.0
        version: 1.0.0(react@17.0.0)
      react:
        specifier: ^17.0.0
        version: 17.0.0

packages:

  box@1.0.0:
    resolution: {integrity: sha512-a}
    peerDependencies:
      react: '>=17'

  inner@1.0.0:
    resolution: {integrity: sha512-b}
    peerDependencies:
      react: ^17.0.0

  react@17.0.0:
    resolution: {integrity: sha512-c}

snapshots:

  box@1.0.0(react@17.0.0):
    dependencies:
      inner: 1.0.0(react@17.0.0)
      react: 17.0.0

  inner@1.0.0(react@17.0.0):
    dependencies:
      react: 17.0.0

  react@17.0.0: {}
`,
	})
	a := New(Options{Home: t.TempDir(), Env: envMap(nil), OSV: osv.New(osv.Options{API: "http://127.0.0.1:1"})})
	projects := loadDir(t, a, root)
	app := projects["package.json"]
	ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{app, projects["m/package.json"], projects["own/package.json"]})
	got := a.Blockers(app, peerDeclaration(app, "react"), ecosystem.PublishedVersion{Version: "19.0.0"})
	want := ecosystem.Blocker{Dep: -1, Project: filepath.Join(root, "m", "package.json"), Name: "inner", Requested: "1.0.0", Limit: "react ^17.0.0"}
	if len(got) != 1 || got[0] != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// Where the tool installs a peer outside its range all the same, the lockfile
// guget writes comes with a note that names it once, in every format.
func TestALockfileWithAnUnmetPeerSaysSo(t *testing.T) {
	const manifest = `{"name":"app","dependencies":{"box":"1.0.0","react":"17.0.0"}}`
	for _, tc := range []struct {
		name, lockfile, lock string
		more                 map[string]string
		none                 bool
	}{
		{name: "npm", lockfile: "package-lock.json", lock: lockedPeerFiles("npm@11.0.0", "box")["package-lock.json"]},
		{name: "npm with legacy-peer-deps", lockfile: "package-lock.json", lock: lockedPeerFiles("npm@11.0.0", "box")["package-lock.json"],
			more: map[string]string{".npmrc": "legacy-peer-deps=true\n"}, none: true},
		{name: "pnpm", lockfile: "pnpm-lock.yaml", lock: lockedPeerFiles("pnpm@11.0.0", "box")["pnpm-lock.yaml"]},
		{name: "pnpm with allowAny", lockfile: "pnpm-lock.yaml", lock: lockedPeerFiles("pnpm@11.0.0", "box")["pnpm-lock.yaml"],
			more: map[string]string{"pnpm-workspace.yaml": "peerDependencyRules:\n  allowAny:\n    - react\n"}, none: true},
		{name: "yarn 4", lockfile: "yarn.lock", lock: `__metadata:
  version: 9
  cacheKey: 10c0

"app@workspace:.":
  version: 0.0.0-use.local
  resolution: "app@workspace:."
  dependencies:
    box: "npm:1.0.0"
    react: "npm:17.0.0"
  languageName: unknown
  linkType: soft

"box@npm:1.0.0":
  version: 1.0.0
  resolution: "box@npm:1.0.0"
  dependencies:
    inner: "npm:~1.0.0"
  peerDependencies:
    react: ">=17"
  languageName: node
  linkType: hard

"inner@npm:~1.0.0":
  version: 1.0.0
  resolution: "inner@npm:1.0.0"
  peerDependencies:
    react: ^17.0.0
  languageName: node
  linkType: hard

"react@npm:17.0.0":
  version: 17.0.0
  resolution: "react@npm:17.0.0"
  languageName: node
  linkType: hard
`},
		// yarn 1 records no peers: the package installed has them.
		{name: "yarn 1", lockfile: "yarn.lock", lock: yarn1UnmetLock, more: installedInner},
		{name: "yarn 1 before an install", lockfile: "yarn.lock", lock: yarn1UnmetLock, none: true},
		{name: "bun", lockfile: "bun.lock", lock: `{
  "lockfileVersion": 1,
  "workspaces": {
    "": {
      "name": "app",
      "dependencies": {
        "box": "1.0.0",
        "react": "17.0.0",
      },
    },
  },
  "packages": {
    "box": ["box@1.0.0", "", { "dependencies": { "inner": "~1.0.0" }, "peerDependencies": { "react": ">=17" } }, "sha512-a"],

    "inner": ["inner@1.0.0", "", { "peerDependencies": { "react": "^17.0.0" } }, "sha512-b"],

    "react": ["react@17.0.0", "", {}, "sha512-c"],
  }
}
`},
		{name: "deno", lockfile: "deno.lock", lock: `{
  "version": "5",
  "specifiers": {
    "npm:box@1.0.0": "1.0.0_react@17.0.0",
    "npm:react@17.0.0": "17.0.0"
  },
  "npm": {
    "box@1.0.0_react@17.0.0": {
      "integrity": "sha512-a",
      "dependencies": ["inner", "react"]
    },
    "inner@1.0.0_react@17.0.0": {
      "integrity": "sha512-b",
      "dependencies": ["react"]
    },
    "react@17.0.0": {
      "integrity": "sha512-c"
    }
  },
  "workspace": {
    "packageJson": {
      "dependencies": ["npm:box@1.0.0", "npm:react@17.0.0"]
    }
  }
}
`, more: installedInner},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			// react 18.0.0 in the new files, 17.0.0 in the old: peer ranges stay.
			newer := strings.NewReplacer("^17.0.0", "^17.0.0", "17.0.0\"", "18.0.0\"", "react@17.0.0", "react@18.0.0", ": 17.0.0", ": 18.0.0").Replace
			files := map[string]string{"package.json": manifest, tc.lockfile: tc.lock}
			for name, content := range tc.more {
				files[name] = content
			}
			writeFiles(t, root, files)
			a := New(Options{Home: t.TempDir(), Env: envMap(nil), OSV: osv.New(osv.Options{API: "http://127.0.0.1:1"})})
			loadDir(t, a, root)
			read := func(path string) ([]byte, error) {
				if filepath.Base(path) == "package.json" {
					return []byte(newer(manifest)), nil
				}
				return []byte(files[filepath.Base(path)]), nil
			}
			lockfile := filepath.Join(root, tc.lockfile)
			want := "inner 1.0.0 allows react ^17.0.0 only, gets 18.0.0"
			if tc.none {
				want = ""
			}
			if got := a.unmetNote(lockfile, []byte(tc.lock), []byte(newer(tc.lock)), read); got != want {
				t.Errorf("got %q, want %q", got, want)
			}
			// It was so before the edit.
			writeFiles(t, root, map[string]string{"package.json": newer(manifest)})
			if got := a.unmetNote(lockfile, []byte(newer(tc.lock)), []byte(newer(tc.lock)), read); got != "" {
				t.Errorf("unchanged: %q", got)
			}
		})
	}
}

const yarn1UnmetLock = `# yarn lockfile v1


box@1.0.0:
  version "1.0.0"
  dependencies:
    inner "~1.0.0"

inner@~1.0.0:
  version "1.0.0"

react@17.0.0:
  version "17.0.0"
`

var installedInner = map[string]string{
	"node_modules/inner/package.json": `{"name":"inner","version":"1.0.0","peerDependencies":{"react":"^17.0.0"}}`,
}
