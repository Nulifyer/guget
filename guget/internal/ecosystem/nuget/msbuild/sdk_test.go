package msbuild

import (
	"path/filepath"
	"reflect"
	"testing"
)

// packagesEnv is an environment whose NuGet global packages folder is
// packages, and nothing else.
func packagesEnv(packages string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		if name == "NUGET_PACKAGES" {
			return packages, true
		}
		return "", false
	}
}

func evaluateWith(t *testing.T, project string, env func(string) (string, bool)) *Evaluation {
	t.Helper()
	result, err := Evaluate(project, Options{LookupEnv: env})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Errors) > 0 {
		t.Fatalf("errors: %v", result.Errors)
	}
	return result
}

// An SDK that comes as a NuGet package, like MSTest.Sdk, is read from the
// global packages folder at the version global.json names: its props come
// before the project, its targets after, and the packages they declare are
// the SDK's. Its own switches default to empty, and a switch the project
// sets is seen.
func TestPackageSDKDeclaresPackages(t *testing.T) {
	root := writeTree(t, map[string]string{
		"repo/global.json":             `{"sdk":{"version":"10.0.100"},"msbuild-sdks":{"Test.Sdk":"1.2.0"}}`,
		"repo/Directory.Build.props":   `<Project><ItemGroup><PackageReference Include="FromProps" Version="1.0.0"/></ItemGroup></Project>`,
		"repo/Directory.Build.targets": `<Project><ItemGroup><PackageReference Include="FromTargets" Version="1.0.0"/></ItemGroup></Project>`,
		"repo/App/App.csproj": `<Project Sdk="Test.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework><EnableExtra>true</EnableExtra></PropertyGroup>
<ItemGroup><PackageReference Include="Own" Version="2.0.0"/></ItemGroup></Project>`,
		"packages/test.sdk/1.2.0/Sdk/Sdk.props": `<Project>
  <PropertyGroup><_ImportsNETSdk Condition="'$(UsingMicrosoftNETSdk)' != 'true'">true</_ImportsNETSdk></PropertyGroup>
  <Import Project="Sdk.props" Sdk="Microsoft.NET.Sdk" Condition="'$(_ImportsNETSdk)' == 'true'"/>
  <PropertyGroup><TestVersion Condition="'$(TestVersion)' == ''">3.1.0</TestVersion></PropertyGroup>
</Project>`,
		"packages/test.sdk/1.2.0/Sdk/Sdk.targets": `<Project>
  <ItemGroup><PackageReference Include="Test.Framework" Version="$(TestVersion)"/></ItemGroup>
  <ItemGroup Condition="'$(EnableExtra)' == 'true'"><PackageReference Include="Test.Extra" Version="1.0.0"/></ItemGroup>
  <ItemGroup Condition="'$(EnableOther)' == 'true'"><PackageReference Include="Test.Other" Version="1.0.0"/></ItemGroup>
  <ItemGroup Condition="$(TargetFramework.StartsWith('net8')) And '$([MSBuild]::GetTargetFrameworkIdentifier($(TargetFramework)))' == '.NETCoreApp'">
    <PackageReference Include="Test.Net8" Version="1.0.0"/>
  </ItemGroup>
  <Import Project="Sdk.targets" Sdk="Microsoft.NET.Sdk" Condition="'$(_ImportsNETSdk)' == 'true'"/>
</Project>`,
	})
	result := evaluateWith(t, path(root, "repo/App/App.csproj"), packagesEnv(path(root, "packages")))
	if len(result.SDKs) != 1 || result.SDKs[0].Name != "Test.Sdk" || result.SDKs[0].Version != "1.2.0" {
		t.Fatalf("SDKs = %+v", result.SDKs)
	}
	for _, id := range []string{"Test.Framework", "Test.Extra", "Test.Net8"} {
		pkg := reference(t, result, id)
		if pkg.SDK != "Test.Sdk" || pkg.Conditional {
			t.Errorf("%s: SDK %q, conditional %v", id, pkg.SDK, pkg.Conditional)
		}
	}
	if got := reference(t, result, "Test.Framework"); got.Version != "3.1.0" || len(got.Sites) != 1 || got.Sites[0].File != path(root, "packages/test.sdk/1.2.0/Sdk/Sdk.props") {
		t.Fatalf("Test.Framework = %+v", got)
	}
	if hasReference(result, "Test.Other") {
		t.Fatal("a switch nobody set is empty in the SDK's files")
	}
	for _, id := range []string{"Own", "FromProps", "FromTargets"} {
		if pkg := reference(t, result, id); pkg.SDK != "" {
			t.Errorf("%s is the project's, not the SDK's", id)
		}
	}
}

