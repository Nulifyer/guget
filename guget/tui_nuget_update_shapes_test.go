package main

import (
	"fmt"
	"maps"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	ui "github.com/nulifyer/guget/internal/ui"
)

// The TUI's u edits the same text the CLI does, and runs no dotnet: not
// for an SDK project, a restored one, conditions anywhere, or an import.

// unrelatedConditionShapes have conditions on properties and items that
// have no say in A's version, such as Nullable or IsTestProject. Most real
// repositories have such conditions; they change nothing about the edit.
// TestUpdateShapesMatchDotnet holds them to MSBuild too.
var unrelatedConditionShapes = func() []updateShape {
	edit := []shapeEdit{{"App.csproj", `Include="A" Version="1.0.0"`, `Include="A" Version="2.0.0"`}}
	shape := func(name, body, props, targets string) updateShape {
		files := map[string]string{"App.csproj": shapeProject(body)}
		if props != "" {
			files["Directory.Build.props"] = props
		}
		if targets != "" {
			files["Directory.Build.targets"] = targets
		}
		return updateShape{name: name, files: files, edits: edit}
	}
	return []updateShape{
		shape("conditional group in the project",
			`<PropertyGroup Condition="'$(Configuration)' == 'Release'"><Optimize>true</Optimize></PropertyGroup>`+shapeReference, "", ""),
		shape("conditional property in the project",
			`<PropertyGroup><Nullable Condition="'$(Nullable)' == ''">enable</Nullable></PropertyGroup>`+shapeReference, "", ""),
		shape("conditional properties in Directory.Build.props", shapeReference, `<Project>
  <PropertyGroup><IsTestProject Condition="$(MSBuildProjectName.EndsWith('Tests'))">true</IsTestProject></PropertyGroup>
  <PropertyGroup Condition="'$(IsTestProject)' != 'true'"><TreatWarningsAsErrors>true</TreatWarningsAsErrors></PropertyGroup>
  <PropertyGroup Condition="'$(TargetFramework)' == 'net8.0'"><LangVersion>latest</LangVersion></PropertyGroup>
</Project>`, ""),
		shape("conditional property in Directory.Build.targets", shapeReference, "",
			`<Project><PropertyGroup Condition="'$(OutputType)' == 'Exe'"><SelfContained>false</SelfContained></PropertyGroup></Project>`),
		shape("conditional analyzers in Directory.Build.props", shapeReference, `<Project>
  <ItemGroup Condition="'$(Configuration)' == 'Debug'">
    <PackageReference Include="StyleCop.Analyzers" Version="1.1.118"><PrivateAssets>all</PrivateAssets></PackageReference>
    <PackageReference Include="StyleCop.Analyzers" Version="1.1.118"/>
  </ItemGroup>
  <ItemGroup Condition="'$(MSBuildProjectName)' != 'Analyzers'">
    <ProjectReference Include="$(MSBuildThisFileDirectory)src/Analyzers/Analyzers.csproj" OutputItemType="Analyzer"/>
  </ItemGroup>
</Project>`, ""),
		shape("conditional items of other types and packages",
			shapeReference+`<ItemGroup><Compile Remove="Generated/**" Condition="'$(SkipGenerated)' == 'true'"/>
  <PackageReference Include="B" Version="1.0.0" Condition="'$(TargetFramework)' == 'net48'"/>
  <PackageReference Include="C" Version="1.0.0"><PrivateAssets Condition="'$(IsTestProject)' == 'true'">all</PrivateAssets></PackageReference>
</ItemGroup>`, "", ""),
		shape("conditional property used by another package's version",
			`<PropertyGroup Condition="'$(Configuration)' == 'Debug'"><BVersion>2.0.0</BVersion></PropertyGroup>`+shapeReference+
				`<ItemGroup><PackageReference Include="B" Version="$(BVersion)"/></ItemGroup>`, "", ""),
	}
}()

// u edits A where it is written with unrelated conditions around it.
func TestQuickUpdateAllowsConditionsOnUnrelatedPropertiesAndItems(t *testing.T) {
	for _, test := range unrelatedConditionShapes {
		t.Run(test.name, func(t *testing.T) {
			files := maps.Clone(test.files)
			maps.Copy(files, restoredPackageImports("App.csproj"))
			m, messages, root := newActionTestAppFiles(t, files, actionTestPackages())
			path := filepath.Join(root, "App.csproj")
			before := readFile(t, path)
			selectProjectFile(t, m, path)
			m.selectPackageByName("A")
			updateWithoutSDK(t, m, messages, 'u')
			want := strings.Replace(before, test.edits[0].old, test.edits[0].new, 1)
			if after := readFile(t, path); after != want {
				t.Fatalf("unexpected source edit:\n%s", after)
			}
		})
	}
}

// An SDK project, fresh or restored, is edited by u and planned by the CLI
// without the SDK.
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
				parsed, err := msbuild.ParseCsproj(path)
				if err != nil {
					t.Fatal(err)
				}
				plan, _, err := nuget.BuildMutationPlan("update", "A", "3.0.0", []*msbuild.ParsedProject{parsed})
				if err != nil || plan.Len() != 1 {
					t.Fatalf("the CLI's plan: len=%d err=%v", plan.Len(), err)
				}
			})
		}
	}
}

