package main

// BASELINE frames of one npm workspace and one Cargo workspace, recorded
// from the code before the other ecosystems' rows move to the shared update
// computation (Wave 2, step 6). That step changes these frames on purpose:
// re-record them then, review the diff, and keep the change only where it is
// the intended one. Until then they guard against unintended changes like
// the NuGet frames do.
//
// Re-record with
//
//	GUGET_GOLDEN_RECORD=1 go test -run TestEcosystemBaselineFramesGolden .
//
// and review the diff of testdata/ecosystem-baseline-frames/.
//
// Normalized: the workspace root becomes <root> and the fake registries'
// ports become PPPPP. The registries send no publish times, because the age
// text reads the wall clock.

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestEcosystemBaselineFramesGolden(t *testing.T) {
	type frame struct {
		name          string
		width, height int
		project, pkg  string
	}
	for _, eco := range []struct {
		name   string
		setup  func(t *testing.T, root string)
		frames []frame
	}{
		{"npm", writeGoldenNPMWorkspace, []frame{
			{"npm-baseline-web-140x40", 140, 40, "@golden/web", "react"},
			{"npm-baseline-core-vulnerable-140x40", 140, 40, "@golden/core", "axios"},
			{"npm-baseline-root-deprecated-140x40", 140, 40, "golden-npm", "left-pad"},
			{"npm-baseline-all-projects-140x40", 140, 40, "All Projects", "lodash"},
			{"npm-baseline-web-80x24", 80, 24, "@golden/web", "lodash"},
		}},
		{"cargo", writeGoldenCargoWorkspace, []frame{
			{"cargo-baseline-app-140x40", 140, 40, "app", "rand"},
			{"cargo-baseline-util-pinned-140x40", 140, 40, "util", "regex"},
			{"cargo-baseline-all-projects-140x40", 140, 40, "All Projects", "serde"},
			{"cargo-baseline-app-80x24", 80, 24, "app", "serde"},
		}},
	} {
		for _, f := range eco.frames {
			t.Run(f.name, func(t *testing.T) {
				// A named root: the workspace root's directory name shows as
				// a project, and t.TempDir's own names are numbers.
				root := filepath.Join(t.TempDir(), "golden-"+eco.name)
				eco.setup(t, root)
				g := newGoldenApp(t, root, f.width, f.height)
				g.selectProject(f.project)
				g.selectPackage(f.pkg)
				assertGolden(t, "ecosystem-baseline-frames/"+f.name+".ans", g.frame(), stripFrame)
			})
		}
	}
}

// isolateEcosystemHome points the package managers' user configuration at an
// empty directory.
func isolateEcosystemHome(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CARGO_HOME", filepath.Join(home, ".cargo"))
	t.Setenv("NPM_CONFIG_USERCONFIG", filepath.Join(home, ".npmrc"))
	// The user's cache folder holds the lock files saves take: on Windows
	// it is LocalAppData, which USERPROFILE does not move.
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))
}

// writeGoldenNPMWorkspace writes an npm workspace (a root and two members)
// with its package-lock.json, served by a fake registry with a bulk advisory
// endpoint.
func writeGoldenNPMWorkspace(t *testing.T, root string) {
	t.Helper()
	isolateEcosystemHome(t)
	packuments := map[string]string{
		"react":    `{"name":"react","dist-tags":{"latest":"19.0.0"},"versions":{"18.2.0":{},"18.3.1":{},"19.0.0":{}}}`,
		"lodash":   `{"name":"lodash","dist-tags":{"latest":"4.17.21"},"versions":{"4.17.20":{},"4.17.21":{}}}`,
		"axios":    `{"name":"axios","dist-tags":{"latest":"1.7.0"},"versions":{"0.21.1":{},"0.21.4":{},"1.7.0":{}}}`,
		"left-pad": `{"name":"left-pad","dist-tags":{"latest":"1.3.0"},"versions":{"1.1.3":{"deprecated":"use String.prototype.padStart()"},"1.3.0":{"deprecated":"use String.prototype.padStart()"}}}`,
	}
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/-/npm/v1/security/advisories/bulk" {
			io.Copy(io.Discard, r.Body)
			io.WriteString(w, `{"axios":[{"id":1,"title":"Server-Side Request Forgery in axios","url":"https://github.com/advisories/GHSA-gold-en00-axios","severity":"high","vulnerable_versions":"<0.21.2"}]}`)
			return
		}
		if doc, ok := packuments[strings.TrimPrefix(r.URL.Path, "/")]; ok {
			io.WriteString(w, doc)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(registry.Close)
	t.Setenv("npm_config_registry", registry.URL+"/")
	files := map[string]string{
		"package.json": `{
  "name": "golden-npm",
  "private": true,
  "workspaces": ["packages/*"],
  "devDependencies": {
    "left-pad": "^1.1.0"
  }
}
`,
		"packages/web/package.json": `{
  "name": "@golden/web",
  "version": "1.0.0",
  "dependencies": {
    "@golden/core": "^1.0.0",
    "lodash": "4.17.20",
    "react": "^18.2.0"
  }
}
`,
		"packages/core/package.json": `{
  "name": "@golden/core",
  "version": "1.0.0",
  "dependencies": {
    "axios": "~0.21.1"
  }
}
`,
		"package-lock.json": fmt.Sprintf(`{
  "name": "golden-npm",
  "lockfileVersion": 3,
  "requires": true,
  "packages": {
    "": {
      "name": "golden-npm",
      "workspaces": ["packages/*"],
      "devDependencies": {"left-pad": "^1.1.0"}
    },
    "node_modules/@golden/core": {"resolved": "packages/core", "link": true},
    "node_modules/@golden/web": {"resolved": "packages/web", "link": true},
    "node_modules/axios": {"version": "0.21.1", "resolved": "%[1]s/axios/-/axios-0.21.1.tgz"},
    "node_modules/left-pad": {"version": "1.1.3", "resolved": "%[1]s/left-pad/-/left-pad-1.1.3.tgz", "dev": true},
    "node_modules/lodash": {"version": "4.17.20", "resolved": "%[1]s/lodash/-/lodash-4.17.20.tgz"},
    "node_modules/react": {"version": "18.2.0", "resolved": "%[1]s/react/-/react-18.2.0.tgz"},
    "packages/core": {"name": "@golden/core", "version": "1.0.0", "dependencies": {"axios": "~0.21.1"}},
    "packages/web": {"name": "@golden/web", "version": "1.0.0", "dependencies": {"@golden/core": "^1.0.0", "lodash": "4.17.20", "react": "^18.2.0"}}
  }
}
`, registry.URL),
	}
	for _, name := range goldenSortedKeys(files) {
		mustWriteFile(t, filepath.Join(root, filepath.FromSlash(name)), files[name])
	}
}

