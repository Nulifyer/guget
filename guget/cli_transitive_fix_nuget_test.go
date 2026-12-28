package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// nugetFixFeed serves Top 1.0.0, which requires Leaf [1.0.0, 2.0.0), and
// Leaf 1.0.0 (vulnerable), 1.2.0, and 2.0.0; leafVersions narrows Leaf's.
func nugetFixFeed(t *testing.T, leafVersions ...string) *goldenFeed {
	t.Helper()
	net8 := []string{"net8.0"}
	if len(leafVersions) == 0 {
		leafVersions = []string{"1.0.0", "1.2.0", "2.0.0"}
	}
	var leaf []goldenFeedVersion
	for _, v := range leafVersions {
		version := goldenFeedVersion{version: v, frameworks: net8}
		if v == "1.0.0" {
			version.vulnerable = 3
		}
		leaf = append(leaf, version)
	}
	return newGoldenFeed(t, []goldenFeedPackage{
		{id: "Top", description: "Requires Leaf.", authors: "Fix", versions: []goldenFeedVersion{
			{version: "1.0.0", frameworks: net8, deps: map[string]string{"Leaf": "[1.0.0, 2.0.0)"}},
		}},
		{id: "Leaf", description: "Vulnerable at 1.0.0.", authors: "Fix", versions: leaf},
	}, false)
}

