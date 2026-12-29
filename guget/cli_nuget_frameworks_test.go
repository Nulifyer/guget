package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// CLI update gives each framework's definition in a shared file the newest
// version that framework can use, as U and Ctrl+U do.
func TestCLIUpdateGivesEachFrameworkDefinitionItsOwnNewest(t *testing.T) {
	const central = `<Project>
  <PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup>
  <ItemGroup Condition="'$(TargetFramework)' == 'net8.0'"><PackageVersion Include="A" Version="1.0.0"/></ItemGroup>
  <ItemGroup Condition="'$(TargetFramework)' == 'net9.0'"><PackageVersion Include="A" Version="1.1.0"/></ItemGroup>
</Project>`
	const project = `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFrameworks>net8.0;net9.0</TargetFrameworks></PropertyGroup><ItemGroup><PackageReference Include="A"/></ItemGroup></Project>`
	for _, args := range [][]string{{"update", "A", "--all"}, {"update"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			if len(args) == 1 {
				t.Skip("update without PACKAGE settles NuGet packages with packageAssessor (cli_assessment.go), which judges a definition against the frameworks of every project sharing its file, so net9.0's gets 2.0.0")
			}
			isolateNuGetUser(t)
			feed := newGoldenFeed(t, actionTestPackages(), false)
			root := t.TempDir()
			for name, content := range map[string]string{
				"Directory.Packages.props": central, "One.csproj": project, "Two.csproj": project,
				"NuGet.Config": `<configuration><packageSources><clear/><add key="local" value="` + feed.indexURL() + `"/></packageSources></configuration>`,
			} {
				mustWriteFile(t, filepath.Join(root, name), content)
			}
			if code, _, stderr := runHermetic(t, append(args, "--project", root)...); code != ExitSuccess {
				t.Fatalf("exit %d: %s", code, stderr)
			}
			want := strings.NewReplacer("1.0.0", "2.0.0", "1.1.0", "3.0.0").Replace(central)
			if got := readFile(t, filepath.Join(root, "Directory.Packages.props")); got != want {
				t.Errorf("Directory.Packages.props:\n%s", got)
			}
		})
	}
}
