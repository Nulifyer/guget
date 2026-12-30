package main

import (
	"encoding/json"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	ui "github.com/nulifyer/guget/internal/ui"
)

// guget updates a NuGet package by editing the text that sets its version
// wherever that text is written, and never runs dotnet to decide where.
// The shapes below are the ones that used to need MSBuild evaluation.

// shapeEdit is one expected edit: in file, every old becomes new.
type shapeEdit struct{ file, old, new string }

const (
	shapeReference        = `<ItemGroup><PackageReference Include="A" Version="1.0.0"/></ItemGroup>`
	shapeCentralReference = `<ItemGroup><PackageReference Include="A"/></ItemGroup>`
	shapeCentral          = `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup><PackageVersion Include="A" Version="1.0.0"/></ItemGroup></Project>`
	shapeCentralVersion   = `Include="A" Version="1.0.0"`
)

// shapeProject is App.csproj for net8.0 with body.
func shapeProject(body string) string {
	return `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>` + body + `</Project>`
}

// shapeCentralFiles is a central package management workspace whose
// project has body.
func shapeCentralFiles(body string) map[string]string {
	return map[string]string{"Directory.Packages.props": shapeCentral, "App.csproj": shapeProject(body)}
}

// shapePerFrameworkProps defines AVersion once for net8.0 and once for
// net9.0.
const shapePerFrameworkProps = `<Project><PropertyGroup><AVersion Condition="'$(TargetFramework)' == 'net8.0'">1.0.0</AVersion><AVersion Condition="'$(TargetFramework)' != 'net8.0'">1.5.0</AVersion></PropertyGroup></Project>`

// toCurrent is the edit of A's central version to 2.0.0, the newest A
// net8.0 can use.
var toCurrent = shapeEdit{"Directory.Packages.props", shapeCentralVersion, `Include="A" Version="2.0.0"`}

// updateShape is a workspace whose App.csproj uses package A at 1.x, and
// what guget update A --all writes there: the edits, and the plan's rows
// as "operation path [property] [shared]" when they are checked. flag is one
// more the update needs.
type updateShape struct {
	name  string
	files map[string]string
	edits []shapeEdit
	rows  []string
	flag  string
	// set are the properties TestUpdateShapesMatchDotnet gives MSBuild, for
	// a shape whose version MSBuild reads only with them.
	set map[string]string
}