// Targets and task registrations take no part in which version restore
// reads, and a project reference whose path static evaluation cannot
// expand says nothing about this project's versions. nopCommerce's plugins
// have both.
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
				var asks []string
				if !all {
					asks = []string{"A 2.0.0 Two.csproj"}
				}
				updateWithoutSDK(t, m, messages, key, asks...)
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

// A VersionOverride is the version restore reads for the reference that
// sets it, so u edits it and leaves the central version alone; the CLI
// edits the same text.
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
			selectProjectFile(t, m, path)
			m.selectPackageByName("A")
			updateWithoutSDK(t, m, messages, 'u')
			if data := readFile(t, owner); !strings.Contains(data, test.want) {
				t.Fatalf("owner not edited:\n%s", data)
			}
			if readFile(t, filepath.Join(root, "Directory.Packages.props")) != central {
				t.Fatal("the central version changed")
			}
			parsed, err := msbuild.ParseCsproj(path)
			if err != nil {
				t.Fatal(err)
			}
			plan, _, _, err := nuget.PlanPackageMutation("update", "A", "3.0.0", []nuget.MutationTarget{{Project: parsed}}, nuget.MutationOptions{})
			if err != nil || len(plan.Paths()) != 1 || !samePath(plan.Paths()[0], owner) {
				t.Fatalf("the CLI's plan: paths=%v err=%v", plan.Paths(), err)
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
		_, _, _, err = nuget.PlanPackageMutation("update", "A", "2.0.0", []nuget.MutationTarget{{Project: project}}, nuget.MutationOptions{})
		if err == nil || !strings.Contains(err.Error(), "NU1013") {
			t.Fatalf("err = %v", err)
		}
	})
}

// Declarations under TargetFramework conditions are one row each, and u on
// a row moves its declaration to the newest version its own framework can
// use: A 2.0.0 for net8.0 and 3.0.0 for net9.0.
func TestQuickUpdateMovesEachFrameworksDeclaration(t *testing.T) {
	const project = `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFrameworks>net8.0;net9.0</TargetFrameworks></PropertyGroup>` +
		`<ItemGroup Condition="'$(TargetFramework)' == 'net8.0'"><PackageReference Include="A" Version="1.0.0"/></ItemGroup>` +
		`<ItemGroup Condition="'$(TargetFramework)' == 'net9.0'"><PackageReference Include="A" Version="1.5.0"/></ItemGroup></Project>`
	m, messages, root := newActionTestAppFiles(t, map[string]string{"App.csproj": project}, actionTestPackages())
	path := filepath.Join(root, "App.csproj")
	selectProjectFile(t, m, path)
	var conditions []string
	for _, row := range m.packages.rows {
		if row.eco != nil && row.name == "A" {
			conditions = append(conditions, fmt.Sprintf("%s/%d", row.eco.Dep.Condition, len(row.eco.Refs)))
		}
	}
	if strings.Join(conditions, "|") != "TargetFramework net8.0/1|TargetFramework net9.0/1" {
		t.Fatalf("rows of A: %q", conditions)
	}
	selectRow := func(condition string) {
		t.Helper()
		for i, row := range m.packages.rows {
			if row.eco != nil && row.name == "A" && row.eco.Dep.Condition == condition {
				m.packages.cursor = i
				return
			}
		}
		t.Fatalf("no row of A under %s", condition)
	}
	selectRow("TargetFramework net9.0")
	updateWithoutSDK(t, m, messages, 'u')
	if after := readFile(t, path); after != strings.Replace(project, `Version="1.5.0"`, `Version="3.0.0"`, 1) {
		t.Fatalf("after u on net9.0:\n%s", after)
	}
	selectRow("TargetFramework net8.0")
	updateWithoutSDK(t, m, messages, 'u')
	want := strings.NewReplacer(`Version="1.0.0"`, `Version="2.0.0"`, `Version="1.5.0"`, `Version="3.0.0"`).Replace(project)
	if after := readFile(t, path); after != want {
		t.Fatalf("project:\n%s", after)
	}
}

// A version taken from a property is updated by editing the property, and
// the question and the status say which other packages it moves.
func TestQuickUpdateOfASharedPropertyNamesThePackagesSharingIt(t *testing.T) {
	const props = `<Project><PropertyGroup><TestVersion>1.0.0</TestVersion></PropertyGroup></Project>`
	project := `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup>` +
		`<PackageReference Include="A" Version="$(TestVersion)"/><PackageReference Include="B" Version="$(TestVersion)"/><PackageReference Include="C" Version="1.0.0"/></ItemGroup></Project>`
	m, messages, root := newActionTestAppFiles(t, map[string]string{"App.csproj": project, "Directory.Build.props": props}, actionTestPackages())
	path := filepath.Join(root, "App.csproj")
	selectProjectFile(t, m, path)
	m.selectPackageByName("A")
	updateWithoutSDK(t, m, messages, 'u', "B 2.0.0")
	if data := readFile(t, filepath.Join(root, "Directory.Build.props")); data != strings.Replace(props, "1.0.0", "2.0.0", 1) {
		t.Fatalf("props: %s", data)
	}
	if readFile(t, path) != project {
		t.Fatal("the project changed")
	}
	if !strings.Contains(m.ctx.StatusLine, "Updated A to 2.0.0 (1 file); TestVersion also sets B") {
		t.Fatalf("status does not name the property and B: %s", m.ctx.StatusLine)
	}
}
