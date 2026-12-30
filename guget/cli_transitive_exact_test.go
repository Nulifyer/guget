package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// update PACKAGE --version V, for a package no project declares, writes V or
// refuses: it never writes another version, nor a row for an edit it did not
// make.

// exactCase is a project of one tool that declares lib 1.0.0, which brings
// leaf 1.2.0 in and does not take leaf 2.0.0. Its registry has leaf 1.0.0,
// 1.1.0, 1.2.0 and 2.0.0, or answers nothing about leaf when down.
type exactCase struct {
	name, leaf string // leaf as the ecosystem names it
	project    string // as messages name it
	files      func(t *testing.T, root string, down bool) map[string]string
	lower      string // the file that has leaf 1.1.0, and
	lowerHas   string // what it says then, or
	lowerNo    string // why the version is refused
	upper      string // the same for leaf 2.0.0
	upperHas   string
	upperNo    string
	lowerWarns string
	// downWaits is set when only a lockfile move writes the version, which
	// needs the registry: it is left to --restore.
	downWaits bool
}

var exactVersions = []string{"1.0.0", "1.1.0", "1.2.0", "2.0.0"}

// exactNPM are the files of an npm-family project with lock, in which REG
// stands for the registry.
func exactNPM(manager, lockfile, lock string) func(*testing.T, string, bool) map[string]string {
	return func(t *testing.T, _ string, down bool) map[string]string {
		var server string
		srv := serveHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			name, version, one := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
			manifest := func(v string) string {
				deps := ""
				if name == "lib" {
					deps = `,"dependencies":{"leaf":"^1.0.0"}`
				}
				return fmt.Sprintf(`{"name":%q,"version":%q,"dist":{"tarball":"%s/%s/-/%s-%s.tgz","shasum":"%040d","integrity":"sha512-%s"}%s}`, name, v, server, name, name, v, 0, v, deps)
			}
			versions := map[string][]string{"lib": {"1.0.0"}, "leaf": exactVersions}[name]
			switch {
			case r.Method == http.MethodPost:
				fmt.Fprint(w, `{"leaf":[{"id":1,"url":"https://github.com/advisories/GHSA-aaaa-bbbb-cccc","title":"bad","severity":"high","vulnerable_versions":"<1.1.0"}]}`)
			case down && name == "leaf":
				http.Error(w, "down", http.StatusBadRequest)
			case strings.HasSuffix(version, ".tgz"):
				gz := gzip.NewWriter(w)
				archive := tar.NewWriter(gz)
				archive.WriteHeader(&tar.Header{Name: "package/package.json", Mode: 0o644, Size: 2})
				fmt.Fprint(archive, "{}")
				archive.Close()
				gz.Close()
			case one && slices.Contains(versions, version):
				fmt.Fprint(w, manifest(version))
			case !one && versions != nil:
				var all []string
				for _, v := range versions {
					all = append(all, fmt.Sprintf("%q:%s", v, manifest(v)))
				}
				fmt.Fprintf(w, `{"name":%q,"dist-tags":{"latest":%q},"versions":{%s}}`, name, versions[len(versions)-1], strings.Join(all, ","))
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)
		server = srv.URL
		return map[string]string{
			".npmrc":       "registry=" + srv.URL + "/\n",
			"package.json": "{\n  \"name\": \"app\",\n  \"version\": \"1.0.0\",\n  \"packageManager\": \"" + manager + "\",\n  \"dependencies\": {\n    \"lib\": \"1.0.0\"\n  }\n}\n",
			lockfile:       strings.ReplaceAll(lock, "REG", srv.URL),
		}
	}
}

