package main

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	ui "github.com/nulifyer/guget/internal/ui"
)

// selectProjectFile selects the project whose manifest is path and
// focuses its package list.
func selectProjectFile(t *testing.T, m *App, path string) {
	t.Helper()
	for i, item := range m.projects.items {
		if item.eco != nil && samePath(item.eco.project.Manifest, path) {
			m.projects.cursor = i
			m.focus = focusPackages
			m.rebuildPackageRows()
			m.refreshDetail()
			return
		}
	}
	t.Fatalf("no project %s", path)
}

// updateWithoutSDK presses key with no dotnet on PATH, so an update that
// needed MSBuild evaluation would fail, and waits for the write and the
// reload after it.
func updateWithoutSDK(t *testing.T, m *App, messages <-chan ui.Event, key rune) {
	t.Helper()
	t.Setenv("PATH", t.TempDir())
	cmd := m.HandleEvent(ui.KeyPress(ui.Key{Code: key, Text: string(key)}))
	if cmd == nil {
		t.Fatalf("update did not start: %s", m.ctx.StatusLine)
	}
	executeActionCmd(t, m, cmd)
	if m.ctx.StatusIsErr {
		t.Fatalf("update failed: %s", m.ctx.StatusLine)
	}
	finishActionReload(t, m, messages)
}

func TestReadySDKQuickUpdateNeedsNoSDKProcess(t *testing.T) {
	for _, extension := range []string{".csproj", ".fsproj", ".vbproj"} {
		for _, state := range []string{"fresh", "restored"} {
			t.Run(extension+"/"+state, func(t *testing.T) {
				project := `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0"/><PackageReference Include="B" Version="1.0.0"/></ItemGroup></Project>`
				files := map[string]string{
					"App" + extension:       project,
					"Directory.Build.props": `<Project><Import Project="Shared.props"/></Project>`,
					"Shared.props":          `<Project><ItemGroup><PackageReference Include="Other" Version="1.0.0"/></ItemGroup></Project>`,
				}
				if state == "restored" {
					maps.Copy(files, restoredPackageImports("App"+extension))
				}
				m, messages, root := newActionTestAppFiles(t, files, actionTestPackages())
				path := filepath.Join(root, "App"+extension)
				parsed, err := msbuild.ParseCsproj(path)
				if err != nil {
					t.Fatal(err)
				}
				if !parsed.RequiresEvaluation {
					t.Fatal("fixture must exercise the SDK/import evaluation policy")
				}
				selectProjectFile(t, m, path)
				m.selectPackageByName("A")
				updateWithoutSDK(t, m, messages, 'u')
				want := strings.Replace(project, `Include="A" Version="1.0.0"`, `Include="A" Version="2.0.0"`, 1)
				if after := readFile(t, path); after != want {
					t.Fatalf("unexpected source edit: %s", after)
				}
				row := m.rowByName("A")
				if row == nil || row.eco == nil || row.eco.Current != "2.0.0" || m.ctx.Saving || m.ctx.Reloading {
					t.Fatal("the written version did not reach the idle row")
				}
				parsed, err = msbuild.ParseCsproj(path)
				if err != nil {
					t.Fatal(err)
				}
				if _, _, err := nuget.BuildMutationPlan("update", "A", "3.0.0", []*msbuild.ParsedProject{parsed}); err == nil || !strings.Contains(err.Error(), "requires MSBuild evaluation") {
					t.Fatalf("CLI evaluation policy changed: %v", err)
				}
			})
		}
	}
}

