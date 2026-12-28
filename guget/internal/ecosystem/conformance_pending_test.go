package ecosystem_test

// Updates planned one on top of another (ecosystem.PendingUpdater) must
// write what the same updates write one after the other.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// fixtureFor sets up the adapter of one conformance case.
func fixtureFor(t *testing.T, name string) *fixture {
	t.Helper()
	isolate(t)
	at := slices.IndexFunc(cases, func(c adapterCase) bool { return c.name == name })
	if at < 0 {
		t.Fatalf("no conformance case %s", name)
	}
	return cases[at].setup(t)
}

func loadAll(t *testing.T, a ecosystem.Adapter, root string) []ecosystem.Project {
	t.Helper()
	projects, warnings := a.Load(root, walk(t, a, root))
	warnings = slices.DeleteFunc(warnings, func(w string) bool { return strings.Contains(w, "has no Cargo.lock") })
	if len(warnings) > 0 {
		t.Fatalf("Load warnings: %q", warnings)
	}
	return projects
}

// projectAt is the project whose manifest is rel under root.
func projectAt(t *testing.T, projects []ecosystem.Project, root, rel string) ecosystem.Project {
	t.Helper()
	for _, p := range projects {
		if p.Manifest == filepath.Join(root, filepath.FromSlash(rel)) {
			return p
		}
	}
	t.Fatalf("no project %s in %+v", rel, projects)
	return ecosystem.Project{}
}

// writeOf is the one file an update writes.
func writeOf(t *testing.T, u ecosystem.Update, err error) edit.Change {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	writes := slices.DeleteFunc(slices.Clone(u.Changes), func(c edit.Change) bool { return c.ReadOnly })
	if len(writes) != 1 || len(u.Commands) != 0 {
		t.Fatalf("the update is %d edits and %d commands, want one edit", len(writes), len(u.Commands))
	}
	return writes[0]
}

// pendingWorkspaces has, for each adapter, manifests that declare two
// packages, the last with others between them, and no lockfile.
var pendingWorkspaces = []struct {
	adapter, manifest string
	files             map[string]string
}{
	{"npm", "package.json", map[string]string{"package.json": `{
  "name": "app",
  "dependencies": {"left-pad": "^1.3.0", "is-odd": "~3.0.0"},
  "devDependencies": {
    "is-even": "1.0.0"
  }
}
`}},
	{"libman", "libman.json", map[string]string{"libman.json": `{"defaultProvider":"cdnjs","libraries":[
  {"library":"jquery@3.4.1","destination":"wwwroot/lib/jquery"}, // kept
  {"library":"moment.js@2.0.0","destination":"wwwroot/lib/moment"}
]}`}},
	{"gomod/goprivate", "go.mod", map[string]string{"go.mod": goMod}},
	{"cargo", "Cargo.toml", map[string]string{"Cargo.toml": `[package]
name = "app"
version = "0.1.0"
edition = "2021"

[dependencies]
serde = "1.0"
anyhow = { version = '1.0.3', features = ["x"] }

[target.'cfg(unix)'.dev-dependencies]
serde = "=1.0.1"
`}},
	{"pypi", "requirements.txt", map[string]string{"requirements.txt": "requests==2.0.0\nflask>=1.0  # kept\nurllib3~=1.4\n"}},
	{"pypi", "pyproject.toml", map[string]string{"pyproject.toml": `[project]
name = "app"
version = "0.1.0"
dependencies = ["requests==2.0.0", "flask==1.0"]

[project.optional-dependencies]
dev = ["requests==2.0.0"]
`}},
	{"maven", "pom.xml", map[string]string{"pom.xml": `<project>
  <modelVersion>4.0.0</modelVersion>
  <groupId>com.example</groupId><artifactId>app</artifactId><version>1.0.0</version>
  <properties><guava.version>32.0.0-jre</guava.version></properties>
  <dependencies>
    <dependency><groupId>com.google.guava</groupId><artifactId>guava</artifactId><version>${guava.version}</version></dependency>
    <dependency><groupId>junit</groupId><artifactId>junit</artifactId><version>4.13.1</version><scope>test</scope></dependency>
  </dependencies>
</project>
`}},
	{"maven", "build.gradle", map[string]string{"build.gradle": `def guavaVersion = '32.0.0-jre'
dependencies {
    implementation 'com.acme:lib:2.0.0'
    implementation "com.google.guava:guava:$guavaVersion"
    testImplementation 'junit:junit:4.13.1'
}
`}},
	{"nuget", "App/App.csproj", map[string]string{"App/App.csproj": `<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup><TargetFramework>net8.0</TargetFramework><SerilogVersion>1.0.0</SerilogVersion></PropertyGroup>
  <ItemGroup>
    <PackageReference Include="Newtonsoft.Json" Version="1.0.0" />
    <PackageReference Include="Serilog" Version="$(SerilogVersion)" />
    <PackageReference Include="Dapper"><Version>[1.3.0]</Version></PackageReference>
  </ItemGroup>
</Project>
`}},
	{"nuget", "Directory.Packages.props", map[string]string{
		"Directory.Packages.props": `<Project>
  <PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup>
  <ItemGroup>
    <PackageVersion Include="Dapper" Version="1.0.0" />
    <PackageVersion Include="Serilog" Version="1.3.0" />
  </ItemGroup>
</Project>
`,
		"Lib/Lib.csproj": `<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>
  <ItemGroup><PackageReference Include="Dapper" /><PackageReference Include="Serilog" /></ItemGroup>
</Project>
`,
	}},
}