// exactPython are the files of a project of tool with its lockfile.
func exactPython(tool string) func(*testing.T, string, bool) map[string]string {
	return func(t *testing.T, _ string, down bool) map[string]string {
		zeros := strings.Repeat("0", 64)
		requires := map[string]string{"lib": "Requires-Dist: leaf<2,>=1.0\n"}
		var server string
		srv := serveHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if file, ok := strings.CutPrefix(r.URL.Path, "/files/"); ok {
				parts := strings.Split(file, "-")
				fmt.Fprintf(w, "Metadata-Version: 2.1\nName: %s\nVersion: %s\n%s", parts[0], parts[1], requires[parts[0]])
				return
			}
			name := strings.TrimPrefix(strings.Trim(r.URL.Path, "/"), "simple/")
			versions := map[string][]string{"lib": {"1.0.0"}, "leaf": exactVersions}[name]
			switch {
			case versions == nil:
				http.NotFound(w, r)
				return
			case down && name == "leaf":
				http.Error(w, "down", http.StatusBadRequest)
				return
			}
			var files []map[string]any
			for _, v := range versions {
				wheel := name + "-" + v + "-py3-none-any.whl"
				files = append(files, map[string]any{"filename": wheel, "url": server + "/files/" + wheel, "size": 100,
					"hashes": map[string]string{"sha256": zeros}, "core-metadata": true, "upload-time": "2024-01-01T00:00:00.000000Z"})
			}
			w.Header().Set("Content-Type", "application/vnd.pypi.simple.v1+json")
			json.NewEncoder(w).Encode(map[string]any{"meta": map[string]string{"api-version": "1.1"}, "name": name, "files": files, "versions": versions})
		}))
		t.Cleanup(srv.Close)
		server = srv.URL
		index := srv.URL + "/simple/"
		manifest := "[project]\nname = \"app\"\nversion = \"0.1.0\"\nrequires-python = \">=3.9\"\ndependencies = [\"lib==1.0.0\"]\n"
		wheel := func(name, version string) string {
			return "files = [\n    {file = \"" + name + "-" + version + "-py3-none-any.whl\", hash = \"sha256:" + zeros + "\"},\n]\n"
		}
		var lock string
		switch tool {
		case "poetry":
			manifest += "\n[[tool.poetry.source]]\nname = \"fake\"\nurl = \"" + index + "\"\npriority = \"primary\"\n"
			hash := sha256.Sum256(fmt.Appendf(nil, `{"project": {"dependencies": ["lib==1.0.0"], "requires-python": ">=3.9"}, "tool": {"poetry": {"source": [{"name": "fake", "priority": "primary", "url": %q}]}}}`, index))
			entry := func(name, version, deps string) string {
				return "[[package]]\nname = \"" + name + "\"\nversion = \"" + version + "\"\ndescription = \"\"\noptional = false\npython-versions = \"*\"\ngroups = [\"main\"]\n" + wheel(name, version) +
					deps + "\n[package.source]\ntype = \"legacy\"\nurl = \"" + strings.TrimSuffix(index, "/") + "\"\nreference = \"fake\"\n\n"
			}
			lock = "# This file is automatically @generated by Poetry 2.5.3 and should not be changed by hand.\n\n" + entry("leaf", "1.2.0", "") + entry("lib", "1.0.0", "\n[package.dependencies]\nleaf = \">=1.0,<2\"\n") +
				"[metadata]\nlock-version = \"2.1\"\npython-versions = \">=3.9\"\ncontent-hash = \"" + fmt.Sprintf("%x", hash) + "\"\n"
		case "pdm":
			manifest += "\n[[tool.pdm.source]]\nname = \"pypi\"\nurl = \"" + index + "\"\nverify_ssl = true\n"
			hash := sha256.Sum256(fmt.Appendf(nil, `{"dependencies": ["lib==1.0.0"], "dev-dependencies": {}, "optional-dependencies": {}, "requires-python": ">=3.9", "resolution": {}, "sources": [{"name": "pypi", "url": %q, "verify_ssl": true}]}`, index))
			entry := func(name, version, deps string) string {
				return "\n[[package]]\nname = \"" + name + "\"\nversion = \"" + version + "\"\nsummary = \"\"\ngroups = [\"default\"]\n" + deps + wheel(name, version)
			}
			lock = "# This file is @generated by PDM.\n# It is not intended for manual editing.\n\n[metadata]\ngroups = [\"default\"]\nstrategy = [\"inherit_metadata\"]\nlock_version = \"4.6.0\"\ncontent_hash = \"sha256:" + fmt.Sprintf("%x", hash) +
				"\"\n\n[[metadata.targets]]\nrequires_python = \">=3.9\"\n" + entry("leaf", "1.2.0", "") + entry("lib", "1.0.0", "dependencies = [\n    \"leaf<2,>=1.0\",\n]\n")
		case "uv":
			t.Setenv("UV_INDEX_URL", index)
			entry := func(name, version, deps string) string {
				return "\n[[package]]\nname = \"" + name + "\"\nversion = \"" + version + "\"\nsource = { registry = \"" + index + "\" }\n" + deps +
					"wheels = [\n    { url = \"" + srv.URL + "/files/" + name + "-" + version + "-py3-none-any.whl\", hash = \"sha256:" + zeros + "\", size = 100, upload-time = \"2024-01-01T00:00:00Z\" },\n]\n"
			}
			lock = "version = 1\nrevision = 5\nrequires-python = \">=3.9\"\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\nsource = { virtual = \".\" }\ndependencies = [\n    { name = \"lib\" },\n]\n\n[package.metadata]\nrequires-dist = [{ name = \"lib\", specifier = \"==1.0.0\" }]\n" +
				entry("leaf", "1.2.0", "") + entry("lib", "1.0.0", "dependencies = [\n    { name = \"leaf\" },\n]\n")
		}
		return map[string]string{"pyproject.toml": manifest, tool + ".lock": lock}
	}
}