// Targets and task registrations take no part in evaluation, which is all
// MSBuild's fallback (-getItem) sees, and a project reference whose path
// static evaluation cannot expand says nothing about who owns this
// project's package versions. nopCommerce's plugins have both, and are
// still edited without starting dotnet.
func TestQuickUpdateIgnoresTargetsTasksAndProjectReferencePaths(t *testing.T) {
	project := `<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>
  <ItemGroup><PackageReference Include="A" Version="1.0.0"/></ItemGroup>
  <ItemGroup><ProjectReference Include="$(SolutionDir)\Lib\Lib.csproj"/></ItemGroup>
  <UsingTask TaskName="Clear" AssemblyFile="Clear.dll"/>
  <Target Name="AfterBuildClear" AfterTargets="Build" Condition="'$(Configuration)' == 'Release'">
    <ItemGroup><Stale Include="$(OutDir)*.pdb"/></ItemGroup>
    <MSBuild Projects="Clear.proj" Properties="PluginPath=$(OutDir)" Targets="Clear"/>
    <Delete Files="@(Stale)"/>
  </Target>
</Project>`
	files := map[string]string{
		"App.csproj":              project,
		"Directory.Build.targets": `<Project><Target Name="Stamp" BeforeTargets="Build"><Message Text="built"/></Target></Project>`,
	}
	m, messages, root := newActionTestAppFiles(t, files, actionTestPackages())
	path := filepath.Join(root, "App.csproj")
	selectProjectFile(t, m, path)
	m.selectPackageByName("A")
	updateWithoutSDK(t, m, messages, 'u')
	want := strings.Replace(project, `Include="A" Version="1.0.0"`, `Include="A" Version="2.0.0"`, 1)
	if after := readFile(t, path); after != want {
		t.Fatalf("unexpected source edit: %s", after)
	}
}

func TestLiteralUpdateRetainsEvaluationForUncertainOwnership(t *testing.T) {
	const reference = `<ItemGroup><PackageReference Include="A" Version="1.0.0"/></ItemGroup>`
	for _, test := range []struct {
		name, body, props, targets string
	}{
		{"conditional reference", `<ItemGroup><PackageReference Include="A" Version="1.0.0" Condition="false"/></ItemGroup>`, "", ""},
		{"conditional metadata", `<ItemGroup><PackageReference Include="A"><Version Condition="false">1.0.0</Version></PackageReference></ItemGroup>`, "", ""},
		{"implicit metadata", `<ItemGroup><PackageReference Include="A" Version="1.0.0"><IsImplicitlyDefined>true</IsImplicitlyDefined></PackageReference></ItemGroup>`, "", ""},
		{"duplicate reference", reference + reference, "", ""},
		{"override and version", `<ItemGroup><PackageReference Include="A" VersionOverride="1.0.0" Version="1.0.0"/></ItemGroup>`, "", ""},
		{"override attribute and metadata", `<ItemGroup><PackageReference Include="A" VersionOverride="1.0.0"><VersionOverride>1.0.0</VersionOverride></PackageReference></ItemGroup>`, "", ""},
		{"conditional override", `<ItemGroup><PackageReference Include="A"><VersionOverride Condition="false">1.0.0</VersionOverride></PackageReference></ItemGroup>`, "", ""},
		{"property override", `<PropertyGroup><V>1.0.0</V></PropertyGroup><ItemGroup><PackageReference Include="A" VersionOverride="$(V)"/></ItemGroup>`, "", ""},
		{"property version", `<PropertyGroup><V>1.0.0</V></PropertyGroup><ItemGroup><PackageReference Include="A" Version="$(V)"/></ItemGroup>`, "", ""},
		{"conditional import", reference + `<Import Project="Shared.props" Condition="false"/>`, reference, ""},
		{"competing imported owner", reference + `<Import Project="Shared.props"/>`, reference, ""},
		{"unresolved import", reference + `<Import Project="$(Unknown)/Shared.props"/>`, "", ""},
		{"choose", reference + `<Choose><When Condition="true"><ItemGroup><PackageReference Update="A" Version="9.0.0"/></ItemGroup></When></Choose>`, "", ""},
		{"remove", reference + `<ItemGroup><PackageReference Remove="A"/></ItemGroup>`, "", ""},
		{"update", reference + `<ItemGroup><PackageReference Update="A" Version="9.0.0"/></ItemGroup>`, "", ""},
		{"directory targets", reference, "", `<Project><ItemGroup><PackageReference Update="A" Version="9.0.0"/></ItemGroup></Project>`},
		{"custom targets path", `<PropertyGroup><DirectoryBuildTargetsPath>Custom.targets</DirectoryBuildTargetsPath></PropertyGroup>` + reference, "", ""},
		{"custom restore output", `<PropertyGroup><BaseIntermediateOutputPath>custom-obj/</BaseIntermediateOutputPath></PropertyGroup>` + reference, "", ""},
		// MSBuild item types and metadata names ignore case.
		{"update in another case", reference + `<ItemGroup><packageReference Update="A" Version="9.0.0"/></ItemGroup>`, "", ""},
		{"remove in another case", reference + `<ItemGroup><packagereference Remove="A"/></ItemGroup>`, "", ""},
		{"version attribute in another case", `<ItemGroup><PackageReference Include="A" version="1.0.0"/></ItemGroup>`, "", ""},
		{"version element in another case", `<ItemGroup><PackageReference Include="A"><VERSION>1.0.0</VERSION></PackageReference></ItemGroup>`, "", ""},
		{"imported update in another case", reference + `<Import Project="Shared.props"/>`, `<ItemGroup><PACKAGEREFERENCE Update="A" Version="9.0.0"/></ItemGroup>`, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "App.csproj")
			before := `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>` + test.body + `</Project>`
			mustWriteFile(t, path, before)
			if test.props != "" {
				mustWriteFile(t, filepath.Join(root, "Shared.props"), `<Project>`+test.props+`</Project>`)
			}
			if test.targets != "" {
				mustWriteFile(t, filepath.Join(root, "Directory.Build.targets"), test.targets)
			}
			project, err := msbuild.ParseCsproj(path)
			if err != nil {
				t.Fatal(err)
			}
			if nuget.CanEditLiteralDeclaration(project, "A") {
				t.Fatal("uncertain ownership bypassed evaluation")
			}
			t.Setenv("PATH", t.TempDir())
			_, _, _, err = nuget.PlanPackageMutation("update", "A", "2.0.0", []nuget.MutationTarget{{Project: project}}, nuget.MutationOptions{StaticOwnership: true})
			if err == nil || !strings.Contains(err.Error(), "requires MSBuild evaluation") {
				t.Fatalf("did not retain evaluation: %v", err)
			}
			after, _ := os.ReadFile(path)
			if string(after) != before {
				t.Fatal("refused update changed source")
			}
		})
	}
}

