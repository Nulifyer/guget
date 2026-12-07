package main

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
)

// A condition on a property that has no say in who owns a package's version,
// such as Nullable or IsTestProject, leaves the literal edit as certain as it
// was without the condition: static evaluation already treats an undecided
// property as unknown wherever a package declaration, import or switch uses
// it. The same holds for a condition on items of other packages or other
// item types, which static evaluation marks conditional item by item. Most
// real repositories have such conditions, so the TUI must edit their
// packages without starting dotnet.
func TestQuickUpdateAllowsConditionsOnUnrelatedPropertiesAndItems(t *testing.T) {
	const reference = `<ItemGroup><PackageReference Include="A" Version="1.0.0"/></ItemGroup>`
	for _, test := range []struct {
		name, body, props, targets string
	}{
		{name: "conditional group in the project",
			body: `<PropertyGroup Condition="'$(Configuration)' == 'Release'"><Optimize>true</Optimize></PropertyGroup>` + reference},
		{name: "conditional property in the project",
			body: `<PropertyGroup><Nullable Condition="'$(Nullable)' == ''">enable</Nullable></PropertyGroup>` + reference},
		{name: "conditional properties in Directory.Build.props", body: reference,
			props: `<Project>
  <PropertyGroup><IsTestProject Condition="$(MSBuildProjectName.EndsWith('Tests'))">true</IsTestProject></PropertyGroup>
  <PropertyGroup Condition="'$(IsTestProject)' != 'true'"><TreatWarningsAsErrors>true</TreatWarningsAsErrors></PropertyGroup>
  <PropertyGroup Condition="'$(TargetFramework)' == 'net8.0'"><LangVersion>latest</LangVersion></PropertyGroup>
</Project>`},
		{name: "conditional property in Directory.Build.targets", body: reference,
			targets: `<Project><PropertyGroup Condition="'$(OutputType)' == 'Exe'"><SelfContained>false</SelfContained></PropertyGroup></Project>`},
		{name: "conditional analyzers in Directory.Build.props", body: reference,
			props: `<Project>
  <ItemGroup Condition="'$(Configuration)' == 'Debug'">
    <PackageReference Include="StyleCop.Analyzers" Version="1.1.118"><PrivateAssets>all</PrivateAssets></PackageReference>
    <PackageReference Include="StyleCop.Analyzers" Version="1.1.118"/>
  </ItemGroup>
  <ItemGroup Condition="'$(MSBuildProjectName)' != 'Analyzers'">
    <ProjectReference Include="$(MSBuildThisFileDirectory)src/Analyzers/Analyzers.csproj" OutputItemType="Analyzer"/>
  </ItemGroup>
</Project>`},
		{name: "conditional items of other types and packages",
			body: reference + `<ItemGroup><Compile Remove="Generated/**" Condition="'$(SkipGenerated)' == 'true'"/>
  <PackageReference Include="B" Version="1.0.0" Condition="'$(TargetFramework)' == 'net48'"/>
  <PackageReference Include="C" Version="1.0.0"><PrivateAssets Condition="'$(IsTestProject)' == 'true'">all</PrivateAssets></PackageReference>
</ItemGroup>`},
		{name: "conditional property used by another package's version",
			body: `<PropertyGroup Condition="'$(Configuration)' == 'Debug'"><BVersion>2.0.0</BVersion></PropertyGroup>` + reference +
				`<ItemGroup><PackageReference Include="B" Version="$(BVersion)"/></ItemGroup>`},
	} {
		t.Run(test.name, func(t *testing.T) {
			files := map[string]string{
				"App.csproj": `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>` + test.body + `</Project>`,
			}
			if test.props != "" {
				files["Directory.Build.props"] = test.props
			}
			if test.targets != "" {
				files["Directory.Build.targets"] = test.targets
			}
			maps.Copy(files, restoredPackageImports("App.csproj"))
			m, messages, root := newActionTestAppFiles(t, files, actionTestPackages())
			path := filepath.Join(root, "App.csproj")
			project, err := msbuild.ParseCsproj(path)
			if err != nil {
				t.Fatal(err)
			}
			if !nuget.CanEditLiteralDeclaration(project, "A") {
				t.Fatalf("a condition on an unrelated property forced MSBuild evaluation; gaps %v", project.StaticGaps)
			}
			before := readFile(t, path)
			selectProjectFile(t, m, path)
			m.selectPackageByName("A")
			updateWithoutSDK(t, m, messages, 'u')
			want := strings.Replace(before, `Include="A" Version="1.0.0"`, `Include="A" Version="2.0.0"`, 1)
			if after := readFile(t, path); after != want {
				t.Fatalf("unexpected source edit:\n%s", after)
			}
		})
	}
}