// updateShapes are the shapes that used to need MSBuild evaluation.
// TestUpdateShapesMatchDotnet holds each one to MSBuild.
var updateShapes = []updateShape{
	// Conditions static evaluation cannot decide: guget edits every
	// declaration restore may read, whichever way they go.
	{name: "central management switched off under a condition",
		files: shapeCentralFiles(`<PropertyGroup Condition="'$(Configuration)' == 'Release'"><ManagePackageVersionsCentrally>false</ManagePackageVersionsCentrally></PropertyGroup>` + shapeCentralReference),
		edits: []shapeEdit{toCurrent}},
	{name: "central management under a decided condition",
		files: shapeCentralFiles(`<PropertyGroup><ManagePackageVersionsCentrally Condition="true">true</ManagePackageVersionsCentrally></PropertyGroup>` + shapeCentralReference),
		edits: []shapeEdit{toCurrent}},
	{name: "central management switched in Directory.Build.props",
		files: map[string]string{"Directory.Packages.props": shapeCentral, "App.csproj": shapeProject(shapeCentralReference),
			"Directory.Build.props": `<Project><PropertyGroup Condition="'$(IsTestProject)' == 'true'"><ManagePackageVersionsCentrally>false</ManagePackageVersionsCentrally></PropertyGroup></Project>`},
		edits: []shapeEdit{toCurrent}},
	{name: "global references switched off under a condition",
		files: shapeCentralFiles(`<PropertyGroup Condition="'$(Configuration)' == 'Release'"><RestoreEnableGlobalPackageReference>false</RestoreEnableGlobalPackageReference></PropertyGroup>` + shapeCentralReference),
		edits: []shapeEdit{toCurrent}},
	{name: "overrides switched off under a condition",
		files: shapeCentralFiles(`<PropertyGroup Condition="'$(Configuration)' == 'Release'"><CentralPackageVersionOverrideEnabled>false</CentralPackageVersionOverrideEnabled></PropertyGroup><ItemGroup><PackageReference Include="A" VersionOverride="1.0.0"/></ItemGroup>`),
		edits: []shapeEdit{{"App.csproj", `VersionOverride="1.0.0"`, `VersionOverride="2.0.0"`}}},
	{name: "overrides switched by a property",
		files: shapeCentralFiles(`<PropertyGroup><CentralPackageVersionOverrideEnabled>$(AllowOverrides)</CentralPackageVersionOverrideEnabled></PropertyGroup><ItemGroup><PackageReference Include="A" VersionOverride="1.0.0"/></ItemGroup>`),
		edits: []shapeEdit{{"App.csproj", `VersionOverride="1.0.0"`, `VersionOverride="2.0.0"`}}},
	{name: "version from a property defined under a condition",
		files: map[string]string{"App.csproj": shapeProject(`<PropertyGroup Condition="'$(Configuration)' == 'Release'"><V>1.0.0</V></PropertyGroup><ItemGroup><PackageReference Include="A" Version="$(V)"/></ItemGroup>`)},
		edits: []shapeEdit{{"App.csproj", `<V>1.0.0</V>`, `<V>2.0.0</V>`}},
		rows:  []string{"update property App.csproj V"}},
	{name: "version from an imported property under a condition on an environment property",
		files: map[string]string{"App.csproj": shapeProject(`<ItemGroup><PackageReference Include="A" Version="$(V)"/></ItemGroup>`),
			"Directory.Build.props": `<Project><PropertyGroup><V Condition="'$(GUGET_TEST_UNSET)' == 'true'">1.0.0</V><V Condition="false">1.5.0</V></PropertyGroup></Project>`},
		edits: []shapeEdit{{"Directory.Build.props", `>1.0.0</V>`, `>2.0.0</V>`}},
		rows:  []string{"update property Directory.Build.props V"},
		set:   map[string]string{"GUGET_TEST_UNSET": "true"}},
	{name: "central version from a property defined under a condition",
		files: map[string]string{"App.csproj": shapeProject(shapeCentralReference),
			"Directory.Packages.props": `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally><V Condition="'$(Configuration)' == 'Release'">1.0.0</V></PropertyGroup><ItemGroup><PackageVersion Include="A" Version="$(V)"/></ItemGroup></Project>`},
		edits: []shapeEdit{{"Directory.Packages.props", `>1.0.0</V>`, `>2.0.0</V>`}},
		rows:  []string{"update property Directory.Packages.props V"}},
	{name: "reference under a condition on a conditional property",
		files: map[string]string{"App.csproj": shapeProject(`<PropertyGroup Condition="'$(Configuration)' == 'Release'"><UseA>true</UseA></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0" Condition="'$(UseA)' == 'true'"/></ItemGroup>`)},
		edits: []shapeEdit{{"App.csproj", `Version="1.0.0"`, `Version="2.0.0"`}}},
	{name: "conditional item group",
		files: map[string]string{"App.csproj": shapeProject(`<ItemGroup Condition="'$(Configuration)' == 'Release'"><PackageReference Include="A" Version="1.0.0"/></ItemGroup>`)},
		edits: []shapeEdit{{"App.csproj", `Version="1.0.0"`, `Version="2.0.0"`}}},
	{name: "conditional item group naming a package by property",
		files: map[string]string{"App.csproj": shapeProject(shapeReference + `<ItemGroup Condition="'$(Configuration)' == 'Release'"><PackageReference Include="$(ExtraPackage)" Version="9.0.0"/></ItemGroup>`)},
		edits: []shapeEdit{{"App.csproj", `Include="A" Version="1.0.0"`, `Include="A" Version="2.0.0"`}}},
	{name: "conditional duplicate of the reference",
		files: map[string]string{"App.csproj": shapeProject(shapeReference + `<ItemGroup Condition="'$(Configuration)' == 'Release'"><PackageReference Include="a" Version="1.2.0"/></ItemGroup>`)},
		edits: []shapeEdit{{"App.csproj", `Include="A" Version="1.0.0"`, `Include="A" Version="2.0.0"`}, {"App.csproj", `Include="a" Version="1.2.0"`, `Include="a" Version="2.0.0"`}}},
	{name: "conditional metadata of the reference",
		files: map[string]string{"App.csproj": shapeProject(`<ItemGroup><PackageReference Include="A" Version="1.0.0"><PrivateAssets Condition="'$(Configuration)' == 'Release'">all</PrivateAssets></PackageReference></ItemGroup>`)},
		edits: []shapeEdit{{"App.csproj", `Version="1.0.0"`, `Version="2.0.0"`}}},
	{name: "conditional central reference",
		files: shapeCentralFiles(`<ItemGroup Condition="'$(Configuration)' == 'Debug'"><PackageReference Include="A"><PrivateAssets>all</PrivateAssets></PackageReference></ItemGroup>`),
		edits: []shapeEdit{toCurrent}},
	{name: "conditional central reference attribute",
		files: shapeCentralFiles(`<ItemGroup><PackageReference Include="A" PrivateAssets="all" Condition="'$(Configuration)' == 'Debug'"/></ItemGroup>`),
		edits: []shapeEdit{toCurrent}},
	{name: "item group under a decided condition",
		files: map[string]string{"App.csproj": shapeProject(`<ItemGroup Condition="'$(MSBuildProjectName)' == 'App'"><PackageReference Include="A" Version="1.0.0"/></ItemGroup>`)},
		edits: []shapeEdit{{"App.csproj", `Version="1.0.0"`, `Version="2.0.0"`}}},
	{name: "Choose under an undecided condition",
		files: map[string]string{"App.csproj": shapeProject(shapeReference + `<Choose><When Condition="'$(Configuration)' == 'Release'"><ItemGroup><PackageReference Update="A" Version="1.2.0"/></ItemGroup></When><Otherwise><ItemGroup><PackageReference Update="A" Version="1.1.0"/></ItemGroup></Otherwise></Choose>`)},
		edits: []shapeEdit{{"App.csproj", `Include="A" Version="1.0.0"`, `Include="A" Version="2.0.0"`}, {"App.csproj", `Version="1.2.0"`, `Version="2.0.0"`}, {"App.csproj", `Version="1.1.0"`, `Version="2.0.0"`}}},
	{name: "Choose under a decided condition",
		files: map[string]string{"App.csproj": shapeProject(shapeReference + `<Choose><When Condition="true"><ItemGroup><PackageReference Update="A" Version="1.2.0"/></ItemGroup></When></Choose>`)},
		edits: []shapeEdit{{"App.csproj", `Update="A" Version="1.2.0"`, `Update="A" Version="2.0.0"`}}},
	{name: "central Choose",
		files: map[string]string{"App.csproj": shapeProject(shapeCentralReference),
			"Directory.Packages.props": strings.Replace(shapeCentral, `</Project>`, `<Choose><When Condition="true"><ItemGroup><PackageVersion Update="A" Version="1.2.0"/></ItemGroup></When></Choose></Project>`, 1)},
		edits: []shapeEdit{{"Directory.Packages.props", `Update="A" Version="1.2.0"`, `Update="A" Version="2.0.0"`}}},

	// Imports.
	{name: "conditional import of an unrelated file",
		files: map[string]string{"App.csproj": shapeProject(shapeReference + `<Import Project="Shared.props" Condition="'$(Configuration)' == 'Release'"/>`),
			"Shared.props": `<Project><PropertyGroup><Unrelated>true</Unrelated></PropertyGroup></Project>`},
		edits: []shapeEdit{{"App.csproj", `Version="1.0.0"`, `Version="2.0.0"`}}},
	{name: "conditional import that sets the version",
		files: map[string]string{"App.csproj": shapeProject(shapeReference + `<Import Project="Shared.props" Condition="'$(Configuration)' == 'Release'"/>`),
			"Shared.props": `<Project><ItemGroup><PackageReference Update="A" Version="1.5.0"/></ItemGroup></Project>`},
		edits: []shapeEdit{{"App.csproj", `Version="1.0.0"`, `Version="2.0.0"`}, {"Shared.props", `Version="1.5.0"`, `Version="2.0.0"`}},
		rows:  []string{"update version App.csproj", "update version Shared.props"}},
	{name: "import under a false condition",
		files: map[string]string{"App.csproj": shapeProject(shapeReference + `<Import Project="Shared.props" Condition="false"/>`),
			"Shared.props": `<Project>` + shapeReference + `</Project>`},
		edits: []shapeEdit{{"App.csproj", `Version="1.0.0"`, `Version="2.0.0"`}}},
	{name: "declared again in an import",
		files: map[string]string{"App.csproj": shapeProject(shapeReference + `<Import Project="Shared.props"/>`),
			"Shared.props": `<Project>` + shapeReference + `</Project>`},
		edits: []shapeEdit{{"App.csproj", `Version="1.0.0"`, `Version="2.0.0"`}, {"Shared.props", `Version="1.0.0"`, `Version="2.0.0"`}}},
	{name: "import static evaluation cannot find",
		files: map[string]string{"App.csproj": shapeProject(shapeReference + `<Import Project="$(Unknown)/Shared.props"/>`)},
		edits: []shapeEdit{{"App.csproj", `Version="1.0.0"`, `Version="2.0.0"`}}},
	{name: "import from an undefined property",
		files: map[string]string{"App.csproj": shapeProject(shapeReference + `<Import Project="$(Unknown)Shared.props" Condition="Exists('$(Unknown)Shared.props')"/>`)},
		edits: []shapeEdit{{"App.csproj", `Version="1.0.0"`, `Version="2.0.0"`}}},
	{name: "restore output moved",
		files: map[string]string{"App.csproj": shapeProject(`<PropertyGroup><BaseIntermediateOutputPath>custom-obj/</BaseIntermediateOutputPath></PropertyGroup>` + shapeReference)},
		edits: []shapeEdit{{"App.csproj", `Version="1.0.0"`, `Version="2.0.0"`}}},
	{name: "Update in Directory.Build.targets",
		files: map[string]string{"App.csproj": shapeProject(shapeReference),
			"Directory.Build.targets": `<Project><ItemGroup><PackageReference Update="A" Version="1.2.0"/></ItemGroup></Project>`},
		edits: []shapeEdit{{"Directory.Build.targets", `Version="1.2.0"`, `Version="2.0.0"`}}},
	{name: "custom Directory.Build.targets path",
		files: map[string]string{"App.csproj": shapeProject(`<PropertyGroup><DirectoryBuildTargetsPath>Custom.targets</DirectoryBuildTargetsPath></PropertyGroup>` + shapeReference)},
		edits: []shapeEdit{{"App.csproj", `Version="1.0.0"`, `Version="2.0.0"`}}},
	{name: "imported Update in another case",
		files: map[string]string{"App.csproj": shapeProject(shapeReference + `<Import Project="Shared.props"/>`),
			"Shared.props": `<Project><ItemGroup><PACKAGEREFERENCE Update="A" Version="1.2.0"/></ItemGroup></Project>`},
		edits: []shapeEdit{{"Shared.props", `Version="1.2.0"`, `Version="2.0.0"`}}},
	// Resgrid: the restore folder depends on the operating system, and
	// Directory.Build.targets pins a package for one framework.
	{name: "restore folder per operating system",
		files: map[string]string{"App.csproj": shapeProject(`<ItemGroup><PackageReference Include="B" Version="1.0.0"/></ItemGroup>`),
			"Directory.Build.props":   `<Project><PropertyGroup><HostOS>unix</HostOS><HostOS Condition="$([MSBuild]::IsOSPlatform('Windows'))">windows</HostOS><BaseIntermediateOutputPath>obj/$(HostOS)/</BaseIntermediateOutputPath></PropertyGroup></Project>`,
			"Directory.Build.targets": `<Project><ItemGroup Condition="'$(TargetFramework)' == 'net8.0'"><PackageReference Include="A" Version="1.0.0"/></ItemGroup></Project>`},
		edits: []shapeEdit{{"Directory.Build.targets", `Version="1.0.0"`, `Version="2.0.0"`}}},

	// SDKs static evaluation cannot read.
	{name: "Aspire SDK",
		files: map[string]string{"App.csproj": `<Project Sdk="Aspire.AppHost.Sdk/9.1.0"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>` + shapeReference + `</Project>`},
		edits: []shapeEdit{{"App.csproj", `Version="1.0.0"`, `Version="2.0.0"`}}},
	{name: "custom SDK from global.json",
		files: map[string]string{"App.csproj": `<Project Sdk="Microsoft.NET.Sdk.Web"><Sdk Name="Contoso.Build.Sdk"/><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>` + shapeReference + `</Project>`,
			"global.json": `{"msbuild-sdks":{"Contoso.Build.Sdk":"1.8.0"}}`},
		edits: []shapeEdit{{"App.csproj", `Version="1.0.0"`, `Version="2.0.0"`}}},

	// Several declarations: each is updated.
	{name: "duplicate reference",
		files: map[string]string{"App.csproj": shapeProject(shapeReference + shapeReference)},
		edits: []shapeEdit{{"App.csproj", `Version="1.0.0"`, `Version="2.0.0"`}}},
	{name: "Update of the reference",
		files: map[string]string{"App.csproj": shapeProject(shapeReference + `<ItemGroup><PackageReference Update="A" Version="1.2.0"/></ItemGroup>`)},
		edits: []shapeEdit{{"App.csproj", `Version="1.2.0"`, `Version="2.0.0"`}}},
	{name: "Update in another case",
		files: map[string]string{"App.csproj": shapeProject(shapeReference + `<ItemGroup><packageReference Update="A" Version="1.2.0"/></ItemGroup>`)},
		edits: []shapeEdit{{"App.csproj", `Version="1.2.0"`, `Version="2.0.0"`}}},
	{name: "Version and VersionOverride without central management",
		files: map[string]string{"App.csproj": shapeProject(`<ItemGroup><PackageReference Include="A" VersionOverride="1.0.0" Version="1.0.0"/></ItemGroup>`)},
		edits: []shapeEdit{{"App.csproj", `"1.0.0"`, `"2.0.0"`}}},
	{name: "version attribute in another case",
		files: map[string]string{"App.csproj": shapeProject(`<ItemGroup><PackageReference Include="A" version="1.0.0"/></ItemGroup>`)},
		edits: []shapeEdit{{"App.csproj", `version="1.0.0"`, `version="2.0.0"`}}},
	{name: "version element in another case",
		files: map[string]string{"App.csproj": shapeProject(`<ItemGroup><PackageReference Include="A"><VERSION>1.0.0</VERSION></PackageReference></ItemGroup>`)},
		edits: []shapeEdit{{"App.csproj", `<VERSION>1.0.0</VERSION>`, `<VERSION>2.0.0</VERSION>`}}},
	{name: "duplicate central versions",
		files: map[string]string{"App.csproj": shapeProject(shapeCentralReference),
			"Directory.Packages.props": strings.Replace(shapeCentral, `</Project>`, `<ItemGroup><PackageVersion Include="A" Version="1.2.0"/></ItemGroup></Project>`, 1)},
		edits: []shapeEdit{toCurrent, {"Directory.Packages.props", `Version="1.2.0"`, `Version="2.0.0"`}}},
	{name: "central version under a false condition",
		files: map[string]string{"App.csproj": shapeProject(shapeCentralReference),
			"Directory.Packages.props": strings.Replace(shapeCentral, `</Project>`, `<ItemGroup Condition="false"><PackageVersion Include="A" Version="3.0.0"/></ItemGroup></Project>`, 1)},
		edits: []shapeEdit{toCurrent}},
	{name: "central version for another framework",
		files: map[string]string{"App.csproj": shapeProject(shapeCentralReference),
			"Directory.Packages.props": strings.Replace(shapeCentral, `</Project>`, `<ItemGroup Condition="'$(TargetFramework)' == 'net9.0'"><PackageVersion Include="A" Version="9.0.0"/></ItemGroup></Project>`, 1)},
		edits: []shapeEdit{toCurrent}},
	{name: "reference in Directory.Packages.props",
		files: map[string]string{"App.csproj": shapeProject(shapeCentralReference),
			"Directory.Packages.props": strings.Replace(shapeCentral, `</Project>`, shapeCentralReference+`</Project>`, 1)},
		edits: []shapeEdit{toCurrent}},
	// Conditional declarations per framework: each framework's own
	// target, the newest version it can use.
	{name: "declarations per framework",
		files: map[string]string{"App.csproj": `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFrameworks>net8.0;net9.0</TargetFrameworks></PropertyGroup><ItemGroup Condition="'$(TargetFramework)' == 'net8.0'"><PackageReference Include="A" Version="1.0.0"/></ItemGroup><ItemGroup Condition="'$(TargetFramework)' == 'net9.0'"><PackageReference Include="A" Version="1.5.0"/></ItemGroup></Project>`},
		edits: []shapeEdit{{"App.csproj", `Version="1.0.0"`, `Version="2.0.0"`}, {"App.csproj", `Version="1.5.0"`, `Version="3.0.0"`}}},
	{name: "property defined per framework",
		files: map[string]string{"App.csproj": `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFrameworks>net8.0;net9.0</TargetFrameworks></PropertyGroup><ItemGroup><PackageReference Include="A" Version="$(AVersion)"/></ItemGroup></Project>`,
			"Directory.Build.props": shapePerFrameworkProps},
		edits: []shapeEdit{{"Directory.Build.props", `>1.0.0<`, `>2.0.0<`}, {"Directory.Build.props", `>1.5.0<`, `>3.0.0<`}}},

	// VersionOverride under central management.
	{name: "VersionOverride",
		files: shapeCentralFiles(`<ItemGroup><PackageReference Include="A" VersionOverride="1.0.0"/></ItemGroup>`),
		edits: []shapeEdit{{"App.csproj", `VersionOverride="1.0.0"`, `VersionOverride="2.0.0"`}}},
	{name: "VersionOverride element",
		files: shapeCentralFiles(`<ItemGroup><PackageReference Include="A"><VersionOverride>1.0.0</VersionOverride></PackageReference></ItemGroup>`),
		edits: []shapeEdit{{"App.csproj", `<VersionOverride>1.0.0</VersionOverride>`, `<VersionOverride>2.0.0</VersionOverride>`}}},
	{name: "VersionOverride in an import",
		files: map[string]string{"Directory.Packages.props": shapeCentral, "App.csproj": shapeProject(`<Import Project="Overrides.props"/>`),
			"Overrides.props": `<Project><ItemGroup><PackageReference Include="A" VersionOverride="1.0.0"/></ItemGroup></Project>`},
		edits: []shapeEdit{{"Overrides.props", `VersionOverride="1.0.0"`, `VersionOverride="2.0.0"`}}},
	{name: "VersionOverride as attribute and element",
		files: shapeCentralFiles(`<ItemGroup><PackageReference Include="A" VersionOverride="1.5.0"><VersionOverride>1.2.0</VersionOverride></PackageReference></ItemGroup>`),
		edits: []shapeEdit{{"App.csproj", `<VersionOverride>1.2.0</VersionOverride>`, `<VersionOverride>2.0.0</VersionOverride>`}}},
	{name: "VersionOverride replaced by an Update in another case",
		files: shapeCentralFiles(`<ItemGroup><PackageReference Include="A" VersionOverride="1.5.0"/></ItemGroup><ItemGroup><packageReference Update="A" VersionOverride="1.2.0"/></ItemGroup>`),
		edits: []shapeEdit{{"App.csproj", `VersionOverride="1.2.0"`, `VersionOverride="2.0.0"`}}},

	// Properties: the definition is edited, and the plan names the
	// packages that share it.
	{name: "version from a property", flag: "--include-needed",
		files: map[string]string{"App.csproj": shapeProject(`<PropertyGroup><V>1.0.0</V></PropertyGroup><ItemGroup><PackageReference Include="A" Version="$(V)"/><PackageReference Include="C" Version="$(V)"/><PackageReference Include="B" Version="$(V)"/></ItemGroup>`)},
		edits: []shapeEdit{{"App.csproj", `<V>1.0.0</V>`, `<V>2.0.0</V>`}},
		rows:  []string{"update property App.csproj V B, C", "update property App.csproj V A, C", "update property App.csproj V A, B"}},
	{name: "version from a property in Directory.Build.props",
		files: map[string]string{"App.csproj": shapeProject(`<ItemGroup><PackageReference Include="A" Version="$(AVersion)"/></ItemGroup>`),
			"Directory.Build.props": `<Project><PropertyGroup><AVersion>1.0.0</AVersion></PropertyGroup></Project>`},
		edits: []shapeEdit{{"Directory.Build.props", `<AVersion>1.0.0</AVersion>`, `<AVersion>2.0.0</AVersion>`}},
		rows:  []string{"update property Directory.Build.props AVersion"}},
	{name: "VersionOverride from a property",
		files: map[string]string{"App.csproj": shapeProject(`<PropertyGroup><V>1.0.0</V></PropertyGroup><ItemGroup><PackageReference Include="A" VersionOverride="$(V)"/></ItemGroup>`)},
		edits: []shapeEdit{{"App.csproj", `<V>1.0.0</V>`, `<V>2.0.0</V>`}}},
	{name: "central version from a property",
		files: map[string]string{"App.csproj": shapeProject(shapeCentralReference),
			"Directory.Packages.props": `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally><AVersion>1.0.0</AVersion></PropertyGroup><ItemGroup><PackageVersion Include="A" Version="$(AVersion)"/></ItemGroup></Project>`},
		edits: []shapeEdit{{"Directory.Packages.props", `<AVersion>1.0.0</AVersion>`, `<AVersion>2.0.0</AVersion>`}}},
}