// A project with the .NET SDK names a package SDK with an Sdk element; the
// .NET SDK's Web flavor makes it an executable, which the package SDK's
// targets read.
func TestSDKElementSeesTheWebSDKOutputType(t *testing.T) {
	root := writeTree(t, map[string]string{
		"global.json":                            `{"msbuild-sdks":{"Extra.Sdk":"0.5.0"}}`,
		"Web/Web.csproj":                         `<Project Sdk="Microsoft.NET.Sdk.Web"><Sdk Name="Extra.Sdk"/><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`,
		"Lib/Lib.csproj":                         `<Project Sdk="Microsoft.NET.Sdk"><Sdk Name="Extra.Sdk"/><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`,
		"packages/extra.sdk/0.5.0/Sdk/Sdk.props": `<Project/>`,
		"packages/extra.sdk/0.5.0/Sdk/Sdk.targets": `<Project>
  <PropertyGroup><Telemetry Condition="'$(Telemetry)' == '' and '$(OutputType)' == 'Exe'">true</Telemetry></PropertyGroup>
  <ItemGroup Condition="'$(Telemetry)' == 'true'"><PackageReference Include="Telemetry" Version="1.0.0"/></ItemGroup>
</Project>`,
	})
	env := packagesEnv(path(root, "packages"))
	if web := evaluateWith(t, path(root, "Web/Web.csproj"), env); !hasReference(web, "Telemetry") {
		t.Fatalf("the web project is an executable: %+v", web.References)
	}
	if lib := evaluateWith(t, path(root, "Lib/Lib.csproj"), env); hasReference(lib, "Telemetry") {
		t.Fatalf("a library is not: %+v", lib.References)
	}
}

// Before the first restore the SDK package is not in the packages folder:
// the project's own files are still read, and the gap says to restore.
func TestMissingPackageSDKIsAGap(t *testing.T) {
	root := writeTree(t, map[string]string{
		"global.json":           `{"msbuild-sdks":{"Test.Sdk":"1.2.0"}}`,
		"Directory.Build.props": `<Project><ItemGroup><PackageReference Include="FromProps" Version="1.0.0"/></ItemGroup></Project>`,
		"App/App.csproj":        `<Project Sdk="Test.Sdk"><ItemGroup><PackageReference Include="Own" Version="2.0.0"/></ItemGroup></Project>`,
	})
	result := evaluateWith(t, path(root, "App/App.csproj"), packagesEnv(path(root, "packages")))
	if !hasReference(result, "Own") || !hasReference(result, "FromProps") {
		t.Fatalf("references = %+v", result.References)
	}
	if len(result.SDKs) != 0 || len(result.Gaps) == 0 {
		t.Fatalf("SDKs %+v, gaps %v", result.SDKs, result.Gaps)
	}
	if _, recorded := result.Inputs[path(root, "packages/test.sdk/1.2.0/Sdk/Sdk.props")]; !recorded {
		t.Fatal("the missing SDK file is an input: restoring it changes the result")
	}
}

