package main

import (
	"path/filepath"
	"testing"
)

// The NuGet golden fixture: one workspace and one fake feed that between them
// reach each state a NuGet row can be in. The TUI frames
// (tui_nuget_states_golden_test.go) and the CLI JSON documents
// (cli_nuget_golden_test.go) both use it.
//
//	src/Directory.Build.props   empty; a second add location for App and Web
//	src/App/App.csproj          net8.0, one package per row state
//	src/Web/Web.csproj          net8.0, Shared.Pkg at a newer version than
//	                            App's, a long dotted ID, a long prerelease
//	                            version, and a PackageDownload
//	central/Directory.Packages.props  CPM: PackageVersion Cpm.Pkg and a
//	                            GlobalPackageReference
//	central/Lib/Lib.csproj      net8.0, a centrally managed reference
func goldenNuGetPackages() []goldenFeedPackage {
	net8 := []string{"net8.0"}
	return []goldenFeedPackage{
		{id: "Vuln.Pkg", description: "Has an advisory on the version in use.", authors: "Golden", projectURL: "https://example.test/vuln", versions: []goldenFeedVersion{
			{version: "1.0.0", frameworks: net8, vulnerable: 3, notes: "First release."},
			{version: "1.1.0", frameworks: net8, notes: "Fixes the advisory."},
		}},
		{id: "Broken.Pkg", fail: "broken"},
		{id: "Missing.Pkg", fail: "missing"},
		{id: "Pending.Pkg", fail: "hang", description: "Answers late in the TUI frames.", authors: "Golden", versions: []goldenFeedVersion{
			{version: "1.0.0", frameworks: net8},
		}},
		{id: "Old.Pkg", description: "Deprecated in favour of New.Pkg.", authors: "Golden", versions: []goldenFeedVersion{
			{version: "1.0.0", frameworks: net8, deprecation: "Use New.Pkg instead.", alternate: "New.Pkg"},
		}},
		{id: "Fw.Pkg", description: "Its newest version supports net9.0 only.", authors: "Golden", versions: []goldenFeedVersion{
			{version: "1.0.0", frameworks: []string{"netstandard2.0"}},
			{version: "2.0.0", frameworks: []string{"net9.0"}},
		}},
		{id: "Pinned.Pkg", description: "Pinned to an exact version.", authors: "Golden", versions: []goldenFeedVersion{
			{version: "1.0.0", frameworks: net8},
			{version: "2.0.0", frameworks: net8},
		}},
		{id: "Alpha.Needs", description: "Its update needs Zeta.Base 2.0.0.", authors: "Golden", versions: []goldenFeedVersion{
			{version: "1.0.0", frameworks: net8, deps: map[string]string{"Zeta.Base": "[1.0.0, )"}},
			{version: "2.0.0", frameworks: net8, deps: map[string]string{"Zeta.Base": "[2.0.0, )"}},
		}},
		{id: "Zeta.Base", description: "A dependency of Alpha.Needs.", authors: "Golden", versions: []goldenFeedVersion{
			{version: "1.0.0", frameworks: net8},
			{version: "2.0.0", frameworks: net8},
		}},
		{id: "Shared.Pkg", description: "Used at different versions.", authors: "Golden", versions: []goldenFeedVersion{
			{version: "1.0.0", frameworks: net8},
			{version: "1.1.0", frameworks: net8},
			{version: "1.2.0", frameworks: net8},
			{version: "2.0.0-beta.1", frameworks: net8},
		}},
		{id: "Download.Tool", description: "Downloaded, not referenced.", authors: "Golden", versions: []goldenFeedVersion{
			{version: "1.0.0"},
			{version: "1.5.0"},
		}},
		{id: "Cpm.Pkg", description: "Versioned centrally.", authors: "Golden", versions: []goldenFeedVersion{
			{version: "1.0.0", frameworks: net8},
			{version: "1.2.0", frameworks: net8},
		}},
		{id: "Global.Analyzer", description: "Referenced by every project under central/.", authors: "Golden", versions: []goldenFeedVersion{
			{version: "1.0.0"},
			{version: "1.0.1"},
		}},
		{id: "Contoso.Extensions.DependencyInjection.Abstractions", description: "A long dotted ID, for truncation.", authors: "Golden", versions: []goldenFeedVersion{
			{version: "8.0.0", frameworks: net8},
			{version: "8.0.1", frameworks: net8},
		}},
		{id: "Long.Version", description: "Long prerelease versions, for the version columns.", authors: "Golden", versions: []goldenFeedVersion{
			{version: "10.0.0-preview.7.25380.108", frameworks: net8},
			{version: "10.0.0-rc.1.25451.107", frameworks: net8},
		}},
		{id: "Golden.Search", description: "Only found by search.", authors: "Golden", versions: []goldenFeedVersion{
			{version: "0.9.0", frameworks: net8},
			{version: "1.0.0", frameworks: net8},
			{version: "1.1.0", frameworks: []string{"net9.0"}},
		}},
	}
}