// exactJava are the files of a Maven or Gradle project whose repository also
// says what lib requires.
func exactJava(script string) func(*testing.T, string, bool) map[string]string {
	return func(t *testing.T, _ string, down bool) map[string]string {
		t.Setenv("M2_HOME", "")
		srv := serveHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/com/example/"), "/")
			versions := map[string][]string{"lib": {"1.0.0"}, "leaf": exactVersions}[parts[0]]
			switch {
			case versions == nil:
				http.NotFound(w, r)
			case parts[1] == "maven-metadata.xml" && down && parts[0] == "leaf":
				http.Error(w, "down", http.StatusBadRequest)
			case parts[1] == "maven-metadata.xml":
				fmt.Fprintf(w, "<metadata><versioning><versions><version>%s</version></versions></versioning></metadata>", strings.Join(versions, "</version><version>"))
			case len(parts) == 3 && strings.HasSuffix(parts[2], ".pom") && slices.Contains(versions, parts[1]):
				deps := ""
				if parts[0] == "lib" {
					deps = "<dependencies><dependency><groupId>com.example</groupId><artifactId>leaf</artifactId><version>1.2.0</version></dependency></dependencies>"
				}
				fmt.Fprintf(w, "<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId><artifactId>%s</artifactId><version>%s</version>%s</project>", parts[0], parts[1], deps)
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)
		if script == "pom.xml" {
			return map[string]string{script: `<project>
  <modelVersion>4.0.0</modelVersion>
  <groupId>g</groupId>
  <artifactId>app</artifactId>
  <version>1</version>
  <repositories><repository><id>central</id><url>` + srv.URL + `/</url></repository></repositories>
  <dependencies>
    <dependency>
      <groupId>com.example</groupId>
      <artifactId>lib</artifactId>
      <version>1.0.0</version>
    </dependency>
  </dependencies>
</project>
`}
		}
		return map[string]string{"settings.gradle": "rootProject.name = 'app'\n", script: "plugins {\n    id 'java'\n}\nrepositories {\n    maven {\n        url '" + srv.URL + "/'\n        allowInsecureProtocol = true\n    }\n}\ndependencies {\n    implementation 'com.example:lib:1.0.0'\n}\n"}
	}
}