// Every pair of declarations of a manifest, planned one with the other
// pending, writes what merging their separate edits does, and what writing
// the first and planning the second from disk does.
func TestPendingUpdatesStack(t *testing.T) {
	covered := map[ecosystem.ID]bool{}
	for _, w := range pendingWorkspaces {
		t.Run(w.adapter+"/"+w.manifest, func(t *testing.T) {
			f := fixtureFor(t, w.adapter)
			a := f.adapter
			covered[a.ID()] = true
			pu, ok := a.(ecosystem.PendingUpdater)
			if !ok {
				t.Fatalf("%T does not implement ecosystem.PendingUpdater", a)
			}
			ctx := context.Background()
			root := writeTree(t, w.files)
			deps := len(projectAt(t, loadAll(t, a, root), root, w.manifest).Dependencies)
			merged := 0
			for i := range deps {
				for j := range deps {
					if i == j {
						continue
					}
					project := projectAt(t, loadAll(t, a, root), root, w.manifest)
					where := fmt.Sprintf("%s then %s", project.Dependencies[i].Name, project.Dependencies[j].Name)
					u, err := a.UpdateVersion(ctx, project, i, f.bump)
					first := writeOf(t, u, err)
					// UpdateVersion is UpdateVersionWith without pending edits.
					u, err = pu.UpdateVersionWith(ctx, nil, project, i, f.bump)
					if c := writeOf(t, u, err); !c.Same(first) {
						t.Errorf("%s: with nothing pending:\n%s\nUpdateVersion:\n%s", where, c.After, first.After)
					}
					u, err = a.UpdateVersion(ctx, project, j, f.bump)
					second := writeOf(t, u, err)
					// A guard in pending is passed over.
					pending := []edit.Change{first, edit.Guard(first.Path, [32]byte{})}
					u, err = pu.UpdateVersionWith(ctx, pending, project, j, f.bump)
					both := writeOf(t, u, err)
					if !both.SameBefore(first) || !bytes.Equal(both.Before, first.Before) {
						t.Errorf("%s: planned from\n%s\nwant the file on disk", where, both.Before)
					}
					if joined, conflicts := edit.Merge([]edit.Change{first, second}); len(conflicts) == 0 {
						merged++
						if !bytes.Equal(both.After, joined[0].After) {
							t.Errorf("%s:\n%s\nmerged:\n%s", where, both.After, joined[0].After)
						}
					}

					copied := writeTree(t, w.files)
					rel, err := filepath.Rel(root, first.Path)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(copied, rel), first.After, 0o644); err != nil {
						t.Fatal(err)
					}
					u, err = a.UpdateVersion(ctx, projectAt(t, loadAll(t, a, copied), copied, w.manifest), j, f.bump)
					if after := writeOf(t, u, err).After; !bytes.Equal(both.After, after) {
						t.Errorf("%s:\n%s\none written, then the other:\n%s", where, both.After, after)
					}
				}
			}
			if merged == 0 {
				t.Error("fixture problem: every pair conflicts as text, so none was compared with edit.Merge")
			}
		})
	}
	for _, id := range []ecosystem.ID{ecosystem.NPM, ecosystem.LibMan, ecosystem.Go, ecosystem.Cargo, ecosystem.PyPI, ecosystem.Maven, ecosystem.NuGet} {
		if !covered[id] {
			t.Errorf("no pending workspace for %s", id)
		}
	}
}

