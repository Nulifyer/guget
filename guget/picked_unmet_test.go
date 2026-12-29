package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	ui "github.com/nulifyer/guget/internal/ui"
)

// serveCrates serves crates, each version with its requirement on rt or "", as
// a sparse index, and returns its URL.
func serveCrates(t *testing.T, crates map[string][][2]string) string {
	t.Helper()
	server := serveHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/index/config.json" {
			fmt.Fprintf(w, `{"dl":"http://%s/dl"}`, r.Host)
			return
		}
		name := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		if _, ok := crates[name]; !ok || r.URL.Path != "/index/"+sparsePath(name) {
			http.NotFound(w, r)
			return
		}
		for _, v := range crates[name] {
			deps := ""
			if v[1] != "" {
				deps = fmt.Sprintf(`{"name":"rt","req":%q,"features":[],"optional":false,"default_features":true,"target":null,"kind":"normal"}`, v[1])
			}
			fmt.Fprintf(w, `{"name":%q,"vers":%q,"deps":[%s],"cksum":"%064d","features":{},"yanked":false}`+"\n", name, v[0], deps, 0)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// cratesFrom is the .cargo/config.toml that takes crates.io's crates from the
// index serveCrates serves at url.
func cratesFrom(url string) string {
	return "[source.crates-io]\nreplace-with = \"fake\"\n\n[source.fake]\nregistry = \"sparse+" + url + "/index/\"\n"
}

// servePython serves releases, each version with what it requires, "" for
// nothing, or "!" when its metadata cannot be read, and returns the URL whose
// /simple/ is the index.
func servePython(t *testing.T, releases map[string][][2]string) string {
	t.Helper()
	server := serveHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if file, ok := strings.CutPrefix(r.URL.Path, "/files/"); ok {
			parts := strings.Split(file, "-")
			for _, release := range releases[parts[0]] {
				if release[1] == "!" {
					http.Error(w, "down", http.StatusBadRequest)
					return
				}
				if release[0] == parts[1] {
					fmt.Fprintf(w, "Metadata-Version: 2.1\nName: %s\nVersion: %s\n", parts[0], release[0])
					if release[1] != "" {
						fmt.Fprintf(w, "Requires-Dist: %s\n", release[1])
					}
				}
			}
			return
		}
		name := strings.TrimPrefix(strings.Trim(r.URL.Path, "/"), "simple/")
		if releases[name] == nil {
			http.NotFound(w, r)
			return
		}
		var files []map[string]any
		var versions []string
		for _, release := range releases[name] {
			file := name + "-" + release[0] + "-py3-none-any.whl"
			versions = append(versions, release[0])
			files = append(files, map[string]any{"filename": file, "url": "http://" + r.Host + "/files/" + file, "hashes": map[string]string{}, "core-metadata": true})
		}
		w.Header().Set("Content-Type", "application/vnd.pypi.simple.v1+json")
		json.NewEncoder(w).Encode(map[string]any{"meta": map[string]string{"api-version": "1.1"}, "name": name, "files": files, "versions": versions})
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// pickedFeed: X 2.0.0 needs Y 3.0.0, Ghosted 2.0.0 a package no source has, and
// Capper allows X below 2.0.0 only, which restore only warns of (NU1608).
var pickedFeed = []goldenFeedPackage{
	nugetPackage("X", "1.0.0", "2.0.0 Y=[3.0.0,)", "3.0.0 Y=[3.0.0,)"),
	nugetPackage("Y", "1.0.0", "2.1.0", "3.0.0"),
	nugetPackage("Ghosted", "1.0.0", "2.0.0 Ghost=[1.0.0,)"),
	nugetPackage("Capper", "1.0.0 X=[1.0.0,2.0.0)"),
	nugetPackage("Asks", "1.0.0", "2.0.0 Broken=[1.0.0,)"),
	{id: "Broken", fail: "broken"},
}

func nugetFiles(files map[string]string) func(*testing.T) map[string]string {
	return func(t *testing.T) map[string]string {
		work := bulkCase{feeds: oneFeed(pickedFeed...), files: files}
		work.serve(t)
		return work.files
	}
}

// pickedDocs: plugin 2.0.0 asks for host ^2.0.0, and plugin 1.0.0 for ^1.0.0.
var pickedDocs = peerDocs{
	"host":   {{"1.0.0", ""}, {"1.5.0", ""}, {"2.0.0", ""}},
	"plugin": {{"1.0.0", `"host":"^1.0.0"`}, {"2.0.0", `"host":"^2.0.0"`}},
	"other":  {{"1.0.0", ""}},
	"asks":   {{"1.0.0", ""}, {"2.0.0", `"gone":"^2.0.0"`}},
}

// npmFiles are a package.json for manager with dependencies, "name spec", and
// with locked a package-lock.json that has them at 1.0.0.
func npmFiles(manager string, locked bool, dependencies ...string) func(*testing.T) map[string]string {
	return func(t *testing.T) map[string]string {
		work := bulkCase{npm: pickedDocs}
		work.serve(t)
		var declared, entries []string
		for _, d := range dependencies {
			name, spec, _ := strings.Cut(d, " ")
			declared = append(declared, fmt.Sprintf("%q:%q", name, spec))
			peers := ""
			if name == "plugin" {
				peers = `,"peerDependencies":{"host":"^1.0.0"}`
			}
			entries = append(entries, fmt.Sprintf(`"node_modules/%s":{"version":"1.0.0"%s}`, name, peers))
		}
		all := `"dependencies":{` + strings.Join(declared, ",") + `}`
		files := map[string]string{"package.json": strings.Replace(packageJSON("web", all), "{", `{"packageManager":"`+manager+`",`, 1)}
		if locked {
			files["package-lock.json"] = `{"name":"web","lockfileVersion":3,"packages":{"":{"name":"web",` + all + `},` + strings.Join(entries, ",") + `}}`
		}
		return files
	}
}

// cargoFiles are a crate with dependencies, "name requirement", of an index in
// which util 0.7.0 needs rt ^1.51.0 and old 1.0.0 needs rt ^1.0, <1.30.
func cargoFiles(dependencies ...string) func(*testing.T) map[string]string {
	return func(t *testing.T) map[string]string {
		isolateNuGetUser(t)
		isolateEcosystemHome(t)
		resetEcosystemsAfter(t)
		url := serveCrates(t, map[string][][2]string{
			"rt":   {{"0.9.0", ""}, {"1.20.0", ""}, {"1.51.0", ""}},
			"util": {{"0.6.0", "^1.0"}, {"0.7.0", "^1.51.0"}},
			"old":  {{"1.0.0", ">=1.0, <1.30"}},
			"asks": {{"1.0.0", ""}, {"2.0.0", "^1.0"}},
		})
		manifest := "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\n"
		for _, d := range dependencies {
			name, req, _ := strings.Cut(d, " ")
			manifest += name + " = \"" + req + "\"\n"
		}
		return map[string]string{"Cargo.toml": manifest, ".cargo/config.toml": cratesFrom(url)}
	}
}

// uvFiles are a uv project with dependencies of an index in which flasky 3.0.0
// needs clicky 8.1.3 and capper clicky below 8.1, and with lock, "name version"
// each, a uv.lock.
func uvFiles(dependencies []string, lock ...string) func(*testing.T) map[string]string {
	return func(t *testing.T) map[string]string {
		isolateNuGetUser(t)
		isolateEcosystemHome(t)
		resetEcosystemsAfter(t)
		url := servePython(t, map[string][][2]string{
			"clicky": {{"8.0.4", ""}, {"8.1.7", ""}},
			"flasky": {{"2.0.0", "clicky>=8.0"}, {"3.0.0", "clicky>=8.1.3"}},
			"capper": {{"1.0.0", "clicky<8.1"}},
			"broken": {{"1.0.0", ""}, {"2.0.0", "!"}},
		})
		files := map[string]string{"pyproject.toml": "[project]\nname = \"demo\"\nversion = \"0.1.0\"\nrequires-python = \">=3.9\"\ndependencies = [\"" +
			strings.Join(dependencies, "\", \"") + "\"]\n\n[[tool.uv.index]]\nname = \"fake\"\nurl = \"" + url + "/simple/\"\ndefault = true\n"}
		if len(lock) == 0 {
			return files
		}
		text, own := "version = 1\nrequires-python = \">=3.9\"\n", ""
		for _, p := range lock {
			name, version, _ := strings.Cut(p, " ")
			own += "{ name = \"" + name + "\" }, "
			text += "\n[[package]]\nname = \"" + name + "\"\nversion = \"" + version + "\"\nsource = { registry = \"" + url + "/simple/\" }\n"
			if name == "capper" {
				text += "dependencies = [{ name = \"clicky\" }]\n"
			}
		}
		files["uv.lock"] = text + "\n[[package]]\nname = \"demo\"\nversion = \"0.1.0\"\nsource = { virtual = \".\" }\ndependencies = [" + own + "]\n"
		return files
	}
}

// update --version and v write the version picked and warn, in the same words,
// of what the project's own tool would refuse about it. A version that fits, or
// that the tool installs all the same, is written without a word.
func TestAPickedVersionTheProjectCannotMeetIsWrittenWithAWarning(t *testing.T) {
	const fails = "; restore may fail"
	shared := map[string]string{"one/one.csproj": strings.Replace(shapeProject(`<ItemGroup><PackageReference Include="X" Version="$(V)"/><PackageReference Include="Y" Version="$(V)"/></ItemGroup>`),
		"<PropertyGroup>", "<PropertyGroup><V>1.0.0</V>", 1)}
	for _, tc := range []struct {
		name, pkg, version string
		files              func(*testing.T) map[string]string
		manifest, written  string
		want               string // or empty when nothing is said
	}{
		{"NuGet, declared lower", "X", "2.0.0", nugetFiles(map[string]string{"one/one.csproj": netProject("X", "1.0.0", "Y", "2.1.0")}), "one/one.csproj", `"X" Version="2.0.0"`,
			"X 2.0.0: it needs Y >=3.0.0, declared as 2.1.0 (one.csproj)" + fails},
		{"NuGet, no source has it", "Ghosted", "2.0.0", nugetFiles(map[string]string{"one/one.csproj": netProject("Ghosted", "1.0.0")}), "one/one.csproj", `"Ghosted" Version="2.0.0"`,
			"Ghosted 2.0.0: needs Ghost >=1.0.0, which no source has (one.csproj)" + fails},
		{"NuGet, a dependency that cannot be read", "Asks", "2.0.0", nugetFiles(map[string]string{"one/one.csproj": netProject("Asks", "1.0.0")}), "one/one.csproj", `"Asks" Version="2.0.0"`,
			"could not read Broken to check what the versions to write need"},
		{"NuGet, one that fits", "X", "2.0.0", nugetFiles(map[string]string{"one/one.csproj": netProject("X", "1.0.0", "Y", "3.0.0")}), "one/one.csproj", `"X" Version="2.0.0"`, ""},
		{"NuGet, a range restore only warns of", "X", "2.0.0", nugetFiles(map[string]string{"one/one.csproj": netProject("X", "1.0.0", "Capper", "1.0.0")}), "one/one.csproj", `"X" Version="2.0.0"`, ""},
		{"NuGet, a property moves both", "X", "3.0.0", nugetFiles(shared), "one/one.csproj", "<V>3.0.0</V>", ""},
		{"NuGet, a property moves both too low", "X", "2.0.0", nugetFiles(shared), "one/one.csproj", "<V>2.0.0</V>",
			"X 2.0.0: it needs Y >=3.0.0, declared as 1.0.0 (one.csproj)" + fails},

		{"npm, a peer", "plugin", "2.0.0", npmFiles("npm@11.0.0", false, "host ^1.0.0", "plugin ^1.0.0"), "package.json", `"plugin":"^2.0.0"`,
			"plugin 2.0.0: it needs host ^2.0.0, declared as ^1.0.0 (package.json)" + fails},
		{"npm, a peer range of another", "host", "2.0.0", npmFiles("npm@11.0.0", false, "host ^1.0.0", "plugin ~1.0.0", "other ^1.0.0"), "package.json", `"host":"^2.0.0"`,
			"host 2.0.0: it needs plugin >=2.0.0, declared as ~1.0.0 (package.json)" + fails},
		{"npm, the same in its lockfile", "host", "2.0.0", npmFiles("npm@11.0.0", true, "host ^1.0.0", "plugin ~1.0.0", "other ^1.0.0"), "package.json", `"host":"^2.0.0"`,
			"host 2.0.0: it needs plugin >=2.0.0, declared as ~1.0.0 (package.json)" + fails},
		{"npm, a peer that cannot be read", "asks", "2.0.0", npmFiles("npm@11.0.0", false, "asks ^1.0.0", "gone ^1.0.0"), "package.json", `"asks":"^2.0.0"`,
			"could not read gone to check what the versions to write need"},
		{"npm, one that fits", "host", "1.5.0", npmFiles("npm@11.0.0", false, "host ^1.0.0", "plugin ^1.0.0"), "package.json", `"host":"^1.5.0"`, ""},
		{"yarn, a peer it only warns of", "plugin", "2.0.0", npmFiles("yarn@1.22.22", false, "host ^1.0.0", "plugin ^1.0.0"), "package.json", `"plugin":"^2.0.0"`, ""},

		{"Cargo, one series", "util", "0.7.0", cargoFiles("rt =1.20.0", "util 0.6.0"), "Cargo.toml", `util = "0.7.0"`,
			"util 0.7.0: it needs rt ^1.51.0, declared as =1.20.0 (Cargo.toml)" + fails},
		{"Cargo, a requirement of another crate", "rt", "1.51.0", cargoFiles("rt 1.20.0", "old 1.0.0"), "Cargo.toml", `rt = "1.51.0"`,
			"rt 1.51.0: old 1.0.0 allows rt >=1.0, <1.30 only (Cargo.toml)" + fails},
		{"Cargo, another series", "util", "0.7.0", cargoFiles("rt =0.9.0", "util 0.6.0"), "Cargo.toml", `util = "0.7.0"`, ""},
		{"Cargo, a requirement a build can move in", "util", "0.7.0", cargoFiles("rt 1.20", "util 0.6.0"), "Cargo.toml", `util = "0.7.0"`, ""},

		{"uv, a narrowed range", "flasky", "3.0.0", uvFiles([]string{"clicky>=8.0,<8.1", "flasky>=2.0.0"}), "pyproject.toml", "flasky>=3.0.0",
			"flasky 3.0.0: it needs clicky >=8.1.3, declared as >=8.0,<8.1 (pyproject.toml)" + fails},
		{"uv, a locked package's requirement", "clicky", "8.1.7", uvFiles([]string{"clicky==8.0.4", "capper>=1.0.0"}, "clicky 8.0.4", "capper 1.0.0"), "pyproject.toml", "clicky==8.1.7",
			"clicky 8.1.7: capper 1.0.0 allows clicky <8.1 only (pyproject.toml)" + fails},
		{"uv, requirements that cannot be read", "broken", "2.0.0", uvFiles([]string{"broken>=1.0.0"}), "pyproject.toml", "broken>=2.0.0",
			"could not read broken to check what the versions to write need"},
		{"uv, one that fits", "flasky", "3.0.0", uvFiles([]string{"clicky>=8.0", "flasky>=2.0.0"}), "pyproject.toml", "flasky>=3.0.0", ""},
	} {
		t.Run(tc.name, bubble(func(t *testing.T) {
			files := tc.files(t)
			check := func(by, root string, said []string) {
				t.Helper()
				var got []string
				for _, line := range said {
					if strings.Contains(line, "may fail") {
						got = append(got, line)
					}
				}
				if tc.want == "" && len(got) > 0 || tc.want != "" && (len(got) != 1 || strings.Count(got[0], tc.want) != 1) {
					t.Errorf("%s warns %q, want %q", by, got, tc.want)
				}
				after := readFile(t, filepath.Join(root, filepath.FromSlash(tc.manifest)))
				if dry := strings.Contains(by, "--dry-run"); strings.Contains(strings.ReplaceAll(after, `": "`, `":"`), tc.written) == dry {
					t.Errorf("%s leaves:\n%s", by, after)
				}
			}
			for _, flags := range [][]string{{"--all"}, {"--file"}, {"--all", "--dry-run"}} {
				work := bulkCase{files: files}
				root := work.write(t)
				args := append([]string{"update", tc.pkg, "--version", tc.version, "--include-pinned", "--format", "json", "--project", root}, flags...)
				if flags[0] == "--file" {
					args = append(args, filepath.Join(root, filepath.FromSlash(tc.manifest)))
				}
				code, stdout, stderr := runHermetic(t, args...)
				if code != ExitSuccess {
					t.Fatalf("%q exits %d: %s", flags, code, stderr)
				}
				check(strings.Join(flags, " "), root, decodePlan(t, stdout).Warnings)
			}

			work := bulkCase{files: files}
			root := work.write(t)
			g := newGoldenApp(t, root, 200, 40)
			captureAppLog(t, g)
			g.selectProject("All Projects")
			g.m.focus = focusPackages
			g.selectPackage(tc.pkg)
			g.run(g.m.applyEcoVersion(selectedRow(g.m), tc.version, scopeSelected))
			g.settle()
			if g.m.confirmUpdate.active {
				g.handle(ui.KeyPress(ui.Key{Code: 'y', Text: "y"}))
				g.settle()
			}
			var said []string
			for _, line := range strings.Split(g.m.logPlainText(), "\n") {
				if strings.Contains(line, "Updated "+tc.pkg) {
					said = append(said, line)
				}
			}
			if len(said) != 1 {
				t.Errorf("the history has %q", said)
			}
			check("v", root, said)
			if tc.want != "" && !strings.HasPrefix(g.m.ctx.StatusLine, "▲") {
				t.Errorf("v's status is %q", g.m.ctx.StatusLine)
			}
		}))
	}
}

// The stable target says versions are taken usable or not, so it warns of no
// need: only a version the user picks does.
func TestTheStableTargetDoesNotWarnOfNeeds(t *testing.T) {
	for name, files := range map[string]func(*testing.T) map[string]string{
		"yarn":  npmFiles("yarn@1.22.22", false, "host ^1.0.0", "plugin ^1.0.0"),
		"Cargo": cargoFiles("rt =1.20.0", "util 0.6.0"),
		"uv":    uvFiles([]string{"clicky>=8.0,<8.1", "flasky>=2.0.0"}),
	} {
		t.Run(name, bubble(func(t *testing.T) {
			work := bulkCase{files: files(t)}
			pkg := map[string]string{"yarn": "plugin", "Cargo": "util", "uv": "flasky"}[name]
			_, _, stderr := runHermetic(t, "update", pkg, "--all", "--update-target", "stable", "--include-needed", "--project", work.write(t))
			if slices.ContainsFunc(strings.Split(stderr, "\n"), func(line string) bool { return strings.Contains(line, "restore may fail") }) {
				t.Errorf("it warns:\n%s", stderr)
			}
		}))
	}
}

// A picked version the declared range says already moves in the lockfile alone, when
// r runs: v says what stands in its way then too.
func TestAPickedLockfileMoveWarnsToo(t *testing.T) {
	bubble(func(t *testing.T) {
		work := bulkCase{files: uvFiles([]string{"clicky==8.*", "capper>=1.0.0"}, "clicky 8.0.4", "capper 1.0.0")(t)}
		g := newGoldenApp(t, work.write(t), 200, 40)
		g.m.focus = focusPackages
		g.selectPackage("clicky")
		g.run(g.m.applyEcoVersion(selectedRow(g.m), "8.1.7", scopeSelected))
		g.settle()
		if got := g.m.ctx.StatusLine; !strings.Contains(got, "waits for r") || strings.Count(got, "capper 1.0.0 allows clicky <8.1 only (pyproject.toml); restore may fail") != 1 {
			t.Errorf("status %q", got)
		}
	})(t)
}