func TestUpdateWithoutDotnetEditsWhereTheVersionIsWritten(t *testing.T) {
	for _, test := range updateShapes {
		t.Run(test.name, func(t *testing.T) {
			root, before := writeShapeWorkspace(t, test.files)
			flags := []string{"--format", "json"}
			if test.flag != "" {
				flags = append(flags, test.flag)
			}
			code, stdout, stderr := runShapeUpdate(t, root, flags...)
			if code != ExitSuccess {
				t.Fatalf("code=%d stderr=%s", code, stderr)
			}
			want := maps.Clone(before)
			for _, e := range test.edits {
				if !strings.Contains(want[e.file], e.old) {
					t.Fatalf("fixture: %s has no %s", e.file, e.old)
				}
				want[e.file] = strings.ReplaceAll(want[e.file], e.old, e.new)
			}
			for name, content := range want {
				if got := readFile(t, filepath.Join(root, filepath.FromSlash(name))); got != content {
					t.Errorf("%s:\n got %s\nwant %s", name, got, content)
				}
			}
			if test.rows != nil {
				var document struct {
					Changes []struct {
						Operation  string `json:"operation"`
						Path       string `json:"path"`
						Property   string `json:"property"`
						SharedWith string `json:"sharedWith"`
					} `json:"changes"`
				}
				if err := json.Unmarshal([]byte(stdout), &document); err != nil {
					t.Fatalf("%v\n%s", err, stdout)
				}
				var rows []string
				for _, change := range document.Changes {
					rows = append(rows, strings.TrimSpace(strings.Join([]string{change.Operation, filepath.Base(change.Path), change.Property, change.SharedWith}, " ")))
				}
				if strings.Join(rows, "\n") != strings.Join(test.rows, "\n") {
					t.Errorf("rows:\n%s\nwant:\n%s", strings.Join(rows, "\n"), strings.Join(test.rows, "\n"))
				}
			}
		})
	}
}