// placeMove is an update of the nth declaration of name in manifest.
type placeMove struct {
	manifest, name string
	nth            int
	version        string
}

// placeCase is two updates that meet in one file.
type placeCase struct {
	name, adapter string
	files         map[string]string
	// owner is the file both write; text is its content, with a %s for
	// each version, and from the versions it starts with.
	owner, text string
	from        []any
	first       placeMove
	second      placeMove
	// want are the versions after both, unless the second is refused.
	want []any
	// place, pending and wanted are the *PendingConflictError.
	place, pending, wanted string
}

var twoMembers = map[string]string{
	"package.json":   `{"name":"root","private":true}`,
	"pnpm-lock.yaml": "lockfileVersion: '9.0'\n",
	"a/package.json": `{"name":"a","dependencies":{"react":"catalog:"}}`,
	"b/package.json": `{"name":"b","dependencies":{"react":"catalog:"}}`,
}

const pnpmCatalog = "packages:\n  - a\n  - b\ncatalog:\n  react: ^%s\n  other: 1.0.0\n"

const pomProperty = `<project>
  <groupId>com.example</groupId><artifactId>app</artifactId><version>1.0.0</version>
  <properties><jackson>%s</jackson></properties>
  <dependencies>
    <dependency><groupId>com.f</groupId><artifactId>core</artifactId><version>${jackson}</version></dependency>
    <dependency><groupId>com.f</groupId><artifactId>databind</artifactId><version>${jackson}</version></dependency>
  </dependencies>
</project>
`

const gradleCatalog = "[versions]\njackson = \"%s\"\n\n[libraries]\ncore = { module = \"com.f:core\", version.ref = \"jackson\" }\ndatabind = { module = \"com.f:databind\", version.ref = \"jackson\" }\n"

var gradleCatalogBuild = map[string]string{"settings.gradle": "", "build.gradle": "dependencies {\n    implementation libs.core\n    implementation libs.databind\n}\n"}

const msbuildProperty = `<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup><TargetFramework>net8.0</TargetFramework><ExtVersion>%s</ExtVersion></PropertyGroup>
  <ItemGroup>
    <PackageReference Include="Ext.A" Version="$(ExtVersion)" />
    <PackageReference Include="Ext.B" Version="$(ExtVersion)" />
  </ItemGroup>
</Project>
`

const cargoRoot = "[workspace]\nmembers = [\"a\", \"b\"]\n\n[workspace.dependencies]\nserde = \"%s\"\n"

var cargoMembers = map[string]string{
	"a/Cargo.toml": "[package]\nname = \"a\"\nversion = \"0.1.0\"\n\n[dependencies]\nserde.workspace = true\n",
	"b/Cargo.toml": "[package]\nname = \"b\"\nversion = \"0.1.0\"\n\n[dependencies]\nserde.workspace = true\n",
}