// withoutCrate is the index at url, which fails when asked for crate.
func withoutCrate(t *testing.T, url, crate string) string {
	srv := serveHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/"+crate) {
			http.Error(w, "down", http.StatusBadRequest)
			return
		}
		http.Redirect(w, r, url+r.URL.Path, http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func exactCases() []exactCase {
	const npmLock = `{"name":"app","version":"1.0.0","lockfileVersion":3,"requires":true,"packages":{"":{"name":"app","version":"1.0.0","dependencies":{"lib":"1.0.0"}},"node_modules/leaf":{"version":"1.2.0","resolved":"REG/leaf/-/leaf-1.2.0.tgz","integrity":"sha512-1.2.0"},"node_modules/lib":{"version":"1.0.0","resolved":"REG/lib/-/lib-1.0.0.tgz","integrity":"sha512-1.0.0","dependencies":{"leaf":"^1.0.0"}}}}`
	const yarnLock = "# THIS IS AN AUTOGENERATED FILE. DO NOT EDIT THIS FILE DIRECTLY.\n# yarn lockfile v1\n\n\nleaf@^1.0.0:\n  version \"1.2.0\"\n  resolved \"REG/leaf/-/leaf-1.2.0.tgz#0000000000000000000000000000000000000000\"\n  integrity sha512-1.2.0\n\nlib@1.0.0:\n  version \"1.0.0\"\n  resolved \"REG/lib/-/lib-1.0.0.tgz#0000000000000000000000000000000000000000\"\n  integrity sha512-1.0.0\n  dependencies:\n    leaf \"^1.0.0\"\n"
	const pnpmLock = "lockfileVersion: '9.0'\n\nsettings:\n  autoInstallPeers: true\n  excludeLinksFromLockfile: false\n\nimporters:\n\n  .:\n    dependencies:\n      lib:\n        specifier: 1.0.0\n        version: 1.0.0\n\npackages:\n\n  leaf@1.2.0:\n    resolution: {integrity: sha512-1.2.0}\n\n  lib@1.0.0:\n    resolution: {integrity: sha512-1.0.0}\n\nsnapshots:\n\n  leaf@1.2.0: {}\n\n  lib@1.0.0:\n    dependencies:\n      leaf: 1.2.0\n"
	const bunLock = "{\n  \"lockfileVersion\": 1,\n  \"configVersion\": 1,\n  \"workspaces\": {\n    \"\": {\n      \"name\": \"app\",\n      \"dependencies\": {\n        \"lib\": \"1.0.0\",\n      },\n    },\n  },\n  \"packages\": {\n    \"leaf\": [\"leaf@1.2.0\", \"REG/leaf/-/leaf-1.2.0.tgz\", {}, \"sha512-1.2.0\"],\n\n    \"lib\": [\"lib@1.0.0\", \"REG/lib/-/lib-1.0.0.tgz\", { \"dependencies\": { \"leaf\": \"^1.0.0\" } }, \"sha512-1.0.0\"],\n  }\n}\n"
	manifest := func(manager, lockfile, lock string) exactCase {
		return exactCase{name: strings.Split(manager, "@")[0], leaf: "leaf", project: "app", files: exactNPM(manager, lockfile, lock),
			lower: "package.json", lowerHas: `"leaf": "1.1.0"`, upper: "package.json", upperHas: `"leaf": "2.0.0"`}
	}
	npm := manifest("npm@11.0.0", "package-lock.json", npmLock)
	npm.lower, npm.lowerHas = "package-lock.json", "leaf-1.1.0.tgz"
	return []exactCase{
		npm, manifest("yarn@1.22.22", "yarn.lock", yarnLock), manifest("pnpm@10.0.0", "pnpm-lock.yaml", pnpmLock), manifest("bun@1.3.0", "bun.lock", bunLock),
		{name: "cargo", leaf: "rt", project: "app", files: func(t *testing.T, _ string, down bool) map[string]string {
			crates := map[string][][2]string{"lib": {{"1.0.0", "^1.0.0"}}}
			for _, v := range exactVersions {
				crates["rt"] = append(crates["rt"], [2]string{v, ""})
			}
			url := serveCrates(t, crates)
			if down {
				url = withoutCrate(t, url, "rt")
			}
			return map[string]string{
				"Cargo.toml":         "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\nlib = \"1.0.0\"\n",
				".cargo/config.toml": cratesFrom(url),
				"Cargo.lock":         cargoTestLock(cargoTestPkg("app", "0.1.0", "lib"), cargoTestRegistryPkg("lib", "1.0.0")+"dependencies = [\n \"rt\",\n]\n", cargoTestRegistryPkg("rt", "1.2.0")),
			}
		}, lower: "Cargo.lock", lowerHas: "name = \"rt\"\nversion = \"1.1.0\"", upperNo: "2.0.0 is not allowed by lib 1.0.0 (^1.0.0)", downWaits: true},
		{name: "uv", leaf: "leaf", project: "app", files: exactPython("uv"), lower: "uv.lock", lowerHas: "name = \"leaf\"\nversion = \"1.1.0\"", upper: "pyproject.toml", upperHas: `"leaf==2.0.0"`, downWaits: true},
		{name: "pdm", leaf: "leaf", project: "app", files: exactPython("pdm"), lower: "pdm.lock", lowerHas: "name = \"leaf\"\nversion = \"1.1.0\"", upper: "pyproject.toml", upperHas: `leaf = "==2.0.0"`},
		{name: "poetry", leaf: "leaf", project: "app", files: exactPython("poetry"), lower: "poetry.lock", lowerHas: "name = \"leaf\"\nversion = \"1.1.0\"", upperNo: "2.0.0 is not allowed by lib 1.0.0"},
		{name: "maven", leaf: "com.example:leaf", project: "app", files: exactJava("pom.xml"), lower: "pom.xml", lowerHas: "<artifactId>leaf</artifactId>\n        <version>1.1.0</version>", upper: "pom.xml", upperHas: "<artifactId>leaf</artifactId>\n        <version>2.0.0</version>"},
		{name: "gradle", leaf: "com.example:leaf", project: "app", files: exactJava("build.gradle"), lowerNo: "com.example:lib 1.0.0 needs com.example:leaf 1.2.0, and the highest version asked for wins", upper: "build.gradle", upperHas: "constraints { implementation 'com.example:leaf:2.0.0' }"},
		{name: "go", leaf: "example.com/leaf", project: "app", files: func(t *testing.T, _ string, _ bool) map[string]string {
			mods := map[string]string{"lib@v1.0.0": "module example.com/lib\n\ngo 1.22\n\nrequire example.com/leaf v1.2.0\n"}
			for _, v := range []string{"v1.0.0", "v1.1.0", "v1.2.0", "v1.3.0"} {
				mods["leaf@"+v] = "module example.com/leaf\n\ngo 1.22\n"
			}
			serveGoModules(t, mods, map[string]string{"lib": "v1.0.0", "leaf": "v1.3.0"})
			t.Setenv("GOMODCACHE", t.TempDir())
			return map[string]string{"go.mod": "module example.com/app\n\ngo 1.22\n\nrequire example.com/lib v1.0.0\n", "main.go": "package main\n\nimport _ \"example.com/lib\"\n\nfunc main() {}\n"}
		}, lowerNo: "example.com/lib v1.0.0 needs v1.2.0, which the build uses already", upper: "go.mod", upperHas: "example.com/leaf v1.3.0"},
		{name: "nuget", leaf: "Leaf", project: "App.csproj", files: func(t *testing.T, root string, _ bool) map[string]string {
			isolateNuGetUser(t)
			feed := newGoldenFeed(t, []goldenFeedPackage{nugetPackage("Lib", "1.0.0"), nugetPackage("Leaf", exactVersions...)}, false)
			writeAssetsFile(t, filepath.Join(root, "App.csproj"), assetsTarget{framework: "net8.0", refs: map[string]string{"Lib": "1.0.0"},
				libraries: map[string]map[string]string{"Lib/1.0.0": {"Leaf": "[1.2.0, )"}, "Leaf/1.2.0": nil}})
			return map[string]string{"App.csproj": netProject("Lib", "1.0.0"), "NuGet.Config": `<configuration><packageSources><clear/><add key="local" value="` + feed.indexURL() + `"/></packageSources></configuration>`}
		}, lower: "App.csproj", lowerHas: `"Leaf" Version="1.1.0"`, lowerWarns: "Leaf 1.1.0: Lib 1.0.0 needs Leaf ", upper: "App.csproj", upperHas: `"Leaf" Version="2.0.0"`},
	}
}

// exactRun writes c's project, runs update leaf --version for each of
// versions in turn, without --version for "", and returns what the last one said and its files before
// and after.
func exactRun(t *testing.T, c exactCase, down bool, versions ...string) (code ExitCode, doc planDocument, stderr string, before, after map[string]string) {
	t.Helper()
	isolateEcosystemHome(t)
	resetEcosystemsAfter(t)
	root := t.TempDir()
	files := c.files(t, root, down)
	for name, body := range files {
		mustWriteFile(t, filepath.Join(root, filepath.FromSlash(name)), body)
	}
	read := func() map[string]string {
		out := map[string]string{}
		for name := range files {
			out[name] = readFile(t, filepath.Join(root, filepath.FromSlash(name)))
		}
		return out
	}
	for _, version := range versions {
		if c.name == "go" {
			version = "v" + version
		}
		before = read()
		var stdout string
		args := []string{"update", c.leaf, "--project", root, "--format", "json"}
		if version != "" {
			args = append(args, "--version", version)
		}
		code, stdout, stderr = runHermetic(t, args...)
		doc = decodePlan(t, stdout)
	}
	return code, doc, stderr, before, read()
}

func TestUpdateTransitiveRefusesAnUnpublishedVersion(t *testing.T) {
	for _, c := range exactCases() {
		t.Run(c.name, func(t *testing.T) {
			code, doc, stderr, before, after := exactRun(t, c, false, "99.0.0")
			if code != ExitRefused || !maps.Equal(before, after) || len(doc.Changes) != 0 {
				t.Errorf("code %d, changes %+v: %s", code, doc.Changes, stderr)
			}
			if want := " is not published in the registries "; !strings.Contains(stderr, want) || !strings.Contains(stderr, "; the newest is ") {
				t.Errorf("no %q in %s", want, stderr)
			}
		})
	}
}

// A registry that does not answer leaves the version unchecked: it is written
// with a warning, and exits 7.
func TestUpdateTransitiveWritesAVersionItCouldNotCheck(t *testing.T) {
	for _, c := range exactCases() {
		if c.name == "go" || c.name == "nuget" || c.name == "gradle" {
			continue // their graphs come from the registry too
		}
		t.Run(c.name, func(t *testing.T) {
			code, doc, stderr, before, after := exactRun(t, c, true, "1.1.0")
			if !strings.Contains(stderr, "cannot check that "+c.leaf+" 1.1.0 is published: ") {
				t.Errorf("no warning: %s", stderr)
			}
			if c.name == "poetry" { // nothing but the lockfile holds it
				if code != ExitRefused || !maps.Equal(before, after) {
					t.Errorf("code %d: %s", code, stderr)
				}
				return
			}
			if code != ExitPartial || maps.Equal(before, after) != c.downWaits {
				t.Errorf("code %d, changes %+v: %s", code, doc.Changes, stderr)
			}
			if waits := len(doc.LockfilesBehind) == 1 && len(doc.LockfilesBehind[0].PendingMoves) == 1; waits != c.downWaits {
				t.Errorf("lockfilesBehind %+v", doc.LockfilesBehind)
			}
		})
	}
}

// checkFixRows checks that doc has one row at version for each file that
// differs between before and after, and no other.
func checkFixRows(t *testing.T, doc planDocument, version string, before, after map[string]string) {
	t.Helper()
	var rows, wrote []string
	for _, row := range doc.Changes {
		if strings.TrimPrefix(row.Version, "v") != version {
			t.Errorf("row at %s, want %s: %+v", row.Version, version, row)
		}
		rows = append(rows, filepath.Base(row.Path))
	}
	for name := range after {
		if after[name] != before[name] {
			wrote = append(wrote, filepath.Base(name))
		}
	}
	slices.Sort(rows)
	slices.Sort(wrote)
	if !slices.Equal(rows, wrote) {
		t.Errorf("rows for %q, wrote %q", rows, wrote)
	}
}

// nupkgFeed is the URL of a NuGet feed that serves the .nupkg files of
// packages: Leaf, and Lib, which needs Leaf 1.2.0.
func nupkgFeed(t *testing.T, packages map[string][]string) string {
	var url string
	srv := serveHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v3/index.json" {
			fmt.Fprintf(w, `{"version":"3.0.0","resources":[{"@id":"%[1]s/registration/","@type":"RegistrationsBaseUrl/3.6.0"},{"@id":"%[1]s/flat/","@type":"PackageBaseAddress/3.0.0"}]}`, url)
			return
		}
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(parts) < 3 || packages[parts[1]] == nil {
			http.NotFound(w, r)
			return
		}
		id, versions := parts[1], packages[parts[1]]
		nuspec := func(version string) string {
			deps := `<dependencies><group targetFramework="net8.0"/></dependencies>`
			if id == "lib" {
				deps = `<dependencies><group targetFramework="net8.0"><dependency id="Leaf" version="1.2.0"/></group></dependencies>`
			}
			name := strings.ToUpper(id[:1]) + id[1:]
			return `<?xml version="1.0"?><package xmlns="http://schemas.microsoft.com/packaging/2013/05/nuspec.xsd"><metadata><id>` + name + `</id><version>` + version + `</version><authors>a</authors><description>d</description>` + deps + `</metadata></package>`
		}
		switch last := parts[len(parts)-1]; {
		case parts[0] == "registration":
			var items []string
			for _, v := range versions {
				items = append(items, fmt.Sprintf(`{"catalogEntry":{"id":%q,"version":%q,"listed":true}}`, id, v))
			}
			fmt.Fprintf(w, `{"count":1,"items":[{"count":%d,"lower":%q,"upper":%q,"items":[%s]}]}`, len(items), versions[0], versions[len(versions)-1], strings.Join(items, ","))
		case last == "index.json":
			json.NewEncoder(w).Encode(map[string]any{"versions": versions})
		case strings.HasSuffix(last, ".nuspec"):
			fmt.Fprint(w, nuspec(parts[2]))
		case strings.HasSuffix(last, ".nupkg"):
			z := zip.NewWriter(w)
			if f, err := z.Create(id + ".nuspec"); err == nil {
				fmt.Fprint(f, nuspec(parts[2]))
			}
			z.Close()
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	url = srv.URL
	return url
}

// An override's lockfile has a row of its own, as a declared package's has.
func TestOverrideListsTheLockfileItWrites(t *testing.T) {
	const berry = "# This file is generated by running \"yarn install\" inside your project.\n# Manual changes might be lost - proceed with caution!\n\n__metadata:\n  version: 8\n  cacheKey: 10c0\n\n\"app@workspace:.\":\n  version: 0.0.0-use.local\n  resolution: \"app@workspace:.\"\n  dependencies:\n    lib: \"npm:1.0.0\"\n  languageName: unknown\n  linkType: soft\n\n\"leaf@npm:^1.0.0\":\n  version: 1.2.0\n  resolution: \"leaf@npm:1.2.0\"\n  checksum: 10c0/00\n  languageName: node\n  linkType: hard\n\n\"lib@npm:1.0.0\":\n  version: 1.0.0\n  resolution: \"lib@npm:1.0.0\"\n  dependencies:\n    leaf: \"npm:^1.0.0\"\n  checksum: 10c0/00\n  languageName: node\n  linkType: hard\n"
	const nugetLock = `{
  "version": %d,
  "dependencies": {
    "net8.0": {
      "Lib": {
        "type": "Direct",
        "requested": "[1.0.0, )",
        "resolved": "1.0.0",
        "contentHash": "AAAA",
        "dependencies": {
          "Leaf": "1.2.0"
        }
      },
      "Leaf": {
        "type": "Transitive",
        "resolved": "1.2.0",
        "contentHash": "AAAA"
      }
    }
  }
}`
	nuget := func(props, reference string, format int) func(*testing.T, string, bool) map[string]string {
		return func(t *testing.T, root string, _ bool) map[string]string {
			isolateNuGetUser(t)
			t.Setenv("NUGET_PACKAGES", t.TempDir())
			feed := nupkgFeed(t, map[string][]string{"lib": {"1.0.0"}, "leaf": exactVersions})
			writeAssetsFile(t, filepath.Join(root, "App.csproj"), assetsTarget{framework: "net8.0", refs: map[string]string{"Lib": "1.0.0"},
				libraries: map[string]map[string]string{"Lib/1.0.0": {"Leaf": "[1.2.0, )"}, "Leaf/1.2.0": nil}})
			files := map[string]string{"packages.lock.json": fmt.Sprintf(nugetLock, format),
				"App.csproj":   `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework><RestorePackagesWithLockFile>true</RestorePackagesWithLockFile></PropertyGroup><ItemGroup>` + reference + `</ItemGroup></Project>`,
				"NuGet.Config": `<configuration><packageSources><clear/><add key="local" value="` + feed + `/v3/index.json" allowInsecureConnections="true"/></packageSources></configuration>`}
			if props != "" {
				files["Directory.Packages.props"] = props
			}
			return files
		}
	}
	yarn := func(t *testing.T, root string, down bool) map[string]string {
		files := exactNPM("yarn@4.5.0", "yarn.lock", berry)(t, root, down)
		registry := strings.TrimSuffix(strings.TrimPrefix(files[".npmrc"], "registry="), "/\n")
		files[".yarnrc.yml"] = "npmRegistryServer: \"" + registry + "\"\nunsafeHttpWhitelist: [\"127.0.0.1\"]\n"
		return files
	}
	gradle := func(t *testing.T, root string, down bool) map[string]string {
		files := exactJava("build.gradle")(t, root, down)
		files["build.gradle"] += "dependencyLocking {\n    lockAllConfigurations()\n}\n"
		files["gradle/wrapper/gradle-wrapper.properties"] = "distributionUrl=https\\://services.gradle.org/distributions/gradle-9.9.4-bin.zip\n"
		at := "=compileClasspath,runtimeClasspath,testCompileClasspath,testRuntimeClasspath\n"
		files["gradle.lockfile"] = "# This is a Gradle generated file for dependency locking.\n# Manual edits can break the build and are not advised.\n# This file is expected to be part of source control.\n# To regenerate this file, run: ./gradlew :dependencies --write-locks\ncom.example:leaf:1.2.0" + at + "com.example:lib:1.0.0" + at + "empty=annotationProcessor,testAnnotationProcessor\n"
		return files
	}
	for _, c := range []struct {
		exactCase
		want string
	}{
		{exactCase{name: "yarn berry", leaf: "leaf", files: yarn}, "yarn.lock leaf 2.0.0"},
		{exactCase{name: "nuget", leaf: "Leaf", files: nuget("", `<PackageReference Include="Lib" Version="1.0.0"/>`, 1)}, "packages.lock.json Leaf 2.0.0"},
		{exactCase{name: "nuget central pin", leaf: "Leaf", files: nuget(fmt.Sprintf(pinnedCentral, "", `<PackageVersion Include="Lib" Version="1.0.0"/>`), `<PackageReference Include="Lib"/>`, 2)}, "packages.lock.json Leaf 2.0.0"},
		{exactCase{name: "gradle", leaf: "com.example:leaf", files: gradle}, "gradle.lockfile com.example:leaf 2.0.0"},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, doc, stderr, before, after := exactRun(t, c.exactCase, false, "2.0.0")
			if got := lockRows(doc); code != ExitSuccess || !slices.Equal(got, []string{c.want}) {
				t.Errorf("code %d, lockfile rows %q, want %q: %s", code, got, c.want, stderr)
			}
			checkFixRows(t, doc, "2.0.0", before, after)
		})
	}
}

