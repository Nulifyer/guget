package ecosystem_test

// Adds and removals planned one on top of another (PackageManager's pending)
// must write what the same ones write one after the other.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// pendingAdds are, for each ecosystem, packages the workspaces below do not
// declare, and a version.
var pendingAdds = map[ecosystem.ID]struct {
	names   [2]string
	version string
}{
	ecosystem.NPM:    {[2]string{"aaa", "zod"}, "3.0.1"},
	ecosystem.LibMan: {[2]string{"aaa", "vue"}, "3.0.1"},
	ecosystem.Go:     {[2]string{"example.com/aaa", "example.com/zzz"}, "v1.2.0"},
	ecosystem.Cargo:  {[2]string{"aaa", "tokio"}, "1.2.0"},
	ecosystem.PyPI:   {[2]string{"aaa", "zope"}, "3.0.1"},
	ecosystem.Maven:  {[2]string{"com.a:aaa", "org.z:zzz"}, "3.0.1"},
	ecosystem.NuGet:  {[2]string{"Aaa", "Zzz"}, "3.0.1"},
}

// sharedWorkspaces are workspaces whose adds and removals meet in a file
// several projects share, or that declare one package twice.
var sharedWorkspaces = []struct {
	name, adapter string
	files         map[string]string
}{
	{"pnpm catalog", "npm", map[string]string{
		"package.json":        `{"name":"root","private":true}`,
		"pnpm-lock.yaml":      "lockfileVersion: '9.0'\n",
		"pnpm-workspace.yaml": "packages:\n  - a\n  - b\ncatalogMode: strict\ncatalogPrune: true\ncatalog:\n  react: ^1.0.0\n",
		"a/package.json":      "{\n  \"name\": \"a\",\n  \"dependencies\": {\n    \"react\": \"catalog:\"\n  }\n}\n",
		"b/package.json":      "{\n  \"name\": \"b\",\n  \"dependencies\": {\n    \"react\": \"catalog:\"\n  },\n  \"devDependencies\": {\n    \"react\": \"catalog:\"\n  }\n}\n",
	}},
	{"npm, two sections", "npm", map[string]string{
		"package.json": "{\n  \"name\": \"x\",\n  \"dependencies\": {\n    \"react\": \"^1.0.0\"\n  },\n  \"devDependencies\": {\n    \"react\": \"^1.0.0\"\n  }\n}\n",
	}},
	{"Gradle catalog", "maven", map[string]string{
		"settings.gradle":           "include 'a', 'b'\n",
		"gradle/libs.versions.toml": "[versions]\ncore = \"1.0.0\"\n\n[libraries]\ncore = { module = \"com.f:core\", version.ref = \"core\" }\n",
		"a/build.gradle":            "dependencies {\n    implementation libs.core\n}\n",
		"b/build.gradle":            "dependencies {\n    implementation libs.core\n    testImplementation libs.core\n}\n",
	}},
	{"Gradle, declared twice", "maven", map[string]string{
		"build.gradle": "dependencies {\n    implementation 'com.f:core:1.0.0'\n    implementation 'com.f:core:2.0.0'\n    implementation 'com.f:other:1.0.0'\n}\n",
	}},
	{"Maven, declared twice", "maven", map[string]string{"pom.xml": `<project>
  <groupId>g</groupId><artifactId>x</artifactId><version>1</version>
  <properties>
    <a.version>1.0.0</a.version>
  </properties>
  <dependencies>
    <dependency><groupId>g</groupId><artifactId>a</artifactId><version>${a.version}</version></dependency>
    <dependency><groupId>g</groupId><artifactId>a</artifactId><version>${a.version}</version><classifier>tests</classifier></dependency>
  </dependencies>
</project>
`}},
	{"Cargo workspace", "cargo", map[string]string{
		"Cargo.toml":   "[workspace]\nmembers = [\"a\", \"b\"]\n\n[workspace.dependencies]\nserde = \"1.0\"\n",
		"a/Cargo.toml": "[package]\nname = \"a\"\nversion = \"0.1.0\"\n\n[dependencies]\nserde.workspace = true\n",
		"b/Cargo.toml": "[package]\nname = \"b\"\nversion = \"0.1.0\"\n\n[dependencies]\nserde.workspace = true\n\n[dev-dependencies]\nserde.workspace = true\n",
	}},
	{"requirements, declared twice", "pypi", map[string]string{
		"base.txt":             "numpy==1.0 ; python_version < '3.9'\nflask==1.0\nnumpy==1.0 ; python_version >= '3.9'\n",
		"requirements.txt":     "-r base.txt\n",
		"requirements-dev.txt": "-r base.txt\nblack==1.0\n",
	}},
	{"Poetry", "pypi", map[string]string{"pyproject.toml": `[tool.poetry]
name = "app"
version = "0.1.0"

[tool.poetry.dependencies]
python = "^3.9"
requests = "^2.0.0"

[tool.poetry.group.dev.dependencies]
requests = "^2.0.0"
pytest = "^7.0.0"
`}},
	{"LibMan, shared files", "libman", map[string]string{
		"libman.json": `{"defaultProvider":"cdnjs","libraries":[
  {"library":"jquery@3.4.1","destination":"wwwroot/lib","files":["shared.js","jquery.js"]},
  {"library":"jquery@3.4.1","destination":"wwwroot/old","files":["old.js"]},
  {"library":"moment.js@2.0.0","destination":"wwwroot/lib","files":["shared.js","moment.js"]}
]}`,
		"wwwroot/lib/shared.js": "s", "wwwroot/lib/jquery.js": "j", "wwwroot/lib/moment.js": "m", "wwwroot/old/old.js": "o",
	}},
	{"central packages", "nuget", map[string]string{
		"Directory.Packages.props": "<Project>\n  <PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup>\n  <ItemGroup>\n    <PackageVersion Include=\"Dapper\" Version=\"1.0.0\" />\n  </ItemGroup>\n</Project>\n",
		"A/A.csproj":               centralProject,
		"B/B.csproj":               centralProject,
	}},
	{"imported references", "nuget", map[string]string{
		"Directory.Build.props": "<Project>\n  <ItemGroup>\n    <PackageReference Include=\"Dapper\" Version=\"1.0.0\" />\n    <PackageReference Include=\"Serilog\" Version=\"1.0.0\" />\n  </ItemGroup>\n</Project>\n",
		"A/A.csproj":            "<Project Sdk=\"Microsoft.NET.Sdk\">\n  <PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>\n</Project>\n",
		"B/B.csproj":            "<Project Sdk=\"Microsoft.NET.Sdk\">\n  <PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>\n</Project>\n",
	}},
}

