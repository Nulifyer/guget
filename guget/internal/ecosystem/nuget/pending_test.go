package nuget

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// The definitions of one package for different target frameworks, planned
// one on top of another, come out as UpdateVersions writes them together.
func TestUpdateVersionWithMatchesUpdateVersions(t *testing.T) {
	const twoGroups = `<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup><TargetFrameworks>net48;net8.0</TargetFrameworks></PropertyGroup>
  <ItemGroup Condition="'$(TargetFramework)' == 'net48'"><PackageReference Include="Db" Version="1.0.0" /></ItemGroup>
  <ItemGroup Condition="'$(TargetFramework)' == 'net8.0'"><PackageReference Include="Db" Version="[2.0.0]" /></ItemGroup>
</Project>
`
	// The definitions sit in an imported file, one through a property.
	const imported = `<Project>
  <PropertyGroup><OldDb>1.0.0</OldDb></PropertyGroup>
  <ItemGroup>
    <PackageReference Include="Db" Version="$(OldDb)" Condition="'$(TargetFramework)' == 'net48'" />
    <PackageReference Include="Db" Version="1.0.0" Condition="'$(TargetFramework)' == 'net8.0'" />
  </ItemGroup>
</Project>
`
	const user = `<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup><TargetFrameworks>net48;net8.0</TargetFrameworks></PropertyGroup>
  <Import Project="Shared.targets" />
</Project>
`
	for _, tc := range []struct {
		name  string
		files map[string]string
	}{
		{"in the project", map[string]string{"App.csproj": twoGroups}},
		{"in an imported file", map[string]string{"App.csproj": user, "Shared.targets": imported}},
	} {
		for _, versions := range [][]string{{"3.0.0", "8.0.0"}, {"3.0.0", "3.0.0"}} {
			t.Run(tc.name+" to "+strings.Join(versions, " and "), func(t *testing.T) {
				dir := t.TempDir()
				for name, content := range tc.files {
					if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				a := New(Options{})
				path := filepath.Join(dir, "App.csproj")
				projects, warnings := a.Load(dir, []string{path})
				if len(warnings) > 0 {
					t.Fatal(warnings)
				}
				var project ecosystem.Project
				for _, p := range projects {
					if p.Manifest == path {
						project = p
					}
				}
				var deps []int
				for i, d := range project.Dependencies {
					if d.Name == "Db" && d.Condition != "" {
						deps = append(deps, i)
					}
				}
				if len(deps) != 2 {
					t.Fatalf("dependencies %+v, want two definitions of Db", project.Dependencies)
				}
				ctx := context.Background()
				writes := func(u ecosystem.Update, err error) map[string]string {
					t.Helper()
					if err != nil {
						t.Fatal(err)
					}
					out := map[string]string{}
					for _, c := range u.Changes {
						if !c.ReadOnly {
							out[c.Path] = string(c.After)
							if want := tc.files[filepath.Base(c.Path)]; string(c.Before) != want {
								t.Errorf("%s planned from:\n%s", c.Path, c.Before)
							}
						}
					}
					return out
				}
				joint, err := a.UpdateVersions(ctx, project, deps, versions)
				want := writes(joint, err)
				for _, order := range [][2]int{{0, 1}, {1, 0}} {
					first, err := a.UpdateVersion(ctx, project, deps[order[0]], versions[order[0]])
					if err != nil {
						t.Fatal(err)
					}
					second, err := a.UpdateVersionWith(ctx, first.Changes, project, deps[order[1]], versions[order[1]])
					got := writes(second, err)
					if len(got) != 1 || len(want) != 1 {
						t.Fatalf("%d files, UpdateVersions writes %d; want one", len(got), len(want))
					}
					for file, after := range want {
						if got[file] != after {
							t.Errorf("order %v:\n%s\nUpdateVersions:\n%s", order, got[file], after)
						}
					}
					// The guards still hold beside the change that replaces the first.
					if _, err := edit.NewPlan(second.Changes...); err != nil {
						t.Errorf("order %v: %v", order, err)
					}
				}
			})
		}
	}
}

// A pending edit that moves a version somewhere else is not guessed at.
func TestUpdateVersionWithRefusesAMovedVersion(t *testing.T) {
	const disk = `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>
<ItemGroup><PackageReference Include="Db" Version="1.0.0" /></ItemGroup></Project>`
	path := filepath.Join(t.TempDir(), "App.csproj")
	if err := os.WriteFile(path, []byte(disk), 0o644); err != nil {
		t.Fatal(err)
	}
	a := New(Options{})
	projects, _ := a.Load(filepath.Dir(path), []string{path})
	for name, after := range map[string]string{
		"removed":  strings.Replace(disk, `<PackageReference Include="Db" Version="1.0.0" />`, "", 1),
		"property": strings.NewReplacer(`Version="1.0.0"`, `Version="$(Db)"`, "</PropertyGroup>", "<Db>1.0.0</Db></PropertyGroup>").Replace(disk),
	} {
		change, err := edit.NewChange(path, []byte(disk), []byte(after))
		if err != nil {
			t.Fatal(err)
		}
		if u, err := a.UpdateVersionWith(context.Background(), []edit.Change{change}, projects[0], 0, "2.0.0"); err == nil {
			t.Errorf("%s: planned %d changes, want a refusal", name, len(u.Changes))
		}
	}
}