func TestUpdateTransitiveWritesExactlyTheVersion(t *testing.T) {
	for _, c := range exactCases() {
		for _, want := range []struct{ version, file, has, refusal, warning string }{
			{"1.1.0", c.lower, c.lowerHas, c.lowerNo, c.lowerWarns},
			{"2.0.0", c.upper, c.upperHas, c.upperNo, ""},
		} {
			t.Run(c.name+" "+want.version, func(t *testing.T) {
				version := want.version
				if c.name == "go" && version == "2.0.0" {
					version = "1.3.0" // v2 is another module
				}
				code, doc, stderr, before, after := exactRun(t, c, false, version)
				if want.refusal != "" {
					if code != ExitRefused || !maps.Equal(before, after) || len(doc.Changes) != 0 || !strings.Contains(stderr, want.refusal) {
						t.Errorf("code %d, changes %+v, want the refusal %q: %s", code, doc.Changes, want.refusal, stderr)
					}
					return
				}
				if code != ExitSuccess || !strings.Contains(after[want.file], want.has) {
					t.Errorf("code %d, no %q in %s: %s\n%s", code, want.has, want.file, stderr, after[want.file])
				}
				checkFixRows(t, doc, version, before, after)
				if want.warning != "" && !strings.Contains(stderr, want.warning) {
					t.Errorf("no %q in %s", want.warning, stderr)
				}
			})
		}
	}
}

