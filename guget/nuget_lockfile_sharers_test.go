package main

import (
	"path/filepath"
	"testing"

	"github.com/nulifyer/guget/internal/ui"
)

// u on one project of a Directory.Packages.props that two projects share
// writes both projects' lock files: the version moves for both.
func TestNuGetCentralUpdateWritesEverySharersLockJSON(t *testing.T) {
	isolateNuGetUser(t)
	t.Setenv("NUGET_PACKAGES", t.TempDir())
	feed := newLockFeed(t)
	root := t.TempDir()
	for _, name := range []string{"App", "Other"} {
		mustWriteFile(t, filepath.Join(root, name, name+".csproj"), `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework><RestorePackagesWithLockFile>true</RestorePackagesWithLockFile></PropertyGroup><ItemGroup><PackageReference Include="Acme.A"/></ItemGroup></Project>`)
		mustWriteFile(t, filepath.Join(root, name, "packages.lock.json"), feed.lock(2, "[1.0.0, )", "1.0.0", "Direct"))
	}
	mustWriteFile(t, filepath.Join(root, "Directory.Packages.props"), `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup><PackageVersion Include="Acme.A" Version="1.0.0"/></ItemGroup></Project>`)
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+feed.URL+`/v3/index.json" allowInsecureConnections="true"/></packageSources></configuration>`)
	m := loadTestApp(t, root, BuiltFlags{SortBy: "status:asc", NoUpdateCheck: true})
	messages := make(chan ui.Event, 30)
	m.SetSender(func(msg ui.Event) { messages <- msg })
	selectProjectFile(t, m, filepath.Join(root, "App", "App.csproj"))
	m.selectPackageByName("Acme.A")
	updateWithoutSDK(t, m, messages, 'u', "Acme.A 1.5.0 Other.csproj")
	want := feed.lock(2, "[1.5.0, )", "1.5.0", "Direct")
	for _, name := range []string{"App", "Other"} {
		if got := readFile(t, filepath.Join(root, name, "packages.lock.json")); got != want {
			t.Errorf("%s/packages.lock.json:\n%s\nstatus: %s", name, got, m.ctx.StatusLine)
		}
	}
}