// writeGoldenCargoWorkspace writes a Cargo workspace (two members) with its
// Cargo.lock. .cargo/config.toml replaces crates.io with a fake sparse
// index, so nothing is asked of crates.io or OSV.
func writeGoldenCargoWorkspace(t *testing.T, root string) {
	t.Helper()
	isolateEcosystemHome(t)
	crates := map[string][]string{
		"serde":  {"1.0.100", "1.0.200"},
		"rand":   {"0.7.3", "0.8.5"},
		"regex":  {"1.5.4", "1.10.0"},
		"anyhow": {"1.0.40", "1.0.86"},
	}
	index := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/index/config.json" {
			fmt.Fprintf(w, `{"dl":"http://%s/dl","api":"http://%s"}`, r.Host, r.Host)
			return
		}
		name := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		versions, ok := crates[name]
		if !ok || r.URL.Path != "/index/"+sparsePath(name) {
			http.NotFound(w, r)
			return
		}
		for _, v := range versions {
			fmt.Fprintf(w, `{"name":%q,"vers":%q,"deps":[],"cksum":"%064d","features":{},"yanked":false}`+"\n", name, v, 0)
		}
	}))
	t.Cleanup(index.Close)
	lockEntry := func(name, version string) string {
		return fmt.Sprintf("[[package]]\nname = %q\nversion = %q\nsource = \"registry+https://github.com/rust-lang/crates.io-index\"\nchecksum = \"%064d\"\n\n", name, version, 0)
	}
	files := map[string]string{
		".cargo/config.toml": `[source.crates-io]
replace-with = "golden"

[source.golden]
registry = "sparse+` + index.URL + `/index/"
`,
		"Cargo.toml": `[workspace]
members = ["crates/app", "crates/util"]
resolver = "2"
`,
		"crates/app/Cargo.toml": `[package]
name = "app"
version = "0.1.0"
edition = "2021"

[dependencies]
rand = "0.7"
serde = "1.0.100"
util = { path = "../util" }
`,
		"crates/util/Cargo.toml": `[package]
name = "util"
version = "0.1.0"
edition = "2021"

[dependencies]
regex = "=1.5.4"

[dev-dependencies]
anyhow = "1"
`,
		"Cargo.lock": "# This file is automatically @generated by Cargo.\n# It is not intended for manual editing.\nversion = 3\n\n" +
			lockEntry("anyhow", "1.0.40") +
			"[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\n \"rand\",\n \"serde\",\n \"util\",\n]\n\n" +
			lockEntry("rand", "0.7.3") +
			lockEntry("regex", "1.5.4") +
			lockEntry("serde", "1.0.100") +
			"[[package]]\nname = \"util\"\nversion = \"0.1.0\"\ndependencies = [\n \"anyhow\",\n \"regex\",\n]\n",
	}
	for _, name := range goldenSortedKeys(files) {
		mustWriteFile(t, filepath.Join(root, filepath.FromSlash(name)), files[name])
	}
}

// sparsePath is a crate's file in a sparse index
// (https://doc.rust-lang.org/cargo/reference/registry-index.html#index-files).
func sparsePath(name string) string {
	switch len(name) {
	case 1:
		return "1/" + name
	case 2:
		return "2/" + name
	case 3:
		return "3/" + name[:1] + "/" + name
	}
	return name[:2] + "/" + name[2:4] + "/" + name
}