// Asked for the version it has, a package is left alone. Go requires it at that
// version, as go get does.
func TestUpdateTransitiveToItsOwnVersionChangesNothing(t *testing.T) {
	for _, c := range exactCases() {
		t.Run(c.name, func(t *testing.T) {
			code, doc, stderr, before, after := exactRun(t, c, false, "1.2.0")
			if c.name == "go" {
				if code != ExitSuccess || len(doc.Changes) != 1 || !strings.Contains(after["go.mod"], "example.com/leaf v1.2.0") {
					t.Errorf("code %d, changes %+v: %s", code, doc.Changes, stderr)
				}
				return
			}
			if code != ExitSuccess || !maps.Equal(before, after) || len(doc.Changes) != 0 || !strings.Contains(stderr, alreadyThere) {
				t.Errorf("code %d, changes %+v: %s", code, doc.Changes, stderr)
			}
		})
	}
}

// A package an override sets stays in reach of update PACKAGE, which moves
// that override: up, down, and off a version nothing has.
func TestUpdateMovesTheOverrideItWrote(t *testing.T) {
	for _, c := range exactCases() {
		if c.upperHas == "" || c.name == "go" {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			code, doc, stderr, before, after := exactRun(t, c, false, "2.0.0", "1.2.0")
			has := strings.Replace(c.upperHas, "2.0.0", "1.2.0", 1)
			if code != ExitSuccess || strings.Count(after[c.upper], has) != 1 || strings.Contains(after[c.upper], c.upperHas) {
				t.Errorf("code %d: %s\n%s", code, stderr, after[c.upper])
			}
			checkFixRows(t, doc, "1.2.0", before, after)
		})
		if !slices.Contains([]string{"npm", "yarn", "pnpm", "bun", "uv", "pdm"}, c.name) {
			continue
		}
		t.Run(c.name+", a version nothing has", func(t *testing.T) {
			broken := c
			broken.files = func(t *testing.T, root string, down bool) map[string]string {
				files := c.files(t, root, down)
				switch c.name {
				case "yarn":
					files["package.json"] = strings.Replace(files["package.json"], "\n}\n", ",\n  \"resolutions\": {\n    \"**/leaf\": \"99.0.0\"\n  }\n}\n", 1)
				case "pnpm":
					files["package.json"] = strings.Replace(files["package.json"], "\n}\n", ",\n  \"pnpm\": {\n    \"overrides\": {\n      \"leaf\": \"99.0.0\"\n    }\n  }\n}\n", 1)
				case "uv":
					files["pyproject.toml"] += "\n[tool.uv]\noverride-dependencies = [\"leaf==99.0.0\"]\n"
				case "pdm":
					files["pyproject.toml"] += "\n[tool.pdm.resolution.overrides]\nleaf = \"99.0.0\"\n"
				default:
					files["package.json"] = strings.Replace(files["package.json"], "\n}\n", ",\n  \"overrides\": {\n    \"leaf\": \"99.0.0\"\n  }\n}\n", 1)
				}
				return files
			}
			code, doc, stderr, before, after := exactRun(t, broken, false, "1.1.0")
			if code != ExitSuccess || strings.Contains(after[c.upper], "99.0.0") || !strings.Contains(after[c.upper], "1.1.0") {
				t.Errorf("code %d, changes %+v: %s\n%s", code, doc.Changes, stderr, after[c.upper])
			}
			checkFixRows(t, doc, "1.1.0", before, after)
		})
	}
}

// Without --version, the fix of a vulnerable version an override sets moves
// that override too.
func TestUpdateFixesTheVulnerableOverride(t *testing.T) {
	for _, c := range exactCases() {
		if c.upper != "package.json" {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			code, doc, stderr, _, after := exactRun(t, c, false, "2.0.0", "1.0.0", "")
			if code != ExitSuccess || strings.Count(after[c.upper], `"leaf": "1.1.0"`) != 1 || strings.Contains(after[c.upper], `"leaf": "1.0.0"`) {
				t.Errorf("code %d, changes %+v: %s\n%s", code, doc.Changes, stderr, after[c.upper])
			}
		})
	}
}
