package main

import (
	"path/filepath"
	"testing"
)

// TestFirstLoadReadsEachServiceIndexOnce checks that the first load
// downloads a NuGet source's service index once: the metadata endpoints and
// the audit's VulnerabilityInfo lookup share it.
func TestFirstLoadReadsEachServiceIndexOnce(t *testing.T) {
	isolateNuGetUser(t)
	feed := newGoldenFeed(t, actionTestPackages(), false)
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "App.csproj"), `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0"/><PackageReference Include="B" Version="1.0.0"/></ItemGroup></Project>`)
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+feed.indexURL()+`"/></packageSources></configuration>`)
	loadTestApp(t, root, BuiltFlags{SortBy: "status:asc", NoUpdateCheck: true})
	if got := feed.indexReads.Load(); got != 1 {
		t.Errorf("service index read %d times on the first load, want 1", got)
	}
}
