package main

import (
	"encoding/json"
	"path/filepath"
	"slices"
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

// changes has a row for each framework's version an update writes, and says
// which framework it is for. A package with one version for all has no
// framework in its row.
func TestUpdateListsEachFrameworksVersion(t *testing.T) {
	perFramework := func(version8, version9 string) string {
		return `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFrameworks>net8.0;net9.0</TargetFrameworks></PropertyGroup>` +
			`<ItemGroup Condition="'$(TargetFramework)' == 'net8.0'"><PackageReference Include="A" Version="` + version8 + `"/></ItemGroup>` +
			`<ItemGroup Condition="'$(TargetFramework)' == 'net9.0'"><PackageReference Include="A" Version="` + version9 + `"/></ItemGroup></Project>`
	}
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"both move", map[string]string{"App/App.csproj": perFramework("1.0.0", "1.0.0")},
			[]string{"update version A 2.0.0 net8.0", "update version A 3.0.0 net9.0"}},
		{"one is up to date", map[string]string{"App/App.csproj": perFramework("2.0.0", "1.0.0")},
			[]string{"update version A 3.0.0 net9.0", "unchanged A 2.0.0 net8.0"}},
		{"a property for each", map[string]string{"Directory.Build.props": shapePerFrameworkProps,
			"App/App.csproj": `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFrameworks>net8.0;net9.0</TargetFrameworks></PropertyGroup><ItemGroup><PackageReference Include="A" Version="$(AVersion)"/></ItemGroup></Project>`},
			[]string{"update property A 2.0.0 net8.0", "update property A 3.0.0 net9.0"}},
		{"one version for all", map[string]string{"App/App.csproj": netProject("A", "1.0.0")},
			[]string{"update version A 2.0.0"}},
	} {
		for _, args := range [][]string{{"update", "A"}, {"update", "A", "--dry-run"}, {"update"}} {
			t.Run(tc.name+"/"+strings.Join(args, " "), func(t *testing.T) {
				root := linkedCLIRoot(t, tc.files, actionTestPackages())
				code, stdout, stderr := runHermetic(t, append(args, "--project", root, "--format", "json")...)
				var doc struct{ Changes []map[string]string }
				if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
					t.Fatal(err)
				}
				var got []string
				for _, row := range doc.Changes {
					got = append(got, strings.TrimSpace(row["operation"]+" "+row["package"]+" "+row["version"]+" "+row["targetFramework"]))
				}
				slices.Sort(got)
				slices.Sort(tc.want)
				if code != ExitSuccess || !slices.Equal(got, tc.want) {
					t.Errorf("exit %d, rows %q, want %q\n%s", code, got, tc.want, stderr)
				}
			})
		}
	}
}