// restoredPackageImports are the obj/ files restore generates for the
// project file named project, by path relative to its directory. They
// match the generated import that previously forced an unrelated ProjectA
// update through MSBuild after restore. These are build inputs, not
// declaration owners for the TUI's literal source edit.
func restoredPackageImports(project string) map[string]string {
	generated := "obj/" + project + ".nuget.g"
	return map[string]string{
		generated + ".props": `<Project xmlns="http://schemas.microsoft.com/developer/msbuild/2003">
  <PropertyGroup Condition=" '$(ExcludeRestorePackageImports)' != 'true' ">
    <RestoreSuccess>True</RestoreSuccess>
    <NuGetPackageRoot>$(UserProfile)/.nuget/packages/</NuGetPackageRoot>
  </PropertyGroup>
</Project>`,
		generated + ".targets": `<Project xmlns="http://schemas.microsoft.com/developer/msbuild/2003">
  <ImportGroup Condition=" '$(ExcludeRestorePackageImports)' != 'true' ">
    <Import Project="$(NuGetPackageRoot)microsoft.extensions.logging.abstractions/9.0.0/buildTransitive/net8.0/Microsoft.Extensions.Logging.Abstractions.targets" Condition="Exists('$(NuGetPackageRoot)microsoft.extensions.logging.abstractions/9.0.0/buildTransitive/net8.0/Microsoft.Extensions.Logging.Abstractions.targets')" />
  </ImportGroup>
</Project>`,
	}
}