// update --all finds each framework's own declaration outdated against
// its own frameworks, and gives it that framework's target: a property
// defined once per framework keeps its split.
func TestUpdateAllMovesEachFrameworksDefinition(t *testing.T) {
	root, _ := writeShapeWorkspace(t, map[string]string{
		"App.csproj":            `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFrameworks>net8.0;net9.0</TargetFrameworks></PropertyGroup><ItemGroup><PackageReference Include="A" Version="$(AVersion)"/></ItemGroup></Project>`,
		"Directory.Build.props": strings.Replace(shapePerFrameworkProps, `>1.5.0<`, `>3.0.0<`, 1),
	})
	calls := noDotnet(t)
	code, stdout, stderr := runCLIWith(t, &cliRuntime{refresh: hermeticRefresh()}, "list", "--outdated", "--project", root, "--format", "json")
	// Not restored: the list is partial.
	if code != ExitPartial || !strings.Contains(stdout, `"updateTarget": "2.0.0"`) {
		t.Fatalf("list: code=%d stdout=%s stderr=%s", code, stdout, stderr)
	}
	code, _, stderr = runCLIWith(t, &cliRuntime{refresh: hermeticRefresh()}, "update", "--all", "--project", root)
	if code != ExitSuccess {
		t.Fatalf("update: code=%d stderr=%s", code, stderr)
	}
	if ran := calls(); len(ran) != 0 {
		t.Fatalf("ran dotnet: %q", ran)
	}
	want := strings.Replace(shapePerFrameworkProps, `>1.5.0<`, `>3.0.0<`, 1)
	want = strings.Replace(want, `>1.0.0<`, `>2.0.0<`, 1)
	if got := readFile(t, filepath.Join(root, "Directory.Build.props")); got != want {
		t.Fatalf("Directory.Build.props:\n got %s\nwant %s", got, want)
	}
}