const centralProject = `<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>
  <ItemGroup>
    <PackageReference Include="Dapper" />
  </ItemGroup>
</Project>
`

// manifestEdit is one add or removal in the project of a manifest.
type manifestEdit struct {
	manifest string
	// add is the package to add in kind, or empty to remove the nth
	// declaration of remove.
	add, version, kind string
	remove             string
	nth                int
}

func (e manifestEdit) String() string {
	if e.add != "" {
		return fmt.Sprintf("add %s %s to %s %s", e.add, e.version, e.kind, e.manifest)
	}
	return fmt.Sprintf("remove %s #%d from %s", e.remove, e.nth, e.manifest)
}

func (e manifestEdit) plan(t *testing.T, a ecosystem.Adapter, root string, pending []edit.Change, projects []ecosystem.Project) ([]edit.Change, error) {
	t.Helper()
	pm, p := a.(ecosystem.PackageManager), projectAt(t, projects, root, e.manifest)
	if e.add != "" {
		return pm.AddDependency(context.Background(), pending, p, e.add, e.version, e.kind)
	}
	nth := e.nth
	for i, d := range p.Dependencies {
		if d.Name == e.remove {
			if nth == 0 {
				return pm.RemoveDependency(context.Background(), pending, p, i)
			}
			nth--
		}
	}
	return nil, fmt.Errorf("%s has no %s left", e.manifest, e.remove)
}