// An old-style project names its framework with TargetFrameworkVersion and
// TargetFrameworkIdentifier; TargetFramework is empty there.
func TestLegacyTargetFrameworkVersion(t *testing.T) {
	for _, test := range []struct {
		properties string
		want       []string
	}{
		{`<TargetFrameworkVersion>v4.6.1</TargetFrameworkVersion><TargetFrameworkProfile></TargetFrameworkProfile>`, []string{"net461"}},
		{`<TargetFrameworkVersion>v4.0</TargetFrameworkVersion><TargetFrameworkProfile>Client</TargetFrameworkProfile>`, []string{"net40"}},
		{`<TargetFrameworkIdentifier>.NETStandard</TargetFrameworkIdentifier><TargetFrameworkVersion>v2.0</TargetFrameworkVersion>`, []string{"netstandard2.0"}},
		{`<TargetFrameworkIdentifier>.NETPortable</TargetFrameworkIdentifier><TargetFrameworkVersion>v4.5</TargetFrameworkVersion><TargetFrameworkProfile>Profile7</TargetFrameworkProfile>`, []string{".NETPortable,Version=v4.5,Profile=Profile7"}},
		{`<TargetFrameworkVersion Condition="'$(Unknown)' == 'x'">v4.8</TargetFrameworkVersion>`, nil},
	} {
		root := writeTree(t, map[string]string{
			"Directory.Build.targets": `<Project><ItemGroup Condition="'$(TargetFramework)' == 'net9.0'"><PackageReference Include="Pin" Version="1.0.0"/></ItemGroup></Project>`,
			"Old.csproj": `<Project ToolsVersion="12.0" xmlns="http://schemas.microsoft.com/developer/msbuild/2003"><PropertyGroup>` + test.properties + `</PropertyGroup>
<ItemGroup><PackageReference Include="A" Version="1.0.0"/></ItemGroup>
<Import Project="$(MSBuildToolsPath)\Microsoft.CSharp.targets"/></Project>`,
		})
		result := evaluate(t, root, "Old.csproj")
		if got := result.TargetFrameworks(); !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: frameworks %v, want %v", test.properties, got, test.want)
		}
		if hasReference(result, "Pin") {
			t.Errorf("%s: TargetFramework is empty in an old-style project", test.properties)
		}
	}
}

func TestStringMethodsAndFrameworkFunctions(t *testing.T) {
	root := writeTree(t, map[string]string{
		"Directory.Build.props": `<Project><PropertyGroup>
  <IsTestProject Condition="$(MSBuildProjectName.EndsWith('.Tests'))">true</IsTestProject>
  <Upper>$(MSBuildProjectName.ToUpper())</Upper>
</PropertyGroup></Project>`,
		"App.Tests/App.Tests.csproj": `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFrameworks>net48;net8.0-windows</TargetFrameworks></PropertyGroup>
<ItemGroup Condition="'$(IsTestProject)' == 'true'"><PackageReference Include="Test" Version="1.0.0"/></ItemGroup>
<ItemGroup Condition="'$([MSBuild]::GetTargetFrameworkIdentifier($(TargetFramework)))' == '.NETFramework'"><PackageReference Include="Desktop" Version="1.0.0"/></ItemGroup>
<ItemGroup Condition="'$([MSBuild]::GetTargetPlatformIdentifier($(TargetFramework)))' == 'windows' And '$([MSBuild]::GetTargetFrameworkVersion($(TargetFramework)))' == '8.0'"><PackageReference Include="Windows" Version="1.0.0"/></ItemGroup>
</Project>`,
	})
	project := path(root, "App.Tests/App.Tests.csproj")
	net48, err := Evaluate(project, Options{LookupEnv: noEnv, GlobalProperties: map[string]string{"TargetFramework": "net48"}})
	if err != nil {
		t.Fatal(err)
	}
	windows, err := Evaluate(project, Options{LookupEnv: noEnv, GlobalProperties: map[string]string{"TargetFramework": "net8.0-windows"}})
	if err != nil {
		t.Fatal(err)
	}
	if !hasReference(net48, "Test") || !hasReference(net48, "Desktop") || hasReference(net48, "Windows") {
		t.Fatalf("net48: %+v", net48.References)
	}
	if !hasReference(windows, "Windows") || hasReference(windows, "Desktop") {
		t.Fatalf("net8.0-windows: %+v", windows.References)
	}
	if text, known, _ := net48.Property("Upper"); !known || text != "APP.TESTS" {
		t.Fatalf("Upper = %q (%v)", text, known)
	}
}

