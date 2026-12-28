package ecosystem_test

// Overrides planned one on top of another (PackageManager's pending) must
// write what the same ones write one after the other.

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

const nugetPackages = "Directory.Packages.props"

// overrideWorkspaces have, for each way an adapter writes an override, the
// project that takes it, a second one that shares the file it is written
// in where a workspace has one, and the refusal of a second version there.
var overrideWorkspaces = []struct {
	name, adapter   string
	files           map[string]string
	manifest, other string
	names           [2]string
	versions        [2]string
	file            string
	place           string
	pending, wanted string // "" where the highest stays
}{
	{"npm", "npm", map[string]string{
		"package.json":      "{\n  \"name\": \"root\",\n  \"private\": true,\n  \"workspaces\": [\"a\", \"b\"]\n}\n",
		"package-lock.json": "{\"name\": \"root\", \"lockfileVersion\": 3, \"packages\": {}}\n",
		"a/package.json":    "{\n  \"name\": \"a\",\n  \"dependencies\": {\"react\": \"^1.0.0\"}\n}\n",
		"b/package.json":    "{\n  \"name\": \"b\",\n  \"dependencies\": {\"react\": \"^1.0.0\"}\n}\n",
	}, "a/package.json", "b/package.json", [2]string{"qs", "ms"}, [2]string{"6.7.3", "6.8.0"}, "package.json", "overrides.qs", "6.7.3", "6.8.0"},
	{"npm, already overridden", "npm", map[string]string{
		"package.json": "{\n  \"name\": \"x\",\n  \"dependencies\": {\"react\": \"^1.0.0\"},\n  \"overrides\": {\n    \"qs\": \"6.0.0\"\n  }\n}\n",
	}, "package.json", "", [2]string{"qs", "ms"}, [2]string{"6.7.3", "6.8.0"}, "package.json", "overrides.qs", "6.7.3", "6.8.0"},
	{"pnpm", "npm", map[string]string{
		"package.json":        "{\"name\": \"root\", \"private\": true}\n",
		"pnpm-lock.yaml":      "lockfileVersion: '9.0'\n",
		"pnpm-workspace.yaml": "packages:\n  - a\n  - b\n",
		"a/package.json":      "{\n  \"name\": \"a\",\n  \"dependencies\": {\"react\": \"^1.0.0\"}\n}\n",
		"b/package.json":      "{\n  \"name\": \"b\",\n  \"dependencies\": {\"react\": \"^1.0.0\"}\n}\n",
	}, "a/package.json", "b/package.json", [2]string{"qs", "ms"}, [2]string{"6.7.3", "6.8.0"}, "pnpm-workspace.yaml", "overrides.qs", "6.7.3", "6.8.0"},
	{"yarn", "npm", map[string]string{
		"package.json": "{\n  \"name\": \"x\",\n  \"dependencies\": {\"react\": \"^1.0.0\"}\n}\n",
		"yarn.lock":    "# yarn lockfile v1\n",
	}, "package.json", "", [2]string{"qs", "ms"}, [2]string{"6.7.3", "6.8.0"}, "package.json", "resolutions.qs", "6.7.3", "6.8.0"},
	{"Go", "gomod/goprivate", map[string]string{"go.mod": goMod},
		"go.mod", "", [2]string{"example.com/zzz", "example.com/aaa"}, [2]string{"v1.2.0", "v1.0.0"}, "go.mod", "", "", ""},
	{"uv", "pypi", map[string]string{
		"pyproject.toml": "[project]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"requests==2.0.0\"]\n\n[tool.uv]\noverride-dependencies = [\"Idna==3.0\"]\n",
		"uv.lock":        "version = 1\n",
	}, "pyproject.toml", "", [2]string{"idna", "certifi"}, [2]string{"3.7", "3.8"}, "pyproject.toml", "idna", "==3.7", "==3.8"},
	{"PDM", "pypi", map[string]string{
		"pyproject.toml": "[project]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"requests==2.0.0\"]\n\n[tool.pdm]\ndistribution = false\n",
		"pdm.lock":       "[metadata]\nlock_version = \"4.5.0\"\n",
	}, "pyproject.toml", "", [2]string{"idna", "certifi"}, [2]string{"3.7", "3.8"}, "pyproject.toml", "idna", "==3.7", "==3.8"},
	{"Maven", "maven", map[string]string{"pom.xml": "<project>\n  <modelVersion>4.0.0</modelVersion>\n  <groupId>g</groupId><artifactId>x</artifactId><version>1</version>\n  <dependencies>\n    <dependency><groupId>g</groupId><artifactId>a</artifactId><version>1.0.0</version></dependency>\n  </dependencies>\n</project>\n"},
		"pom.xml", "", [2]string{"org.z:zzz", "com.a:aaa"}, [2]string{"1.0.0", "2.0.0"}, "pom.xml", "org.z:zzz", "1.0.0", "2.0.0"},
	{"Maven, already managed", "maven", map[string]string{"pom.xml": "<project>\n  <modelVersion>4.0.0</modelVersion>\n  <groupId>g</groupId><artifactId>x</artifactId><version>1</version>\n  <dependencyManagement>\n    <dependencies>\n      <dependency><groupId>org.z</groupId><artifactId>zzz</artifactId><version>0.9.0</version></dependency>\n    </dependencies>\n  </dependencyManagement>\n</project>\n"},
		"pom.xml", "", [2]string{"org.z:zzz", "com.a:aaa"}, [2]string{"1.0.0", "2.0.0"}, "pom.xml", "org.z:zzz", "1.0.0", "2.0.0"},
	{"Gradle", "maven", map[string]string{"build.gradle": "dependencies {\n    implementation 'com.f:core:1.0.0'\n}\n"},
		"build.gradle", "", [2]string{"org.z:zzz", "com.a:aaa"}, [2]string{"1.0.0", "2.0.0"}, "build.gradle", "org.z:zzz", "1.0.0", "2.0.0"},
	{"NuGet", "nuget", map[string]string{"A/A.csproj": plainProject},
		"A/A.csproj", "", [2]string{"Zzz", "Aaa"}, [2]string{"1.0.0", "1.3.0"}, "A/A.csproj", "Zzz", "1.0.0", "1.3.0"},
	{"NuGet, central versions", "nuget", map[string]string{nugetPackages: centralPackages(false), "A/A.csproj": centralProject, "B/B.csproj": centralProject},
		"A/A.csproj", "B/B.csproj", [2]string{"Zzz", "Aaa"}, [2]string{"1.0.0", "1.3.0"}, nugetPackages, "Zzz", "1.0.0", "1.3.0"},
	{"NuGet, central pins", "nuget", map[string]string{nugetPackages: centralPackages(true), "A/A.csproj": centralProject, "B/B.csproj": centralProject},
		"A/A.csproj", "B/B.csproj", [2]string{"Zzz", "Aaa"}, [2]string{"1.0.0", "1.3.0"}, nugetPackages, "Zzz", "1.0.0", "1.3.0"},
}