// Conditions that can decide which file owns a package's version, or which
// declaration is active, still need MSBuild evaluation.
func TestLiteralUpdateEvaluatesConditionsThatDecideOwnership(t *testing.T) {
	const reference = `<ItemGroup><PackageReference Include="A" Version="1.0.0"/></ItemGroup>`
	const centralReference = `<ItemGroup><PackageReference Include="A"/></ItemGroup>`
	const central = `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup><PackageVersion Include="A" Version="1.0.0"/></ItemGroup></Project>`
	for _, test := range []struct {
		name, body, props, packages string
	}{
		// Properties read by name to find the central file, the implicit
		// imports, or the version rules. A condition static evaluation
		// decides is still not trusted for them.
		{name: "conditional central management in the project", packages: central,
			body: `<PropertyGroup Condition="'$(Configuration)' == 'Release'"><ManagePackageVersionsCentrally>false</ManagePackageVersionsCentrally></PropertyGroup>` + centralReference},
		{name: "decided condition on central management", packages: central,
			body: `<PropertyGroup><ManagePackageVersionsCentrally Condition="true">true</ManagePackageVersionsCentrally></PropertyGroup>` + centralReference},
		{name: "conditional central management in Directory.Build.props", packages: central, body: centralReference,
			props: `<Project><PropertyGroup Condition="'$(IsTestProject)' == 'true'"><ManagePackageVersionsCentrally>false</ManagePackageVersionsCentrally></PropertyGroup></Project>`},
		{name: "conditional override switch", packages: central,
			body: `<PropertyGroup Condition="'$(Configuration)' == 'Release'"><CentralPackageVersionOverrideEnabled>false</CentralPackageVersionOverrideEnabled></PropertyGroup><ItemGroup><PackageReference Include="A" VersionOverride="1.0.0"/></ItemGroup>`},
		{name: "override switch from a property", packages: central,
			body: `<PropertyGroup><CentralPackageVersionOverrideEnabled>$(AllowOverrides)</CentralPackageVersionOverrideEnabled></PropertyGroup><ItemGroup><PackageReference Include="A" VersionOverride="1.0.0"/></ItemGroup>`},
		{name: "conditional global reference switch", packages: central,
			body: `<PropertyGroup Condition="'$(Configuration)' == 'Release'"><RestoreEnableGlobalPackageReference>false</RestoreEnableGlobalPackageReference></PropertyGroup>` + centralReference},
		{name: "conditional Directory.Build.targets name",
			body: reference, props: `<Project><PropertyGroup Condition="'$(Configuration)' == 'Release'"><_DirectoryBuildTargetsFile>Release.targets</_DirectoryBuildTargetsFile></PropertyGroup></Project>`},
		{name: "Directory.Build.targets name from a property",
			body: reference, props: `<Project><PropertyGroup><_DirectoryBuildTargetsFile>$(BuildFlavor).targets</_DirectoryBuildTargetsFile></PropertyGroup></Project>`},
		// A conditional property the declaration uses.
		{name: "conditional property used in the version",
			body: `<PropertyGroup Condition="'$(Configuration)' == 'Release'"><V>1.0.0</V></PropertyGroup><ItemGroup><PackageReference Include="A" Version="$(V)"/></ItemGroup>`},
		{name: "conditional property used in the item condition",
			body: `<PropertyGroup Condition="'$(Configuration)' == 'Release'"><UseA>true</UseA></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0" Condition="'$(UseA)' == 'true'"/></ItemGroup>`},
		// Conditions on anything but a property.
		{name: "conditional item group",
			body: `<ItemGroup Condition="'$(Configuration)' == 'Release'"><PackageReference Include="A" Version="1.0.0"/></ItemGroup>`},
		{name: "conditional item group with a property name",
			body: reference + `<ItemGroup Condition="'$(Configuration)' == 'Release'"><PackageReference Include="$(ExtraPackage)" Version="9.0.0"/></ItemGroup>`},
		{name: "conditional duplicate of the package",
			body: reference + `<ItemGroup Condition="'$(Configuration)' == 'Release'"><PackageReference Include="a" Version="9.0.0"/></ItemGroup>`},
		{name: "conditional central version of the package", packages: `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup><PackageVersion Include="A" Version="1.0.0"/></ItemGroup><ItemGroup Condition="'$(TargetFramework)' == 'net9.0'"><PackageVersion Include="A" Version="9.0.0"/></ItemGroup></Project>`,
			body: centralReference},
		{name: "conditional metadata of the package",
			body: `<ItemGroup><PackageReference Include="A" Version="1.0.0"><PrivateAssets Condition="'$(Configuration)' == 'Release'">all</PrivateAssets></PackageReference></ItemGroup>`},
		// MSBuild evaluation treats a conditional reference as read-only
		// even when its version is central, so the direct path does too.
		{name: "conditional central reference", packages: central,
			body: `<ItemGroup Condition="'$(Configuration)' == 'Debug'"><PackageReference Include="A"><PrivateAssets>all</PrivateAssets></PackageReference></ItemGroup>`},
		{name: "conditional central reference attribute", packages: central,
			body: `<ItemGroup><PackageReference Include="A" PrivateAssets="all" Condition="'$(Configuration)' == 'Debug'"/></ItemGroup>`},
		{name: "decided item group condition",
			body: `<ItemGroup Condition="'$(MSBuildProjectName)' == 'App'"><PackageReference Include="A" Version="1.0.0"/></ItemGroup>`},
		{name: "conditional import", body: reference + `<Import Project="Shared.props" Condition="'$(Configuration)' == 'Release'"/>`,
			props: `<Project><PropertyGroup><Unrelated>true</Unrelated></PropertyGroup></Project>`},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "App.csproj")
			before := `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>` + test.body + `</Project>`
			mustWriteFile(t, path, before)
			if test.props != "" {
				name := "Directory.Build.props"
				if strings.Contains(test.body, "Shared.props") {
					name = "Shared.props"
				}
				mustWriteFile(t, filepath.Join(root, name), test.props)
			}
			if test.packages != "" {
				mustWriteFile(t, filepath.Join(root, "Directory.Packages.props"), test.packages)
			}
			mustWriteFile(t, filepath.Join(root, "Release.targets"), `<Project><ItemGroup><PackageReference Update="A" Version="9.0.0"/></ItemGroup></Project>`)
			project, err := msbuild.ParseCsproj(path)
			if err != nil {
				t.Fatal(err)
			}
			if nuget.CanEditLiteralDeclaration(project, "A") {
				t.Fatal("a condition that can decide ownership bypassed evaluation")
			}
			t.Setenv("PATH", t.TempDir())
			_, _, _, err = nuget.PlanPackageMutation("update", "A", "2.0.0", []nuget.MutationTarget{{Project: project}}, nuget.MutationOptions{StaticOwnership: true})
			if err == nil || !strings.Contains(err.Error(), "requires MSBuild evaluation") {
				t.Fatalf("did not retain evaluation: %v", err)
			}
			if after, _ := os.ReadFile(path); string(after) != before {
				t.Fatal("refused update changed source")
			}
		})
	}
}