// Only a version no file writes is refused, with the reason, and nothing
// is written.
func TestUpdateWithoutDotnetRefusesAVersionNoFileWrites(t *testing.T) {
	for _, test := range []struct {
		name, body, reason string
	}{
		{"property function", `<PropertyGroup><V>$([System.String]::Copy('1.0.0'))</V></PropertyGroup><ItemGroup><PackageReference Include="A" Version="$(V)"/></ItemGroup>`,
			`the version of A in App.csproj is not written in any file guget can edit: "$([System.String]::Copy('1.0.0'))" in App.csproj is computed`},
		{"version built from a property", `<PropertyGroup><Major>1</Major></PropertyGroup><ItemGroup><PackageReference Include="A" Version="$(Major).0.0"/></ItemGroup>`,
			`"$(Major).0.0" in App.csproj is computed`},
		{"property no file defines", `<ItemGroup><PackageReference Include="A" Version="$(AVersion)"/></ItemGroup>`,
			`no project file defines $(AVersion)`},
		{"property that decides the build", `<ItemGroup><PackageReference Include="A" Version="$(TargetFramework)"/></ItemGroup>`,
			`$(TargetFramework) also decides how the project builds`},
		{"version metadata under a false condition", `<ItemGroup><PackageReference Include="A"><Version Condition="false">1.0.0</Version></PackageReference></ItemGroup>`,
			`no version is written for A in App.csproj or the files it imports`},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, before := writeShapeWorkspace(t, map[string]string{"App.csproj": shapeProject(test.body)})
			code, _, stderr := runShapeUpdate(t, root)
			if code != ExitRefused || !strings.Contains(stderr, test.reason) {
				t.Fatalf("code=%d stderr=%s", code, stderr)
			}
			for name, content := range before {
				if got := readFile(t, filepath.Join(root, filepath.FromSlash(name))); got != content {
					t.Errorf("%s changed:\n%s", name, got)
				}
			}
		})
	}
}