// editsOf are the adds and removals a workspace's projects take: each
// declaration removed, and two packages added to two sections.
func editsOf(a ecosystem.Adapter, root string, projects []ecosystem.Project) []manifestEdit {
	adds := pendingAdds[a.ID()]
	var out []manifestEdit
	for _, p := range projects {
		rel, _ := filepath.Rel(root, p.Manifest)
		rel = filepath.ToSlash(rel)
		seen := map[string]int{}
		for _, d := range p.Dependencies {
			out = append(out, manifestEdit{manifest: rel, remove: d.Name, nth: seen[d.Name]})
			seen[d.Name]++
		}
		kinds := ecosystem.PlaceKinds(a.(ecosystem.PackageManager).AddPlaces(p))
		for _, kind := range kinds[:min(2, len(kinds))] {
			for _, name := range adds.names {
				out = append(out, manifestEdit{manifest: rel, add: name, version: adds.version, kind: kind})
			}
		}
	}
	return out
}

// treeAfter is the files under root as changes leave them.
func treeAfter(t *testing.T, root string, changes ...edit.Change) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		data, err := edit.ReadAfter(changes, path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		out[filepath.ToSlash(rel)] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func writeAll(t *testing.T, files map[string]string, root string) {
	t.Helper()
	for rel := range treeAfter(t, root) {
		if _, ok := files[rel]; !ok {
			if err := os.Remove(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
				t.Fatal(err)
			}
		}
	}
	for rel, data := range files {
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(rel)), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// Every pair of adds and removals of a workspace, planned one with the
// other pending, leaves the files as writing the first, loading again and
// doing the second does, or is refused as that is. Planned twice, an edit
// adds nothing.
func TestPendingAddsAndRemovesStack(t *testing.T) {
	type workspace struct {
		name, adapter string
		files         map[string]string
	}
	var workspaces []workspace
	for _, w := range pendingWorkspaces {
		workspaces = append(workspaces, workspace{w.adapter + " " + w.manifest, w.adapter, w.files})
	}
	for _, w := range sharedWorkspaces {
		workspaces = append(workspaces, workspace(w))
	}
	covered := map[ecosystem.ID]map[string]int{}
	for _, w := range workspaces {
		t.Run(w.name, func(t *testing.T) {
			f := fixtureFor(t, w.adapter)
			a := f.adapter
			if covered[a.ID()] == nil {
				covered[a.ID()] = map[string]int{}
			}
			root, copied := writeTree(t, w.files), writeTree(t, w.files)
			edits := editsOf(a, root, loadAll(t, a, root))
			for _, first := range edits {
				projects := loadAll(t, a, root)
				pending, err := first.plan(t, a, root, nil, projects)
				if err != nil {
					continue // refused alone, by a rule of its own
				}
				once := treeAfter(t, root, pending...)
				type outcome struct {
					tree map[string]string
					err  error
				}
				stacked := map[manifestEdit]outcome{}
				for _, second := range edits {
					changes, err := second.plan(t, a, root, pending, projects)
					stacked[second] = outcome{treeAfter(t, root, append(append([]edit.Change(nil), pending...), changes...)...), err}
					checkPlanned(t, w.files, root, pending, changes, first, second)
				}
				if got := stacked[first]; got.err != nil || !maps.Equal(got.tree, once) {
					t.Errorf("%s, twice: %v\n%v\nonce:\n%v", first, got.err, got.tree, once)
				}
				writeAll(t, once, copied)
				again := loadAll(t, a, copied)
				for _, second := range edits {
					if second == first {
						continue
					}
					if second.remove != "" && second.remove == first.remove && second.manifest == first.manifest && second.nth > first.nth {
						second.nth-- // the first is gone from what Load reads now
						stacked[second] = stacked[manifestEdit{manifest: second.manifest, remove: second.remove, nth: second.nth + 1}]
					} else if second.remove != "" && second.remove == first.remove && second.manifest != first.manifest {
						continue // may be the same declaration, listed by two projects
					}
					changes, err := second.plan(t, a, copied, nil, again)
					want := treeAfter(t, copied, changes...)
					got := stacked[second]
					if err != nil && got.err == nil && second.add != "" && second.add == first.add && maps.Equal(got.tree, once) {
						continue // the same entry of a shared file: it adds nothing
					}
					if (err == nil) != (got.err == nil) {
						t.Errorf("%s, then %s: refused with %v, written one by one with %v", first, second, got.err, err)
						continue
					}
					if err != nil {
						continue
					}
					if !maps.Equal(got.tree, want) {
						t.Errorf("%s, then %s:\n%v\none written, then the other:\n%v", first, second, got.tree, want)
					}
					covered[a.ID()][strings.Fields(first.String())[0]+" "+strings.Fields(second.String())[0]]++
				}
				writeAll(t, w.files, copied)
			}
		})
	}
	for id := range pendingAdds {
		for _, pair := range []string{"add add", "add remove", "remove add", "remove remove"} {
			if covered[id][pair] == 0 {
				t.Errorf("%s: no %s pair compared", id, pair)
			}
		}
	}
}

// checkPlanned checks that changes start from the files on disk and delete
// nothing pending already deletes.
func checkPlanned(t *testing.T, files map[string]string, root string, pending, changes []edit.Change, first, second manifestEdit) {
	t.Helper()
	for _, c := range changes {
		if c.ReadOnly {
			continue
		}
		rel, _ := filepath.Rel(root, c.Path)
		if string(c.Before) != files[filepath.ToSlash(rel)] {
			t.Errorf("%s, then %s: planned %s from\n%s\nwant the file on disk", first, second, rel, c.Before)
		}
		if c.Delete {
			if _, err := edit.ReadAfter(pending, c.Path); errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s, then %s: deletes %s twice", first, second, rel)
			}
		}
	}
}

// Every declaration of a package goes when each is removed on top of the
// others, also when two projects list the same one.
func TestPendingRemovesTakeEveryDeclaration(t *testing.T) {
	for _, c := range []struct {
		workspace, name, file, want string
	}{
		{"pnpm catalog", "react", "pnpm-workspace.yaml", "packages:\n  - a\n  - b\ncatalogMode: strict\ncatalogPrune: true\n"},
		{"npm, two sections", "react", "package.json", "{\n  \"name\": \"x\"\n}\n"},
		{"Gradle catalog", "com.f:core", "gradle/libs.versions.toml", "[versions]\n\n[libraries]\n"},
		{"Gradle, declared twice", "com.f:core", "build.gradle", "dependencies {\n    implementation 'com.f:other:1.0.0'\n}\n"},
		{"Maven, declared twice", "g:a", "pom.xml", "<project>\n  <groupId>g</groupId><artifactId>x</artifactId><version>1</version>\n  <properties>\n  </properties>\n  <dependencies>\n  </dependencies>\n</project>\n"},
		{"Cargo workspace", "serde", "b/Cargo.toml", "[package]\nname = \"b\"\nversion = \"0.1.0\"\n"},
		{"requirements, declared twice", "numpy", "base.txt", "flask==1.0\n"},
	} {
		t.Run(c.workspace, func(t *testing.T) {
			for _, w := range sharedWorkspaces {
				if w.name != c.workspace {
					continue
				}
				a := fixtureFor(t, w.adapter).adapter
				root := writeTree(t, w.files)
				projects := loadAll(t, a, root)
				var pending []edit.Change
				removed := 0
				for _, e := range editsOf(a, root, projects) {
					if e.remove != c.name || e.manifest == "Cargo.toml" {
						continue
					}
					changes, err := e.plan(t, a, root, pending, projects)
					if err != nil {
						t.Fatalf("%s: %v", e, err)
					}
					removed++
					pending = append(pending, changes...)
				}
				if got := treeAfter(t, root, pending...)[c.file]; got != c.want || removed < 2 {
					t.Errorf("%d removals leave %s:\n%q\nwant:\n%q", removed, c.file, got, c.want)
				}
			}
		})
	}
}

// Two adds that share one entry at different versions: the second is
// refused, naming the entry and both versions. At one version the entry is
// written once.
func TestPendingAddsOfOneEntry(t *testing.T) {
	for _, c := range []struct {
		workspace, first, second, name, kind string
		versions                             [2]string
		file, place, pending, wanted         string
	}{
		{"pnpm catalog", "a/package.json", "b/package.json", "zod", "dependencies", [2]string{"3.0.1", "3.4.1"}, "pnpm-workspace.yaml", "catalog.zod", "^3.0.1", "^3.4.1"},
		{"Gradle catalog", "a/build.gradle", "b/build.gradle", "org.z:zzz", "implementation", [2]string{"1.0.0", "2.0.0"}, "gradle/libs.versions.toml", "org.z:zzz", "1.0.0", "2.0.0"},
		{"central packages", "A/A.csproj", "B/B.csproj", "Zzz", "Directory.Packages.props", [2]string{"1.0.0", "2.0.0"}, "Directory.Packages.props", "Zzz", "1.0.0", "2.0.0"},
		{"imported references", "A/A.csproj", "B/B.csproj", "Zzz", "Directory.Build.props", [2]string{"1.0.0", "2.0.0"}, "Directory.Build.props", "Zzz", "1.0.0", "2.0.0"},
		{"npm, two sections", "package.json", "package.json", "zod", "dependencies", [2]string{"3.0.1", "3.4.1"}, "package.json", "dependencies.zod", "^3.0.1", "^3.4.1"},
		{"Cargo workspace", "a/Cargo.toml", "a/Cargo.toml", "tokio", "dependencies", [2]string{"1.0.0", "1.2.0"}, "a/Cargo.toml", "dependencies.tokio", "1.0.0", "1.2.0"},
		{"Maven, declared twice", "pom.xml", "pom.xml", "org.z:zzz", "compile", [2]string{"1.0.0", "2.0.0"}, "pom.xml", "org.z:zzz", "1.0.0", "2.0.0"},
		{"requirements, declared twice", "base.txt", "base.txt", "zope", "dependencies", [2]string{"1.0.0", "2.0.0"}, "base.txt", "zope", "==1.0.0", "==2.0.0"},
		{"Poetry", "pyproject.toml", "pyproject.toml", "zope", "dependencies", [2]string{"1.0.0", "2.0.0"}, "pyproject.toml", "zope", "^1.0.0", "^2.0.0"},
		{"LibMan, shared files", "libman.json", "libman.json", "vue", "library", [2]string{"3.0.1", "3.4.1"}, "libman.json", "vue", "3.0.1", "3.4.1"},
	} {
		t.Run(c.workspace, func(t *testing.T) {
			for _, w := range sharedWorkspaces {
				if w.name != c.workspace {
					continue
				}
				a := fixtureFor(t, w.adapter).adapter
				files := maps.Clone(w.files)
				if c.first == "base.txt" {
					files = map[string]string{"requirements.txt": files["base.txt"]}
					c.first, c.second, c.file = "requirements.txt", "requirements.txt", "requirements.txt"
				}
				root := writeTree(t, files)
				projects := loadAll(t, a, root)
				pending, err := manifestEdit{manifest: c.first, add: c.name, version: c.versions[0], kind: c.kind}.plan(t, a, root, nil, projects)
				if err != nil {
					t.Fatal(err)
				}
				shared := treeAfter(t, root, pending...)[c.file]
				_, err = manifestEdit{manifest: c.second, add: c.name, version: c.versions[1], kind: c.kind}.plan(t, a, root, pending, projects)
				var conflict *ecosystem.PendingConflictError
				if !errors.As(err, &conflict) {
					t.Fatalf("err = %v, want a *PendingConflictError", err)
				}
				if want := (ecosystem.PendingConflictError{File: filepath.Join(root, filepath.FromSlash(c.file)), Place: c.place, Pending: c.pending, Wanted: c.wanted}); *conflict != want {
					t.Errorf("conflict = %+v, want %+v", *conflict, want)
				}
				same, err := manifestEdit{manifest: c.second, add: c.name, version: c.versions[0], kind: c.kind}.plan(t, a, root, pending, projects)
				if err != nil {
					t.Fatal(err)
				}
				tree := treeAfter(t, root, append(pending, same...)...)
				if tree[c.file] != shared {
					t.Errorf("%s after both:\n%s\nafter the first:\n%s", c.file, tree[c.file], shared)
				}
				if c.kind != "Directory.Build.props" && tree[c.second] == files[c.second] {
					t.Errorf("%s did not get %s", c.second, c.name)
				}
			}
		})
	}
}