func TestReadySharedLiteralUpdateNeedsNoSDKProcess(t *testing.T) {
	for _, kind := range []string{"imported", "central"} {
		for _, all := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/all=%v", kind, all), func(t *testing.T) {
				owner := "Shared.props"
				body := `<Import Project="Shared.props"/>`
				declaration := `<Project><ItemGroup><PackageReference Include="A" Version="1.0.0"/></ItemGroup></Project>`
				if kind == "central" {
					owner = "Directory.Packages.props"
					body = `<ItemGroup><PackageReference Include="A"/></ItemGroup>`
					declaration = `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup><PackageVersion Include="A" Version="1.0.0"/></ItemGroup></Project>`
				}
				files := map[string]string{owner: declaration}
				for _, name := range []string{"One", "Two"} {
					files[name+".csproj"] = `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>` + body + `</Project>`
					maps.Copy(files, restoredPackageImports(name+".csproj"))
				}
				m, messages, root := newActionTestAppFiles(t, files, actionTestPackages())
				selectProjectFile(t, m, filepath.Join(root, "One.csproj"))
				m.selectPackageByName("A")
				key := 'u'
				if all {
					key = 'U'
				}
				updateWithoutSDK(t, m, messages, key)
				if data := readFile(t, filepath.Join(root, owner)); data != strings.Replace(declaration, `Version="1.0.0"`, `Version="2.0.0"`, 1) {
					t.Fatalf("owner: %s", data)
				}
				for _, name := range []string{"One", "Two"} {
					parsed, err := msbuild.ParseCsproj(filepath.Join(root, name+".csproj"))
					if err != nil {
						t.Fatal(err)
					}
					for ref := range parsed.Packages {
						if ref.Name == "A" && ref.Requested != "2.0.0" {
							t.Fatalf("consumer stale: %s %+v", name, ref)
						}
					}
				}
				m.selectPackageByName("A")
				if cmd := m.HandleEvent(ui.KeyPress(ui.Key{Code: key, Text: string(key)})); cmd != nil || m.ctx.Saving {
					t.Fatalf("an update with nothing newer started: %q", m.ctx.StatusLine)
				}
			})
		}
	}
}

func TestCentralLiteralUpdateRejectsAmbiguousDeclarations(t *testing.T) {
	for _, extra := range []string{
		`<ItemGroup><PackageVersion Include="A" Version="3.0.0"/></ItemGroup>`,
		`<ItemGroup><PackageReference Include="A"/></ItemGroup>`,
		`<ItemGroup Condition="false"><PackageVersion Include="A" Version="3.0.0"/></ItemGroup>`,
		`<Choose><When Condition="true"><ItemGroup><PackageVersion Update="A" Version="3.0.0"/></ItemGroup></When></Choose>`,
	} {
		root := t.TempDir()
		path := filepath.Join(root, "App.csproj")
		mustWriteFile(t, path, `<Project Sdk="Microsoft.NET.Sdk"><ItemGroup><PackageReference Include="A"/></ItemGroup></Project>`)
		mustWriteFile(t, filepath.Join(root, "Directory.Packages.props"), `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup><PackageVersion Include="A" Version="1.0.0"/></ItemGroup>`+extra+`</Project>`)
		project, err := msbuild.ParseCsproj(path)
		if err != nil {
			t.Fatal(err)
		}
		if nuget.CanEditLiteralDeclaration(project, "A") {
			t.Fatalf("ambiguous CPM accepted: %s", extra)
		}
	}
}

// An Update or Remove spelled in another case still applies in MSBuild and in
// static evaluation, which match item types ignoring case. The literal check
// must not miss it and edit the shadowed VersionOverride.
func TestVersionOverrideWithItemInAnotherCaseKeepsEvaluation(t *testing.T) {
	for name, items := range map[string]string{
		"update": `<PackageReference Include="A" VersionOverride="2.0.0"/></ItemGroup><ItemGroup><packageReference Update="A" VersionOverride="5.0.0"/>`,
		"remove": `<PackageReference Include="A" VersionOverride="2.0.0"/></ItemGroup><ItemGroup><packageReference Remove="A"/>`,
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			mustWriteFile(t, filepath.Join(root, "Directory.Packages.props"), `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup><PackageVersion Include="A" Version="1.0.0"/></ItemGroup></Project>`)
			path := filepath.Join(root, "App", "App.csproj")
			before := `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup>` + items + `</ItemGroup></Project>`
			mustWriteFile(t, path, before)
			project, err := msbuild.ParseCsproj(path)
			if err != nil {
				t.Fatal(err)
			}
			if name == "update" {
				if declaration := project.Declarations["a"]; declaration.VersionSource != msbuild.VersionOverride {
					t.Fatalf("static evaluation missed the update: %+v", declaration)
				}
				for ref := range project.Packages {
					if ref.Requested != "5.0.0" {
						t.Fatalf("static evaluation did not apply the update: %+v", ref)
					}
				}
			}
			if nuget.CanEditLiteralDeclaration(project, "A") {
				t.Fatal("the literal check missed an item in another case")
			}
			t.Setenv("PATH", t.TempDir())
			_, _, _, err = nuget.PlanPackageMutation("update", "A", "6.0.0", []nuget.MutationTarget{{Project: project}}, nuget.MutationOptions{StaticOwnership: true})
			if err == nil || !strings.Contains(err.Error(), "requires MSBuild evaluation") {
				t.Fatalf("did not retain evaluation: %v", err)
			}
			if readFile(t, path) != before {
				t.Fatal("refused update changed source")
			}
		})
	}
}