// A property with several definitions, where Guget cannot tell which applies,
// has no one value to show or replace, in the project's row and in
// that of the shared file that uses it.
func TestAPropertyWithSeveralConditionalDefinitionsIsReadOnly(t *testing.T) {
	const definitions = `<V Condition="'$(Configuration)' == 'Release'">1.0.0</V><V Condition="'$(Configuration)' == 'Debug'">1.5.0</V>`
	const beside = `<V>1.5.0</V><V Condition="'$(Configuration)' == 'Release'">1.0.0</V>`
	for name, files := range map[string]map[string]string{
		"Directory.Build.props": {"App.csproj": shapeProject(`<ItemGroup><PackageReference Include="A" Version="$(V)"/></ItemGroup>`),
			"Directory.Build.props": `<Project><PropertyGroup>` + beside + `</PropertyGroup></Project>`},
		"App.csproj": {"App.csproj": shapeProject(`<PropertyGroup>` + definitions + `</PropertyGroup><ItemGroup><PackageReference Include="A" Version="$(V)"/></ItemGroup>`)},
		"Directory.Packages.props": {"App.csproj": shapeProject(shapeCentralReference),
			"Directory.Packages.props": `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally>` + definitions + `</PropertyGroup><ItemGroup><PackageVersion Include="A" Version="$(V)"/></ItemGroup></Project>`},
	} {
		for _, flags := range [][]string{nil, {"--version", "2.0.0"}} {
			root, before := writeShapeWorkspace(t, files)
			code, _, stderr := runShapeUpdate(t, root, flags...)
			if want := "A is read-only here: $(V) has 2 definitions in " + name + ", and guget cannot tell which applies"; code != ExitRefused || !strings.Contains(stderr, want) {
				t.Errorf("%s %q: exit %d, want %q in %s", name, flags, code, want, stderr)
			}
			for file, content := range before {
				if got := readFile(t, filepath.Join(root, file)); got != content {
					t.Errorf("%s %q: %s changed:\n%s", name, flags, file, got)
				}
			}
		}
	}
}