// writeGoldenNuGetWorkspace writes the fixture under root, with NuGet.Config
// naming only the feed at feedIndex. The user and machine NuGet
// configuration directories move to empty temporary ones, whichever TestMain
// runs (the integration build's does not move them).
func writeGoldenNuGetWorkspace(t *testing.T, root, feedIndex string) {
	t.Helper()
	nugetHome := t.TempDir()
	t.Setenv("DOTNET_CLI_HOME", nugetHome)
	t.Setenv("APPDATA", filepath.Join(nugetHome, ".nuget"))
	t.Setenv("NUGET_COMMON_APPLICATION_DATA", filepath.Join(nugetHome, "machine"))
	t.Setenv("ProgramFiles(x86)", filepath.Join(nugetHome, "machine"))
	files := map[string]string{
		"NuGet.Config": `<?xml version="1.0" encoding="utf-8"?>
<configuration>
  <packageSources>
    <clear />
    <add key="golden" value="` + feedIndex + `" />
  </packageSources>
</configuration>
`,
		"src/Directory.Build.props": `<Project>
</Project>
`,
		"src/App/App.csproj": `<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup>
    <TargetFramework>net8.0</TargetFramework>
  </PropertyGroup>
  <ItemGroup>
    <PackageReference Include="Alpha.Needs" Version="1.0.0" />
    <PackageReference Include="Broken.Pkg" Version="1.0.0" />
    <PackageReference Include="Fw.Pkg" Version="2.0.0" />
    <PackageReference Include="Missing.Pkg" Version="1.0.0" />
    <PackageReference Include="Old.Pkg" Version="1.0.0" />
    <PackageReference Include="Pending.Pkg" Version="1.0.0" />
    <PackageReference Include="Pinned.Pkg" Version="[1.0.0]" />
    <PackageReference Include="Shared.Pkg" Version="1.0.0" />
    <PackageReference Include="Vuln.Pkg" Version="1.0.0" />
    <PackageReference Include="Zeta.Base" Version="1.0.0" />
  </ItemGroup>
</Project>
`,
		"src/Web/Web.csproj": `<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup>
    <TargetFramework>net8.0</TargetFramework>
  </PropertyGroup>
  <ItemGroup>
    <PackageReference Include="Contoso.Extensions.DependencyInjection.Abstractions" Version="8.0.0" />
    <PackageReference Include="Long.Version" Version="10.0.0-preview.7.25380.108" />
    <PackageReference Include="Shared.Pkg" Version="1.1.0" />
    <PackageDownload Include="Download.Tool" Version="[1.0.0]" />
  </ItemGroup>
</Project>
`,
		"central/Directory.Packages.props": `<Project>
  <PropertyGroup>
    <ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally>
  </PropertyGroup>
  <ItemGroup>
    <PackageVersion Include="Cpm.Pkg" Version="1.0.0" />
    <GlobalPackageReference Include="Global.Analyzer" Version="1.0.0" />
  </ItemGroup>
</Project>
`,
		"central/Lib/Lib.csproj": `<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup>
    <TargetFramework>net8.0</TargetFramework>
  </PropertyGroup>
  <ItemGroup>
    <PackageReference Include="Cpm.Pkg" />
  </ItemGroup>
</Project>
`,
	}
	for _, name := range goldenSortedKeys(files) {
		mustWriteFile(t, filepath.Join(root, filepath.FromSlash(name)), files[name])
	}
}