// A VersionOverride is the effective version in the file that declares the
// reference. Static evaluation establishes that owner, so the TUI edits it
// without the SDK, leaving the central version alone.
func TestVersionOverrideUsesTheStaticOwner(t *testing.T) {
	const central = `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup><PackageVersion Include="A" Version="1.0.0"/><PackageVersion Include="B" Version="1.0.0"/></ItemGroup></Project>`
	for _, test := range []struct {
		name, project, imported, want string
	}{
		{name: "attribute", project: `<ItemGroup><PackageReference Include="A" VersionOverride="1.0.0"/><PackageReference Include="B"/></ItemGroup>`,
			want: `VersionOverride="2.0.0"`},
		{name: "child element", project: `<ItemGroup><PackageReference Include="A"><VersionOverride>1.0.0</VersionOverride></PackageReference></ItemGroup>`,
			want: `<VersionOverride>2.0.0</VersionOverride>`},
		{name: "imported file", project: `<Import Project="Overrides.props"/>`,
			imported: `<Project><ItemGroup><PackageReference Include="A" VersionOverride="1.0.0"/></ItemGroup></Project>`, want: `VersionOverride="2.0.0"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			files := map[string]string{
				"Directory.Packages.props": central,
				"App.csproj":               `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>` + test.project + `</Project>`,
			}
			if test.imported != "" {
				files["Overrides.props"] = test.imported
			}
			maps.Copy(files, restoredPackageImports("App.csproj"))
			m, messages, root := newActionTestAppFiles(t, files, actionTestPackages())
			path := filepath.Join(root, "App.csproj")
			owner := path
			if test.imported != "" {
				owner = filepath.Join(root, "Overrides.props")
			}
			project, err := msbuild.ParseCsproj(path)
			if err != nil {
				t.Fatal(err)
			}
			if !project.RequiresEvaluation || !nuget.CanEditLiteralDeclaration(project, "A") {
				t.Fatalf("requires=%v; static evaluation should decide the override edit", project.RequiresEvaluation)
			}
			selectProjectFile(t, m, path)
			m.selectPackageByName("A")
			updateWithoutSDK(t, m, messages, 'u')
			if data := readFile(t, owner); !strings.Contains(data, test.want) {
				t.Fatalf("owner not edited:\n%s", data)
			}
			if readFile(t, filepath.Join(root, "Directory.Packages.props")) != central {
				t.Fatal("the central version changed")
			}
			// The CLI keeps MSBuild evaluation as the authority.
			parsed, err := msbuild.ParseCsproj(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, _, err := nuget.PlanPackageMutation("update", "A", "3.0.0", []nuget.MutationTarget{{Project: parsed}}, nuget.MutationOptions{Runner: failingRunner{}}); err == nil || !strings.Contains(err.Error(), "requires MSBuild evaluation") {
				t.Fatalf("CLI planning skipped MSBuild: %v", err)
			}
		})
	}
	t.Run("disabled overrides are refused", func(t *testing.T) {
		root := t.TempDir()
		mustWriteFile(t, filepath.Join(root, "Directory.Packages.props"), strings.Replace(central, `</PropertyGroup>`, `<CentralPackageVersionOverrideEnabled>false</CentralPackageVersionOverrideEnabled></PropertyGroup>`, 1))
		path := filepath.Join(root, "App.csproj")
		mustWriteFile(t, path, `<Project Sdk="Microsoft.NET.Sdk"><ItemGroup><PackageReference Include="A" VersionOverride="1.0.0"/></ItemGroup></Project>`)
		project, err := msbuild.ParseCsproj(path)
		if err != nil {
			t.Fatal(err)
		}
		_, _, _, err = nuget.PlanPackageMutation("update", "A", "2.0.0", []nuget.MutationTarget{{Project: project}}, nuget.MutationOptions{Runner: failingRunner{}})
		if err == nil || !strings.Contains(err.Error(), "NU1013") {
			t.Fatalf("err = %v", err)
		}
	})
}