// The .NET SDK references NETStandard.Library itself for .NET Standard
// before 2.1; the reference is implicit.
func TestImplicitNETStandardLibrary(t *testing.T) {
	for _, test := range []struct {
		framework, extra, want string
	}{
		{"netstandard2.0", "", "2.0.3"},
		{"netstandard1.6", "", "1.6.1"},
		{"netstandard2.0", "<NETStandardImplicitPackageVersion>2.0.1</NETStandardImplicitPackageVersion>", "2.0.1"},
		{"netstandard2.1", "", ""},
		{"net8.0", "", ""},
		{"netstandard2.0", "<DisableImplicitFrameworkReferences>true</DisableImplicitFrameworkReferences>", ""},
	} {
		root := writeTree(t, map[string]string{
			"Lib.csproj": `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>` + test.framework + `</TargetFramework>` + test.extra + `</PropertyGroup></Project>`,
		})
		result := evaluate(t, root, "Lib.csproj")
		if test.want == "" {
			if hasReference(result, "NETStandard.Library") {
				t.Errorf("%s %s: unexpected implicit reference", test.framework, test.extra)
			}
			continue
		}
		pkg := reference(t, result, "NETStandard.Library")
		if !pkg.Implicit || pkg.Version != test.want {
			t.Errorf("%s %s: %+v", test.framework, test.extra, pkg)
		}
	}
}

func TestSDKOwnsOnlyItsFolder(t *testing.T) {
	sdk := SDK{Name: "A", Version: "1.0.0", Dir: filepath.Join("/packages", "a", "1.0.0")}
	for path, want := range map[string]bool{
		filepath.Join("/packages", "a", "1.0.0", "Sdk", "Sdk.targets"):      true,
		filepath.Join("/packages", "a", "1.0.0-beta", "Sdk", "Sdk.targets"): false,
		filepath.Join("/repo", "Directory.Build.props"):                     false,
	} {
		if got := sdk.Owns(path); got != want {
			t.Errorf("Owns(%s) = %v", path, got)
		}
	}
}

// Without NUGET_PACKAGES, an SDK package is found in the
// globalPackagesFolder that a NuGet.Config above the project sets, taken
// against that file's folder, as NuGet's SDK resolver finds it.
func TestPackageSDKFromConfiguredGlobalPackagesFolder(t *testing.T) {
	root := writeTree(t, map[string]string{
		"repo/NuGet.Config":                   `<configuration><config><add key="globalPackagesFolder" value="../pkgs"/></config></configuration>`,
		"repo/global.json":                    `{"msbuild-sdks":{"Test.Sdk":"1.2.0"}}`,
		"repo/App/App.csproj":                 `<Project Sdk="Test.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`,
		"pkgs/test.sdk/1.2.0/Sdk/Sdk.props":   `<Project/>`,
		"pkgs/test.sdk/1.2.0/Sdk/Sdk.targets": `<Project><ItemGroup><PackageReference Include="Test.Framework" Version="3.1.0"/></ItemGroup></Project>`,
	})
	noEnv := func(string) (string, bool) { return "", false }
	result := evaluateWith(t, path(root, "repo/App/App.csproj"), noEnv)
	if len(result.SDKs) != 1 || result.SDKs[0].Dir != path(root, "pkgs/test.sdk/1.2.0") {
		t.Fatalf("SDKs %+v, want Test.Sdk from pkgs", result.SDKs)
	}
}