const plainProject = `<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup><TargetFrameworks>net8.0;net9.0</TargetFrameworks></PropertyGroup>
  <ItemGroup>
    <PackageReference Include="Dapper" Version="1.0.0" />
  </ItemGroup>
</Project>
`

func centralPackages(pinning bool) string {
	pin := ""
	if pinning {
		pin = "<CentralPackageTransitivePinningEnabled>true</CentralPackageTransitivePinningEnabled>"
	}
	return "<Project>\n  <PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally>" + pin + "</PropertyGroup>\n  <ItemGroup>\n    <PackageVersion Include=\"Dapper\" Version=\"1.0.0\" />\n  </ItemGroup>\n</Project>\n"
}

// overrideTree writes files, with the fake feeds of a NuGet fixture.
func overrideTree(t *testing.T, f *fixture, files map[string]string) string {
	t.Helper()
	if f.adapter.ID() != ecosystem.NuGet {
		return writeTree(t, files)
	}
	config, err := os.ReadFile(filepath.Join(f.root, "NuGet.Config"))
	if err != nil {
		t.Fatal(err)
	}
	files = maps.Clone(files)
	files["NuGet.Config"] = string(config)
	return writeTree(t, files)
}

// checkFromDisk checks that every edit of changes starts from the file
// under root as it is on disk.
func checkFromDisk(t *testing.T, changes []edit.Change) {
	t.Helper()
	for _, c := range changes {
		if c.ReadOnly {
			continue
		}
		disk, err := os.ReadFile(c.Path)
		if err != nil || string(c.Before) != string(disk) {
			t.Errorf("planned %s from\n%s\nwant the file on disk (%v)", c.Path, c.Before, err)
		}
	}
}

// on is pending with changes, which supersede those of the same files.
func on(pending, changes []edit.Change) []edit.Change {
	return append(slices.Clone(pending), changes...)
}