// The row of a package whose version a conditional property holds shows the
// property's value, and u and --version write it there.
func TestUpdatesAPropertyDefinedUnderACondition(t *testing.T) {
	files := map[string]string{"App.csproj": shapeProject(`<PropertyGroup Condition="'$(Configuration)' == 'Release'"><V>1.0.0</V></PropertyGroup><ItemGroup><PackageReference Include="A" Version="$(V)"/></ItemGroup>`)}
	m, _, root := newActionTestAppFiles(t, files, actionTestPackages())
	m.selectProjectByKey("")
	m.rebuildPackageRows()
	m.selectPackageByName("A")
	row, ok := m.selectedPackageRow()
	if !ok {
		t.Fatal("no row for A")
	}
	text, tag := requestedText(&row.eco.Row)
	if text != "1.0.0" || tag != "prop" || row.eco.Update != "2.0.0" {
		t.Errorf("row shows %q %q, update %q", text, tag, row.eco.Update)
	}
	if notes := row.eco.Dep.Notes; !slices.ContainsFunc(notes, func(n ecosystem.Note) bool { return n.Label == "Condition" }) {
		t.Errorf("notes %+v name no condition", notes)
	}
	executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"})))
	if got := readFile(t, filepath.Join(root, "App.csproj")); got != strings.Replace(files["App.csproj"], "<V>1.0.0", "<V>2.0.0", 1) {
		t.Errorf("wrote %s, status %q", got, m.ctx.StatusLine)
	}
	root, _ = writeShapeWorkspace(t, files)
	code, _, stderr := runShapeUpdate(t, root, "--version", "3.0.0")
	if got := readFile(t, filepath.Join(root, "App.csproj")); code != ExitSuccess || got != strings.Replace(files["App.csproj"], "<V>1.0.0", "<V>3.0.0", 1) {
		t.Errorf("--version: exit %d, wrote %s: %s", code, got, stderr)
	}
}

