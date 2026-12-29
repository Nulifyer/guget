package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// mavenRepository serves com.example:lib with versions 1.0.0 and 2.0.0 for the
// build under root, or fails when down is set.
func mavenRepository(t *testing.T, down bool) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case down:
			http.Error(w, "down", http.StatusInternalServerError)
		case strings.HasSuffix(r.URL.Path, "/com/example/lib/maven-metadata.xml"):
			w.Write([]byte(`<metadata><groupId>com.example</groupId><artifactId>lib</artifactId><versioning><versions><version>1.0.0</version><version>2.0.0</version></versions></versioning></metadata>`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/"
}

// update --version refuses a version no registry of the project has, as add
// --version does, and writes one it could not check.
func TestUpdateVersionRefusesAnUnpublishedVersion(t *testing.T) {
	const npmX = `{"name":"x","dist-tags":{"latest":"2.0.0"},"versions":{"1.0.0":{},"2.0.0":{}}}`
	for _, tc := range []struct {
		name, manifest, pkg, project string
		write                        func(t *testing.T, root string, down bool)
	}{
		{"nuget", "App.csproj", "Cmp.A", "App.csproj", func(t *testing.T, root string, down bool) {
			mustWriteFile(t, filepath.Join(root, "App.csproj"), netProject("Cmp.A", "1.0.0"))
			feed := newGoldenFeed(t, []goldenFeedPackage{nugetPackage("Cmp.A", "1.0.0", "2.0.0")}, false)
			url := feed.indexURL()
			if down {
				feed.Close()
			}
			mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+url+`"/></packageSources></configuration>`)
		}},
		{"npm", "package.json", "x", "web", func(t *testing.T, root string, down bool) {
			docs := map[string]string{"x": npmX}
			if down {
				docs["x"] = ""
			}
			srv, _ := npmRegistry(t, docs)
			mustWriteFile(t, filepath.Join(root, ".npmrc"), "registry="+srv.URL+"/\n")
			mustWriteFile(t, filepath.Join(root, "package.json"), `{"name":"web","dependencies":{"x":"^1.0.0"}}`)
		}},
		{"maven", "pom.xml", "com.example:lib", "demo", func(t *testing.T, root string, down bool) {
			t.Setenv("M2_HOME", "")
			mustWriteFile(t, filepath.Join(root, "pom.xml"), `<project><modelVersion>4.0.0</modelVersion><groupId>g</groupId><artifactId>demo</artifactId><version>1</version><repositories><repository><id>central</id><url>`+
				mavenRepository(t, down)+`</url></repository></repositories><dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>1.0.0</version></dependency></dependencies></project>`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := func(version string, down bool, more ...string) (ExitCode, string, bool) {
				isolateNuGetUser(t)
				isolateEcosystemHome(t)
				resetEcosystemsAfter(t)
				root := t.TempDir()
				tc.write(t, root, down)
				before := readFile(t, filepath.Join(root, tc.manifest))
				code, _, stderr := runHermetic(t, append([]string{"update", tc.pkg, "--version", version, "--project", root}, more...)...)
				return code, stderr, readFile(t, filepath.Join(root, tc.manifest)) != before
			}
			refusal := "edit refused: " + tc.pkg + " 99.0.0 is not published in the registries " + tc.project + " uses; the newest is 2.0.0"
			for _, more := range [][]string{nil, {"--dry-run"}} {
				if code, stderr, wrote := run("99.0.0", false, more...); code != ExitRefused || wrote || !strings.Contains(stderr, refusal) {
					t.Errorf("unpublished %v: code %d, wrote %v: %s", more, code, wrote, stderr)
				}
			}
			if code, stderr, wrote := run("2.0.0", false); code != ExitSuccess || !wrote {
				t.Errorf("published: code %d, wrote %v: %s", code, wrote, stderr)
			}
			if code, stderr, wrote := run("99.0.0", true); code != ExitPartial || !wrote || !strings.Contains(stderr, "cannot check that "+tc.pkg+" 99.0.0 is published: ") {
				t.Errorf("a registry that fails: code %d, wrote %v: %s", code, wrote, stderr)
			}
		})
	}
}

// One project whose registries lack the version stops the command for all, and
// is the one named. A registry without the package has no version of it.
func TestUpdateVersionWritesNoneWhenOneProjectCannotTakeIt(t *testing.T) {
	isolateEcosystemHome(t)
	resetEcosystemsAfter(t)
	has, _ := npmRegistry(t, map[string]string{"x": `{"name":"x","dist-tags":{"latest":"2.0.0"},"versions":{"1.0.0":{},"2.0.0":{}}}`})
	old, _ := npmRegistry(t, map[string]string{"x": `{"name":"x","dist-tags":{"latest":"1.0.0"},"versions":{"1.0.0":{}}}`})
	none, _ := npmRegistry(t, nil)
	for _, tc := range []struct{ registry, says string }{
		{old.URL, "edit refused: x 2.0.0 is not published in the registries b uses; the newest is 1.0.0"},
		{none.URL, "edit refused: x 2.0.0 is not published in the registries b uses"},
	} {
		root := writeWorkspace(t, map[string]string{
			"a/package.json": `{"name":"a","dependencies":{"x":"^1.0.0"}}`, "a/.npmrc": "registry=" + has.URL + "/\n",
			"b/package.json": `{"name":"b","dependencies":{"x":"^1.0.0"}}`, "b/.npmrc": "registry=" + tc.registry + "/\n",
		})
		code, _, stderr := runHermetic(t, "update", "x", "--version", "2.0.0", "--all", "--project", root)
		if code != ExitRefused || !strings.Contains(stderr, tc.says) || strings.Contains(stderr, "registries a uses") {
			t.Errorf("code %d: %s", code, stderr)
		}
		for _, dir := range []string{"a", "b"} {
			if got := readFile(t, filepath.Join(root, dir, "package.json")); strings.Contains(got, "2.0.0") {
				t.Errorf("%s was written: %s", dir, got)
			}
		}
	}
}

// A version that is unlisted or yanked is published: update --version writes
// it, also where add refuses it. A NuGet range is judged by what it allows.
func TestUpdateVersionWritesAMarkedVersion(t *testing.T) {
	root := linkedCLIRoot(t, map[string]string{"App.csproj": netProject("A", "1.0.0")}, []goldenFeedPackage{withUnlisted("A", "1.0.0", "2.0.0!")})
	code, _, stderr := runHermetic(t, "update", "A", "--version", "[9.0,)", "--project", root)
	if code != ExitRefused || !strings.Contains(stderr, "A [9.0,) is not published in the registries App.csproj uses") {
		t.Errorf("a range without a version: code %d: %s", code, stderr)
	}
	code, _, stderr = runHermetic(t, "update", "A", "--version", "2.0.0", "--project", root)
	if code != ExitSuccess || !strings.Contains(stderr, "A 2.0.0 is unlisted") || !strings.Contains(readFile(t, filepath.Join(root, "App.csproj")), `"2.0.0"`) {
		t.Errorf("unlisted: code %d: %s", code, stderr)
	}

	isolateEcosystemHome(t)
	resetEcosystemsAfter(t)
	root = t.TempDir()
	useCrateIndex(t, root, "log", "0.4.20", "0.5.0!")
	mustWriteFile(t, filepath.Join(root, "Cargo.toml"), "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\nlog = \"0.4.20\"\n")
	code, _, stderr = runHermetic(t, "update", "log", "--version", "0.5.0", "--project", root)
	if code != ExitSuccess || !strings.Contains(readFile(t, filepath.Join(root, "Cargo.toml")), `log = "0.5.0"`) {
		t.Errorf("yanked: code %d: %s", code, stderr)
	}
}