// nugetFixWorkspace is App.csproj referencing Top, restored with Leaf
// 1.0.0 under it, its sources in NuGet.Config. With cpm, Top's version is
// in Directory.Packages.props; pinning turns on central transitive
// pinning there. NuGet's user and machine folders are the test's own.
func nugetFixWorkspace(t *testing.T, feedIndex string, cpm, pinning bool) (root, app string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("DOTNET_CLI_HOME", home)
	t.Setenv("APPDATA", filepath.Join(home, ".nuget"))
	t.Setenv("NUGET_COMMON_APPLICATION_DATA", filepath.Join(home, "machine"))
	t.Setenv("ProgramFiles(x86)", filepath.Join(home, "machine"))
	root = t.TempDir()
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="fix" value="`+feedIndex+`"/></packageSources></configuration>`)
	reference := `<PackageReference Include="Top" Version="1.0.0" />`
	if cpm {
		props := `<ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally>`
		if pinning {
			props += `<CentralPackageTransitivePinningEnabled>true</CentralPackageTransitivePinningEnabled>`
		}
		mustWriteFile(t, filepath.Join(root, "Directory.Packages.props"), `<Project><PropertyGroup>`+props+`</PropertyGroup><ItemGroup><PackageVersion Include="Top" Version="1.0.0" /></ItemGroup></Project>`)
		reference = `<PackageReference Include="Top" />`
	}
	app = writeCLIProject(t, root, "App", `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup>`+reference+`</ItemGroup></Project>`)
	writeAssetsFile(t, app, assetsTarget{
		framework: "net8.0",
		refs:      map[string]string{"Top": "1.0.0"},
		libraries: map[string]map[string]string{"Top/1.0.0": {"Leaf": "[1.0.0, 2.0.0)"}, "Leaf/1.0.0": nil},
	})
	return root, app
}

func readText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// update PACKAGE on a package a NuGet project gets only transitively plans
// its fix as other ecosystems do: the fix plan's rows in a dry run, the
// first fix NuGet can make (a direct reference) marked chosen, and nothing
// written.
func TestUpdateNuGetTransitiveDryRunListsTheFix(t *testing.T) {
	feed := nugetFixFeed(t)
	root, app := nugetFixWorkspace(t, feed.indexURL(), false, false)
	before := readText(t, app)
	code, stdout, stderr := runHermetic(t, "update", "Leaf", "--project", root, "--file", app, "--dry-run", "--format", "json")
	doc := decodePlan(t, stdout)
	if code != ExitSuccess || len(doc.Fixes) != 1 {
		t.Fatalf("code=%d fixes=%+v stderr=%s", code, doc.Fixes, stderr)
	}
	fix := doc.Fixes[0]
	if fix.Ecosystem != "nuget" || fix.Project != "App.csproj" || fix.Package != "Leaf" || fix.Version != "1.0.0" ||
		fix.Kind != "override" || fix.To != "1.2.0" || !fix.Chosen || fix.Refused != nil || fix.Description != "override Leaf 1.0.0 → 1.2.0" {
		t.Fatalf("fix = %+v", fix)
	}
	if len(doc.Changes) != 1 || doc.Changes[0].Operation != overrideOperation || doc.Changes[0].Package != "Leaf" || doc.Changes[0].Version != "1.2.0" || !strings.HasSuffix(doc.Changes[0].Path, "App.csproj") {
		t.Fatalf("changes = %+v", doc.Changes)
	}
	if readText(t, app) != before {
		t.Fatal("a dry run wrote App.csproj")
	}
	// Without JSON, the table is the fix plan.
	code, stdout, _ = runHermetic(t, "update", "Leaf", "--project", root, "--file", app, "--dry-run")
	if code != ExitSuccess || !strings.Contains(stdout, "override Leaf 1.0.0 → 1.2.0") {
		t.Fatalf("code=%d table:\n%s", code, stdout)
	}
}

// Applying the fix references the package directly from the project, the
// way NuGet documents raising a transitive package, and says restore
// brings the lockfile along.
func TestUpdateNuGetTransitiveWritesAPackageReference(t *testing.T) {
	feed := nugetFixFeed(t)
	root, app := nugetFixWorkspace(t, feed.indexURL(), false, false)
	code, stdout, stderr := runHermetic(t, "update", "Leaf", "--project", root, "--all", "--format", "json")
	doc := decodePlan(t, stdout)
	if code != ExitSuccess || len(doc.Changed) != 1 {
		t.Fatalf("code=%d doc=%+v stderr=%s", code, doc, stderr)
	}
	if text := readText(t, app); !strings.Contains(text, `<PackageReference Include="Leaf" Version="1.2.0" />`) {
		t.Fatalf("App.csproj:\n%s", text)
	}
	if !strings.Contains(strings.Join(doc.Warnings, "\n"), "--restore") {
		t.Errorf("no restore hint: %q", doc.Warnings)
	}
}

// Under central package management the fix is a PackageVersion and a
// PackageReference, as add writes them; with central transitive pinning,
// the PackageVersion alone pins it.
func TestUpdateNuGetTransitiveUnderCentralPackageManagement(t *testing.T) {
	for _, pinning := range []bool{false, true} {
		name := "without pinning"
		if pinning {
			name = "with pinning"
		}
		t.Run(name, func(t *testing.T) {
			feed := nugetFixFeed(t)
			root, app := nugetFixWorkspace(t, feed.indexURL(), true, pinning)
			// Other.csproj uses the same central file.
			writeCLIProject(t, root, "Other", `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="Top" /></ItemGroup></Project>`)
			projectBefore := readText(t, app)
			code, stdout, stderr := runHermetic(t, "update", "Leaf", "--project", root, "--file", app, "--format", "json")
			doc := decodePlan(t, stdout)
			if code != ExitSuccess {
				t.Fatalf("code=%d doc=%+v stderr=%s", code, doc, stderr)
			}
			central := readText(t, filepath.Join(root, "Directory.Packages.props"))
			if !strings.Contains(central, `<PackageVersion Include="Leaf" Version="1.2.0" />`) {
				t.Fatalf("Directory.Packages.props:\n%s", central)
			}
			project := readText(t, app)
			// Directory.Packages.props changed, so every project reading it
			// restores, as NuGet's restore plan has it: for a pinned
			// version, Other.csproj's graph changes too.
			if !strings.Contains(strings.Join(doc.Warnings, "\n"), "Other.csproj") {
				t.Errorf("the restore hint leaves out Other.csproj: %q", doc.Warnings)
			}
			if pinning {
				if project != projectBefore || len(doc.Changed) != 1 {
					t.Fatalf("pinning changed App.csproj or more: changed=%q\n%s", doc.Changed, project)
				}
			} else if !strings.Contains(project, `<PackageReference Include="Leaf" />`) || len(doc.Changed) != 2 {
				t.Fatalf("changed=%q App.csproj:\n%s", doc.Changed, project)
			}
		})
	}
}

// A pinned central version applies to every project using the central
// file with pinning on, so it must be available from each one's sources:
// here Other.csproj's own NuGet.Config names a feed without Leaf 1.2.0,
// and the fix is refused, saying so, with nothing written.
func TestUpdateNuGetTransitiveRefusesAVersionAConsumerCannotGet(t *testing.T) {
	feed := nugetFixFeed(t)
	other := nugetFixFeed(t, "1.0.0")
	root, app := nugetFixWorkspace(t, feed.indexURL(), true, true)
	otherProject := writeCLIProject(t, root, "Other", `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="Top" /></ItemGroup></Project>`)
	mustWriteFile(t, filepath.Join(filepath.Dir(otherProject), "NuGet.Config"), `<configuration><packageSources><clear/><add key="other" value="`+other.indexURL()+`"/></packageSources></configuration>`)
	centralBefore := readText(t, filepath.Join(root, "Directory.Packages.props"))
	code, stdout, stderr := runHermetic(t, "update", "Leaf", "--project", root, "--file", app, "--version", "1.2.0", "--format", "json")
	doc := decodePlan(t, stdout)
	if code != ExitRefused || len(doc.Fixes) != 1 || doc.Fixes[0].Refused == nil ||
		!strings.Contains(*doc.Fixes[0].Refused, "Leaf 1.2.0 is not available from the NuGet sources of Other.csproj") {
		t.Fatalf("code=%d fixes=%+v stderr=%s", code, doc.Fixes, stderr)
	}
	if readText(t, filepath.Join(root, "Directory.Packages.props")) != centralBefore {
		t.Fatal("the refused fix wrote Directory.Packages.props")
	}
}

// A project that was never restored has no graph to fix from: update says
// so and how to restore it.
func TestUpdateNuGetTransitiveSaysRestoreFirst(t *testing.T) {
	feed := nugetFixFeed(t)
	root, app := nugetFixWorkspace(t, feed.indexURL(), false, false)
	if err := os.RemoveAll(filepath.Join(filepath.Dir(app), "obj")); err != nil {
		t.Fatal(err)
	}
	code, stdout, _ := runHermetic(t, "update", "Leaf", "--project", root, "--file", app, "--format", "json")
	doc := decodePlan(t, stdout)
	warnings := strings.Join(doc.Warnings, "\n")
	if code != ExitRefused || !strings.Contains(warnings, "App.csproj is not restored: obj/project.assets.json does not exist") || !strings.Contains(warnings, "Restore it with: guget restore") {
		t.Fatalf("code=%d warnings=%q", code, doc.Warnings)
	}
}

// When the declared package requiring it allows no fixed version, a newer
// version of that package that does comes first, as for other ecosystems,
// and update moves its PackageReference.
func TestUpdateNuGetTransitiveUpdatesTheDeclaredParent(t *testing.T) {
	net8 := []string{"net8.0"}
	feed := newGoldenFeed(t, []goldenFeedPackage{
		{id: "Top", description: "Pins Leaf.", authors: "Fix", versions: []goldenFeedVersion{
			{version: "1.0.0", frameworks: net8, deps: map[string]string{"Leaf": "[1.0.0]"}},
			{version: "1.1.0", frameworks: net8, deps: map[string]string{"Leaf": "[1.2.0, 2.0.0)"}},
		}},
		{id: "Leaf", description: "Vulnerable at 1.0.0.", authors: "Fix", versions: []goldenFeedVersion{
			{version: "1.0.0", frameworks: net8, vulnerable: 3}, {version: "1.2.0", frameworks: net8},
		}},
	}, false)
	root, app := nugetFixWorkspace(t, feed.indexURL(), false, false)
	writeAssetsFile(t, app, assetsTarget{
		framework: "net8.0",
		refs:      map[string]string{"Top": "1.0.0"},
		libraries: map[string]map[string]string{"Top/1.0.0": {"Leaf": "[1.0.0]"}, "Leaf/1.0.0": nil},
	})
	code, stdout, stderr := runHermetic(t, "update", "Leaf", "--project", root, "--file", app, "--format", "json")
	doc := decodePlan(t, stdout)
	if code != ExitSuccess || len(doc.Fixes) != 2 {
		t.Fatalf("code=%d fixes=%+v stderr=%s", code, doc.Fixes, stderr)
	}
	if parent := doc.Fixes[0]; parent.Description != "update Top 1.0.0 → 1.1.0" || !parent.Chosen {
		t.Fatalf("first fix = %+v", parent)
	}
	if override := doc.Fixes[1]; override.Kind != "override" || override.Chosen {
		t.Fatalf("second fix = %+v", override)
	}
	if text := readText(t, app); !strings.Contains(text, `<PackageReference Include="Top" Version="1.1.0" />`) || strings.Contains(text, `Include="Leaf"`) {
		t.Fatalf("App.csproj:\n%s", text)
	}
}

// list --include-transitive gives a NuGet project's transitive packages
// from the project.assets.json restore wrote, with the paths that bring
// each one in, as other ecosystems' rows have.
func TestListNuGetTransitiveRowsHavePaths(t *testing.T) {
	feed := nugetFixFeed(t)
	root, _ := nugetFixWorkspace(t, feed.indexURL(), false, false)
	code, stdout, stderr := runHermetic(t, "list", "--project", root, "--include-transitive", "--format", "json")
	if code != ExitSuccess && code != ExitPartial {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	var doc listDocument
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatalf("%v\n%s", err, stdout)
	}
	var leaf *cliPackageRow
	for i, row := range doc.Packages {
		if row.Package == "Leaf" {
			leaf = &doc.Packages[i]
		}
	}
	if leaf == nil {
		t.Fatalf("no Leaf row: %s\nstderr=%s", stdout, stderr)
	}
	if leaf.Direct || leaf.ResolvedVersion == nil || *leaf.ResolvedVersion != "1.0.0" || leaf.TargetFramework == nil || *leaf.TargetFramework != "net8.0" {
		t.Errorf("Leaf row = %+v", *leaf)
	}
	if want := []string{"Top 1.0.0 > Leaf 1.0.0"}; !slices.Equal(leaf.Paths, want) {
		t.Errorf("Leaf paths = %q, want %q", leaf.Paths, want)
	}
}

// A NuGet dependency range is a minimum, so every later major version
// satisfies it. The fix still moves the package as little as fixes it:
// the lowest fixed version in its minor version, not the newest one the
// range allows (System.Text.Json 8.0.0 → 11.0.0 was the report).
func TestUpdateNuGetTransitivePrefersTheLowestFixedVersion(t *testing.T) {
	feed := nugetFixFeed(t, "1.0.0", "1.0.1", "1.2.0", "2.0.0", "3.0.0")
	root, app := nugetFixWorkspace(t, feed.indexURL(), false, false)
	writeAssetsFile(t, app, assetsTarget{
		framework: "net8.0",
		refs:      map[string]string{"Top": "1.0.0"},
		libraries: map[string]map[string]string{"Top/1.0.0": {"Leaf": "1.0.0"}, "Leaf/1.0.0": nil},
	})
	code, stdout, stderr := runHermetic(t, "update", "Leaf", "--project", root, "--file", app, "--dry-run", "--format", "json")
	doc := decodePlan(t, stdout)
	if code != ExitSuccess || len(doc.Fixes) != 1 {
		t.Fatalf("code=%d fixes=%+v stderr=%s", code, doc.Fixes, stderr)
	}
	if fix := doc.Fixes[0]; fix.Kind != "override" || fix.To != "1.0.1" || fix.Major || fix.Description != "override Leaf 1.0.0 → 1.0.1" {
		t.Fatalf("fix = %+v", fix)
	}
}

// When only a later major version is fixed, the fix takes the lowest one
// and is labelled major.
func TestUpdateNuGetTransitiveLabelsAMajorFix(t *testing.T) {
	feed := nugetFixFeed(t, "1.0.0", "2.0.0", "2.1.0", "3.0.0")
	root, app := nugetFixWorkspace(t, feed.indexURL(), false, false)
	writeAssetsFile(t, app, assetsTarget{
		framework: "net8.0",
		refs:      map[string]string{"Top": "1.0.0"},
		libraries: map[string]map[string]string{"Top/1.0.0": {"Leaf": "1.0.0"}, "Leaf/1.0.0": nil},
	})
	code, stdout, stderr := runHermetic(t, "update", "Leaf", "--project", root, "--file", app, "--dry-run", "--format", "json")
	doc := decodePlan(t, stdout)
	if code != ExitSuccess || len(doc.Fixes) != 1 {
		t.Fatalf("code=%d fixes=%+v stderr=%s", code, doc.Fixes, stderr)
	}
	if fix := doc.Fixes[0]; fix.To != "2.0.0" || !fix.Major || fix.Description != "override Leaf 1.0.0 → 2.0.0 (major)" {
		t.Fatalf("fix = %+v", fix)
	}
}

// nugetMultiTargetWorkspace is Multi.csproj for net6.0 and net8.0, which
// references Top at a version of its own in each and resolves Leaf 6.0.0
// and 8.0.0 under them, both vulnerable and both fixed in a patch.
func nugetMultiTargetWorkspace(t *testing.T, vulnerable8, cpm bool) (root, app string) {
	t.Helper()
	leaf := []goldenFeedVersion{
		{version: "6.0.0", frameworks: []string{"netstandard2.0"}, vulnerable: 3},
		{version: "6.0.2", frameworks: []string{"netstandard2.0"}},
		{version: "8.0.0", frameworks: []string{"netstandard2.0"}},
		{version: "8.0.1", frameworks: []string{"netstandard2.0"}},
	}
	if vulnerable8 {
		leaf[2].vulnerable = 3
	}
	feed := newGoldenFeed(t, []goldenFeedPackage{
		{id: "Top", versions: []goldenFeedVersion{
			{version: "6.0.0", frameworks: []string{"net6.0"}, deps: map[string]string{"Leaf": "[6.0.0, )"}},
			{version: "8.0.0", frameworks: []string{"net8.0"}, deps: map[string]string{"Leaf": "[8.0.0, )"}},
		}},
		{id: "Leaf", versions: leaf},
	}, false)
	root, _ = nugetFixWorkspace(t, feed.indexURL(), cpm, false)
	project := `<Project>
  <PropertyGroup>
    <TargetFrameworks>net6.0;net8.0</TargetFrameworks>
  </PropertyGroup>
  <ItemGroup Condition="'$(TargetFramework)' == 'net6.0'">
    <PackageReference Include="Top" Version="6.0.0" />
  </ItemGroup>
  <ItemGroup Condition=" '$(TargetFramework)'=='net8.0' ">
    <PackageReference Include="Top" Version="8.0.0" />
  </ItemGroup>
</Project>
`
	if cpm {
		project = strings.ReplaceAll(project, " Version=", " VersionOverride=")
	}
	app = writeCLIProject(t, root, "Multi", project)
	writeAssetsFile(t, app,
		assetsTarget{framework: "net6.0", refs: map[string]string{"Top": "6.0.0"},
			libraries: map[string]map[string]string{"Top/6.0.0": {"Leaf": "[6.0.0, )"}, "Leaf/6.0.0": nil}},
		assetsTarget{framework: "net8.0", refs: map[string]string{"Top": "8.0.0"},
			libraries: map[string]map[string]string{"Top/8.0.0": {"Leaf": "[8.0.0, )"}, "Leaf/8.0.0": nil}})
	return root, app
}

// A package that resolves to another version in each target framework is
// fixed in each under that framework's condition: one version for all of
// them would be a downgrade in one, which restore refuses (NU1605).
func TestUpdateNuGetTransitiveWritesAVersionPerFramework(t *testing.T) {
	root, app := nugetMultiTargetWorkspace(t, true, false)
	code, stdout, stderr := runHermetic(t, "update", "Leaf", "--project", root, "--file", app, "--format", "json")
	doc := decodePlan(t, stdout)
	if code != ExitSuccess || len(doc.Changed) != 1 || len(doc.Changes) != 2 {
		t.Fatalf("code=%d changed=%q changes=%+v stderr=%s", code, doc.Changed, doc.Changes, stderr)
	}
	want := `  <ItemGroup Condition="'$(TargetFramework)' == 'net6.0'">
    <PackageReference Include="Top" Version="6.0.0" />
    <PackageReference Include="Leaf" Version="6.0.2" />
  </ItemGroup>
  <ItemGroup Condition=" '$(TargetFramework)'=='net8.0' ">
    <PackageReference Include="Top" Version="8.0.0" />
    <PackageReference Include="Leaf" Version="8.0.1" />
  </ItemGroup>
`
	if text := readText(t, app); !strings.Contains(text, want) {
		t.Fatalf("Multi.csproj:\n%s", text)
	}
}

// Only the framework that resolves a vulnerable version gets a reference.
func TestUpdateNuGetTransitiveLeavesOtherFrameworksAlone(t *testing.T) {
	root, app := nugetMultiTargetWorkspace(t, false, false)
	code, stdout, stderr := runHermetic(t, "update", "Leaf", "--project", root, "--file", app, "--format", "json")
	doc := decodePlan(t, stdout)
	if code != ExitSuccess || len(doc.Fixes) != 1 || doc.Fixes[0].Description != "override Leaf 6.0.0 → 6.0.2 for net6.0" {
		t.Fatalf("code=%d fixes=%+v stderr=%s", code, doc.Fixes, stderr)
	}
	text := readText(t, app)
	if strings.Count(text, `Include="Leaf"`) != 1 || !strings.Contains(text, `<PackageReference Include="Leaf" Version="6.0.2" />
  </ItemGroup>
  <ItemGroup Condition=" '$(TargetFramework)'=='net8.0' ">`) {
		t.Fatalf("Multi.csproj:\n%s", text)
	}
}

// Central package management has one version for every framework, so the
// fix is refused there, as a whole, and nothing is written.
func TestUpdateNuGetTransitiveRefusesFrameworksUnderCentralPackageManagement(t *testing.T) {
	root, app := nugetMultiTargetWorkspace(t, true, true)
	before := readText(t, app)
	code, stdout, stderr := runHermetic(t, "update", "Leaf", "--project", root, "--file", app, "--format", "json")
	if code != ExitRefused || readText(t, app) != before || !strings.Contains(stderr, "VersionOverride") {
		t.Fatalf("code=%d stdout=%s stderr=%s", code, stdout, stderr)
	}
}

// Two projects' fixes of one package are written in one run: each its own
// PackageReference, and the central version they share, or the pin alone,
// once.
func TestUpdateNuGetTransitiveFixesTwoProjectsInOneRun(t *testing.T) {
	for _, c := range []struct {
		name         string
		cpm, pinning bool
		reference    string
		changed      int
	}{
		{"own versions", false, false, `<PackageReference Include="Leaf" Version="1.2.0" />`, 2},
		{"central versions", true, false, `<PackageReference Include="Leaf" />`, 3},
		{"central pins", true, true, "", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			feed := nugetFixFeed(t)
			root, app := nugetFixWorkspace(t, feed.indexURL(), c.cpm, c.pinning)
			reference := `<PackageReference Include="Top" Version="1.0.0" />`
			if c.cpm {
				reference = `<PackageReference Include="Top" />`
			}
			other := writeCLIProject(t, root, "Other", `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup>`+reference+`</ItemGroup></Project>`)
			writeAssetsFile(t, other, assetsTarget{
				framework: "net8.0",
				refs:      map[string]string{"Top": "1.0.0"},
				libraries: map[string]map[string]string{"Top/1.0.0": {"Leaf": "[1.0.0, 2.0.0)"}, "Leaf/1.0.0": nil},
			})
			code, stdout, stderr := runHermetic(t, "update", "Leaf", "--project", root, "--all", "--format", "json")
			doc := decodePlan(t, stdout)
			if code != ExitSuccess || len(doc.Changed) != c.changed || len(doc.Changes) != c.changed {
				t.Errorf("code=%d changed=%q changes=%+v stderr=%s", code, doc.Changed, doc.Changes, stderr)
			}
			if strings.Contains(stderr, "again") {
				t.Errorf("asks for another run: %s", stderr)
			}
			for _, project := range []string{app, other} {
				if text := readText(t, project); c.reference != "" && strings.Count(text, c.reference) != 1 {
					t.Errorf("%s:\n%s", project, text)
				}
			}
			if c.cpm {
				if text := readText(t, filepath.Join(root, "Directory.Packages.props")); strings.Count(text, `<PackageVersion Include="Leaf" Version="1.2.0" />`) != 1 {
					t.Errorf("Directory.Packages.props:\n%s", text)
				}
			}
		})
	}
}