// writeShapeWorkspace writes files under a new workspace whose only source
// is a local feed with actionTestPackages: A has 2.0.0 for net8.0 and
// 3.0.0 for net9.0. It returns the root and the files as written.
func writeShapeWorkspace(t *testing.T, files map[string]string) (string, map[string]string) {
	t.Helper()
	isolateNuGetUser(t)
	feed := newGoldenFeed(t, actionTestPackages(), false)
	root := t.TempDir()
	for name, content := range files {
		mustWriteFile(t, filepath.Join(root, filepath.FromSlash(name)), content)
	}
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+feed.indexURL()+`"/></packageSources></configuration>`)
	return root, maps.Clone(files)
}

// runShapeUpdate runs guget update A --all over root with a dotnet on PATH
// that fails every command, and fails the test if anything ran it.
func runShapeUpdate(t *testing.T, root string, args ...string) (ExitCode, string, string) {
	t.Helper()
	calls := noDotnet(t)
	code, stdout, stderr := runCLIWith(t, &cliRuntime{refresh: hermeticRefresh()}, append([]string{"update", "A", "--all", "--project", root}, args...)...)
	if ran := calls(); len(ran) != 0 {
		t.Fatalf("update ran dotnet: %q", ran)
	}
	return code, stdout, stderr
}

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

// updateWithoutSDK presses key with a dotnet on PATH that fails every
// command, waits for the write and the reload after it, and fails the test
// if anything ran dotnet.
func updateWithoutSDK(t *testing.T, m *App, messages <-chan ui.Event, key rune, asks ...string) {
	t.Helper()
	calls := noDotnet(t)
	cmd := afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: key, Text: string(key)})))
	if len(asks) > 0 {
		var asked []string
		for _, pin := range m.confirmUpdate.pins {
			asked = append(asked, strings.TrimSpace(pin.needed+" "+pin.to+" "+pin.project))
		}
		if !slices.Equal(asked, asks) {
			t.Fatalf("asked about %q, want %q; status %s", asked, asks, m.ctx.StatusLine)
		}
		cmd = m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y', Text: "y"}))
	}
	if cmd == nil {
		t.Fatalf("update did not start: %s", m.ctx.StatusLine)
	}
	executeActionCmd(t, m, cmd)
	if m.ctx.StatusIsErr {
		t.Fatalf("update failed: %s", m.ctx.StatusLine)
	}
	finishActionReload(t, m, messages)
	if ran := calls(); len(ran) != 0 {
		t.Fatalf("the update ran dotnet: %q", ran)
	}
}

// restoredPackageImports are the obj/ files restore generates for the
// project file named project, by path relative to its directory.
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