var placeCases = []placeCase{
	{name: "pnpm catalog, same", adapter: "npm", files: twoMembers, owner: "pnpm-workspace.yaml", text: pnpmCatalog, from: []any{"1.0.0"},
		first: placeMove{"a/package.json", "react", 0, "3.0.1"}, second: placeMove{"b/package.json", "react", 0, "3.0.1"}, want: []any{"3.0.1"}},
	{name: "pnpm catalog, different", adapter: "npm", files: twoMembers, owner: "pnpm-workspace.yaml", text: pnpmCatalog, from: []any{"1.0.0"},
		first: placeMove{"a/package.json", "react", 0, "3.0.1"}, second: placeMove{"b/package.json", "react", 0, "3.4.1"},
		place: "catalog.react", pending: "^3.0.1", wanted: "^3.4.1"},
	{name: "npm, two sections", adapter: "npm", owner: "package.json",
		text: `{"name":"x","dependencies":{"react":"%s"},"devDependencies":{"react":"%s"}}`, from: []any{"1.0.0", "1.0.0"},
		first: placeMove{"package.json", "react", 0, "3.0.1"}, second: placeMove{"package.json", "react", 1, "3.4.1"}, want: []any{"3.0.1", "3.4.1"}},
	{name: "npm override of two sections", adapter: "npm", files: map[string]string{"package-lock.json": `{"name":"x","lockfileVersion":3,"packages":{"":{"name":"x"}}}`}, owner: "package.json",
		text: `{"name":"x","dependencies":{"react":"%s"},"devDependencies":{"react":"%s"},"overrides":{"react":"%s"}}`, from: []any{"1.0.0", "1.0.0", "1.0.0"},
		first: placeMove{"package.json", "react", 0, "3.0.1"}, second: placeMove{"package.json", "react", 1, "3.0.1"}, want: []any{"3.0.1", "3.0.1", "3.0.1"}},

	{name: "Maven property, same", adapter: "maven", owner: "pom.xml", text: pomProperty, from: []any{"1.0.0"},
		first: placeMove{"pom.xml", "com.f:core", 0, "2.0.0"}, second: placeMove{"pom.xml", "com.f:databind", 0, "2.0.0"}, want: []any{"2.0.0"}},
	{name: "Maven property, different", adapter: "maven", owner: "pom.xml", text: pomProperty, from: []any{"1.0.0"},
		first: placeMove{"pom.xml", "com.f:core", 0, "2.0.0"}, second: placeMove{"pom.xml", "com.f:databind", 0, "3.0.0"},
		place: "${jackson}", pending: "2.0.0", wanted: "3.0.0"},
	{name: "Maven, declared twice", adapter: "maven", owner: "pom.xml",
		text: `<project><artifactId>x</artifactId><dependencies>
<dependency><groupId>g</groupId><artifactId>a</artifactId><version>%s</version></dependency>
<dependency><groupId>g</groupId><artifactId>a</artifactId><version>%s</version><classifier>tests</classifier></dependency>
</dependencies></project>`, from: []any{"1.0.0", "1.0.0"},
		first: placeMove{"pom.xml", "g:a", 0, "2.0.0"}, second: placeMove{"pom.xml", "g:a", 1, "3.0.0"}, want: []any{"2.0.0", "3.0.0"}},
	{name: "Gradle catalog, same", adapter: "maven", files: gradleCatalogBuild, owner: "gradle/libs.versions.toml", text: gradleCatalog, from: []any{"1.0.0"},
		first: placeMove{"build.gradle", "com.f:core", 0, "2.0.0"}, second: placeMove{"build.gradle", "com.f:databind", 0, "2.0.0"}, want: []any{"2.0.0"}},
	{name: "Gradle catalog, different", adapter: "maven", files: gradleCatalogBuild, owner: "gradle/libs.versions.toml", text: gradleCatalog, from: []any{"1.0.0"},
		first: placeMove{"build.gradle", "com.f:core", 0, "2.0.0"}, second: placeMove{"build.gradle", "com.f:databind", 0, "3.0.0"},
		place: "jackson", pending: "2.0.0", wanted: "3.0.0"},
	{name: "gradle.properties, different", adapter: "maven", owner: "gradle.properties", text: "jackson=%s\n", from: []any{"1.0.0"},
		files: map[string]string{"settings.gradle": "", "build.gradle": "dependencies {\n    implementation \"com.f:core:$jackson\"\n    implementation \"com.f:databind:$jackson\"\n}\n"},
		first: placeMove{"build.gradle", "com.f:core", 0, "2.0.0"}, second: placeMove{"build.gradle", "com.f:databind", 0, "3.0.0"},
		place: "jackson", pending: "2.0.0", wanted: "3.0.0"},
	{name: "Gradle variable used twice by one package", adapter: "maven", owner: "build.gradle", from: []any{"1.0.0"},
		text:  "def v = '%s'\ndependencies {\n    implementation \"com.f:core:$v\"\n    implementation \"com.f:core:$v\"\n}\n",
		first: placeMove{"build.gradle", "com.f:core", 0, "2.0.0"}, second: placeMove{"build.gradle", "com.f:core", 1, "2.0.0"}, want: []any{"2.0.0"}},
	{name: "Gradle, declared twice", adapter: "maven", owner: "build.gradle", from: []any{"1.0.0", "1.0.0"},
		text:  "dependencies {\n    implementation 'com.f:core:%s'\n    implementation 'com.f:core:%s'\n}\n",
		first: placeMove{"build.gradle", "com.f:core", 0, "2.0.0"}, second: placeMove{"build.gradle", "com.f:core", 1, "3.0.0"}, want: []any{"2.0.0", "3.0.0"}},

	{name: "Cargo workspace dependency, same", adapter: "cargo", files: cargoMembers, owner: "Cargo.toml", text: cargoRoot, from: []any{"1.0"},
		first: placeMove{"a/Cargo.toml", "serde", 0, "2.0.0"}, second: placeMove{"b/Cargo.toml", "serde", 0, "2.0.0"}, want: []any{"2.0.0"}},
	{name: "Cargo workspace dependency, different", adapter: "cargo", files: cargoMembers, owner: "Cargo.toml", text: cargoRoot, from: []any{"1.0"},
		first: placeMove{"a/Cargo.toml", "serde", 0, "2.0.0"}, second: placeMove{"b/Cargo.toml", "serde", 0, "9.9.9"},
		place: "workspace.serde", pending: "2.0.0", wanted: "9.9.9"},
	{name: "Cargo, renamed", adapter: "cargo", owner: "Cargo.toml", from: []any{"0.7", "0.7"},
		text:  "[package]\nname = \"x\"\nversion = \"0.1.0\"\n\n[dependencies]\nrand = \"%s\"\nold = { package = \"rand\", version = \"%s\" }\n",
		first: placeMove{"Cargo.toml", "rand", 0, "2.0.0"}, second: placeMove{"Cargo.toml", "rand", 1, "9.9.9"}, want: []any{"2.0.0", "9.9.9"}},

	{name: "requirements, declared twice", adapter: "pypi", owner: "requirements.txt", from: []any{"1.0.0", "1.0.0"},
		text:  "numpy==%s ; python_version < '3.9'\nnumpy==%s ; python_version >= '3.9'\n",
		first: placeMove{"requirements.txt", "numpy", 0, "1.4.0"}, second: placeMove{"requirements.txt", "numpy", 1, "9.9.9"}, want: []any{"1.4.0", "9.9.9"}},
	{name: "requirements, one line in two projects", adapter: "pypi", owner: "base.txt", from: []any{"1.0.0"}, text: "numpy==%s\n",
		files: map[string]string{"requirements.txt": "-r base.txt\n", "requirements-dev.txt": "-r base.txt\nflask==1.0\n"},
		first: placeMove{"requirements.txt", "numpy", 0, "9.9.9"}, second: placeMove{"requirements-dev.txt", "numpy", 0, "9.9.9"}, want: []any{"9.9.9"}},
	{name: "requirements, one line twice", adapter: "pypi", owner: "requirements.txt", from: []any{"1.0.0"}, text: "numpy==%s\n",
		first: placeMove{"requirements.txt", "numpy", 0, "1.4.0"}, second: placeMove{"requirements.txt", "numpy", 0, "9.9.9"},
		place: "numpy", pending: "==1.4.0", wanted: "==9.9.9"},

	{name: "LibMan, declared twice", adapter: "libman", owner: "libman.json", from: []any{"3.4.1", "3.4.1"},
		text:  `{"defaultProvider":"cdnjs","libraries":[{"library":"jquery@%s","destination":"a"},{"library":"jquery@%s","destination":"b"}]}`,
		first: placeMove{"libman.json", "jquery", 0, "3.7.1"}, second: placeMove{"libman.json", "jquery", 1, "3.7.0"}, want: []any{"3.7.1", "3.7.0"}},
	{name: "LibMan, one entry twice", adapter: "libman", owner: "libman.json", from: []any{"3.4.1"},
		text:  `{"defaultProvider":"cdnjs","libraries":[{"library":"jquery@%s","destination":"a"}]}`,
		first: placeMove{"libman.json", "jquery", 0, "3.7.1"}, second: placeMove{"libman.json", "jquery", 0, "3.7.0"},
		place: "jquery", pending: "3.7.1", wanted: "3.7.0"},

	{name: "MSBuild property, same", adapter: "nuget", owner: "App.csproj", text: msbuildProperty, from: []any{"1.0.0"},
		first: placeMove{"App.csproj", "Ext.A", 0, "2.0.0"}, second: placeMove{"App.csproj", "Ext.B", 0, "2.0.0"}, want: []any{"2.0.0"}},
	{name: "MSBuild property, different", adapter: "nuget", owner: "App.csproj", text: msbuildProperty, from: []any{"1.0.0"},
		first: placeMove{"App.csproj", "Ext.A", 0, "2.0.0"}, second: placeMove{"App.csproj", "Ext.B", 0, "3.0.0"},
		place: "$(ExtVersion)", pending: "2.0.0", wanted: "3.0.0"},
	{name: "MSBuild property in an import, same", adapter: "nuget", owner: "Directory.Build.props", from: []any{"1.0.0"},
		text: "<Project>\n  <PropertyGroup><ExtVersion>%s</ExtVersion></PropertyGroup>\n</Project>\n",
		files: map[string]string{"App.csproj": `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup>
<PackageReference Include="Ext.A" Version="$(ExtVersion)" /><PackageReference Include="Ext.B" Version="$(ExtVersion)" /></ItemGroup></Project>`},
		first: placeMove{"App.csproj", "Ext.A", 0, "2.0.0"}, second: placeMove{"App.csproj", "Ext.B", 0, "2.0.0"}, want: []any{"2.0.0"}},
}