// Two overrides planned one on the other leave the files as writing the
// first, loading again and doing the second does. The same one twice, also
// for a second project that shares the file, adds nothing to it, and
// another version is refused; a go.mod keeps the highest.
func TestPendingOverridesStack(t *testing.T) {
	covered := map[ecosystem.ID]bool{}
	for _, w := range overrideWorkspaces {
		t.Run(w.name, func(t *testing.T) {
			f := fixtureFor(t, w.adapter)
			a, pm := f.adapter, f.adapter.(ecosystem.PackageManager)
			covered[a.ID()] = true
			root, copied := overrideTree(t, f, w.files), overrideTree(t, f, w.files)
			override := func(pending []edit.Change, root, manifest, name, version string) ([]edit.Change, error) {
				t.Helper()
				return pm.Override(context.Background(), pending, projectAt(t, loadAll(t, a, root), root, manifest), name, version)
			}
			must := func(changes []edit.Change, err error) []edit.Change {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
				return changes
			}
			pending := must(override(nil, root, w.manifest, w.names[0], w.versions[0]))
			once := treeAfter(t, root, pending...)
			if once[w.file] == w.files[w.file] {
				t.Fatalf("%s is not where the override is written", w.file)
			}

			both := must(override(pending, root, w.manifest, w.names[1], w.versions[0]))
			checkFromDisk(t, both)
			writeAll(t, once, copied)
			alone := must(override(nil, copied, w.manifest, w.names[1], w.versions[0]))
			if got, want := treeAfter(t, root, on(pending, both)...), treeAfter(t, copied, alone...); got[w.file] != want[w.file] || got[w.manifest] != want[w.manifest] {
				t.Errorf("both overrides leave\n%v\none written, then the other:\n%v", got, want)
			}

			same := must(override(pending, root, w.manifest, w.names[0], w.versions[0]))
			checkFromDisk(t, same)
			if got := treeAfter(t, root, on(pending, same)...); !maps.Equal(got, once) {
				t.Errorf("the same override twice leaves\n%v\nonce:\n%v", got, once)
			}
			again := w.manifest
			if w.other != "" {
				again = w.other
				shared := must(override(pending, root, w.other, w.names[0], w.versions[0]))
				checkFromDisk(t, shared)
				if got := treeAfter(t, root, on(pending, shared)...); got[w.file] != once[w.file] {
					t.Errorf("%s after the second project's override:\n%s\nafter the first's:\n%s", w.file, got[w.file], once[w.file])
				}
			}

			changes, err := override(pending, root, again, w.names[0], w.versions[1])
			if w.place == "" {
				if got := treeAfter(t, root, on(pending, must(changes, err))...); !maps.Equal(got, once) {
					t.Errorf("a lower version leaves\n%v\nwant\n%v", got, once)
				}
				return
			}
			var conflict *ecosystem.PendingConflictError
			if !errors.As(err, &conflict) {
				t.Fatalf("err = %v, want a *PendingConflictError", err)
			}
			if want := (ecosystem.PendingConflictError{File: filepath.Join(root, filepath.FromSlash(w.file)), Place: w.place, Pending: w.pending, Wanted: w.wanted}); *conflict != want {
				t.Errorf("conflict = %+v, want %+v", *conflict, want)
			}
		})
	}
	for _, c := range cases {
		a := fixtureFor(t, c.name).adapter
		if pm, ok := a.(ecosystem.PackageManager); ok && slices.Contains(pm.Fixes(), ecosystem.FixOverride) && !covered[a.ID()] {
			t.Errorf("%s: no override workspace", a.ID())
		}
	}
}

// Overrides for some target frameworks stack as those for all of them do,
// and one framework takes one version.
func TestPendingFrameworkOverridesStack(t *testing.T) {
	f := fixtureFor(t, "nuget")
	root := overrideTree(t, f, map[string]string{"A/A.csproj": plainProject})
	pm, overrider := f.adapter.(ecosystem.PackageManager), f.adapter.(ecosystem.FrameworkOverrider)
	project := projectAt(t, loadAll(t, f.adapter, root), root, "A/A.csproj")
	override := func(pending []edit.Change, name, version string, frameworks ...string) ([]edit.Change, error) {
		return overrider.OverrideFrameworks(context.Background(), pending, project, name, []ecosystem.FrameworkVersion{{Frameworks: frameworks, Version: version}})
	}
	var pending []edit.Change
	for _, o := range [][3]string{{"Zzz", "1.0.0", "net8.0"}, {"Aaa", "1.0.0", "net8.0"}, {"Zzz", "1.3.0", "net9.0"}, {"Zzz", "1.0.0", "net8.0"}} {
		changes, err := override(pending, o[0], o[1], o[2])
		if err != nil {
			t.Fatalf("%v: %v", o, err)
		}
		checkFromDisk(t, changes)
		pending = on(pending, changes)
	}
	want := `<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup><TargetFrameworks>net8.0;net9.0</TargetFrameworks></PropertyGroup>
  <ItemGroup>
    <PackageReference Include="Dapper" Version="1.0.0" />
  </ItemGroup>
  <ItemGroup Condition="'$(TargetFramework)' == 'net8.0'">
    <PackageReference Include="Zzz" Version="1.0.0" />
    <PackageReference Include="Aaa" Version="1.0.0" />
  </ItemGroup>
  <ItemGroup Condition="'$(TargetFramework)' == 'net9.0'">
    <PackageReference Include="Zzz" Version="1.3.0" />
  </ItemGroup>
</Project>
`
	if got := treeAfter(t, root, pending...)["A/A.csproj"]; got != want {
		t.Errorf("A.csproj:\n%s\nwant:\n%s", got, want)
	}
	var conflict *ecosystem.PendingConflictError
	if _, err := override(pending, "Zzz", "1.3.0", "net8.0"); !errors.As(err, &conflict) || conflict.Pending != "1.0.0" {
		t.Errorf("another version for net8.0: %v, want a *PendingConflictError", err)
	}
	if _, err := pm.Override(context.Background(), pending, project, "Aaa", "1.0.0"); !errors.As(err, &conflict) {
		t.Errorf("a version for every framework: %v, want a *PendingConflictError", err)
	}
}