// Two updates that meet in one version definition write it once when they
// agree, and the second is refused when they do not. Two declarations of
// one package are told apart after the first has moved.
func TestPendingUpdatesOfOnePlace(t *testing.T) {
	for _, c := range placeCases {
		t.Run(c.name, func(t *testing.T) {
			f := fixtureFor(t, c.adapter)
			files := map[string]string{c.owner: fmt.Sprintf(c.text, c.from...)}
			for name, content := range c.files {
				files[name] = content
			}
			root := writeTree(t, files)
			projects := loadAll(t, f.adapter, root)
			plan := func(pending []edit.Change, m placeMove) (ecosystem.Update, error) {
				t.Helper()
				p := projectAt(t, projects, root, m.manifest)
				nth := m.nth
				for i, d := range p.Dependencies {
					if d.Name == m.name {
						if nth == 0 {
							return f.adapter.(ecosystem.PendingUpdater).UpdateVersionWith(context.Background(), pending, p, i, m.version)
						}
						nth--
					}
				}
				t.Fatalf("%s has no declaration %d of %s", m.manifest, m.nth, m.name)
				return ecosystem.Update{}, nil
			}
			u, err := plan(nil, c.first)
			first := writeOf(t, u, err)
			u, err = plan(u.Changes, c.second)
			if c.place != "" {
				var conflict *ecosystem.PendingConflictError
				if !errors.As(err, &conflict) {
					t.Fatalf("err = %v, want a *PendingConflictError", err)
				}
				if conflict.File != first.Path || conflict.Place != c.place || conflict.Pending != c.pending || conflict.Wanted != c.wanted {
					t.Errorf("conflict = %+v", *conflict)
				}
				for _, part := range []string{c.place, c.pending, c.wanted, filepath.Base(c.owner)} {
					if !strings.Contains(err.Error(), part) {
						t.Errorf("%q does not name %s", err, part)
					}
				}
				return
			}
			got := writeOf(t, u, err)
			if want := fmt.Sprintf(c.text, c.want...); string(got.After) != want {
				t.Errorf("wrote:\n%s\nwant:\n%s", got.After, want)
			}
			if string(got.Before) != files[c.owner] {
				t.Errorf("planned from:\n%s\nwant the file on disk", got.Before)
			}
		})
	}
}
