package nuget

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// A shared file's declaration must suit the projects and target frameworks
// that read it where it is written, and no others.
func TestSharersReadTheDeclarationWhereItIsWritten(t *testing.T) {
	const old, mid, new = `<PackageVersion Include="Db" Version="1.0.0" Condition="'$(TargetFramework)' == 'net48'" />`,
		`<PackageVersion Include="Db" Version="2.0.0" Condition="'$(TargetFramework)' != 'net48'" />`,
		`<PackageVersion Include="Db" Version="3.0.0" />`
	for _, tc := range []struct {
		name, entries string
		projects      []string // Pn.csproj's target frameworks
		want          []string // each listed declaration's sharers
	}{
		{"the same frameworks", old + mid, []string{"net48;net8.0", "net48;net8.0"}, []string{
			"P0 1.0.0: P0 net48, P1 net48", "P0 2.0.0: P0 net8.0, P1 net8.0",
			"P1 1.0.0: P1 net48, P0 net48", "P1 2.0.0: P1 net8.0, P0 net8.0",
			"Directory.Packages 1.0.0: P0 net48, P1 net48", "Directory.Packages 2.0.0: P0 net8.0, P1 net8.0",
		}},
		{"an entry two frameworks read", old + mid, []string{"net48;net8.0;net9.0", "net9.0", "net48"}, []string{
			"P0 1.0.0: P0 net48, P2 net48", "P0 2.0.0: P0 net8.0 net9.0, P1 net9.0",
			"P1 2.0.0: P1 net9.0, P0 net8.0 net9.0", "P2 1.0.0: P2 net48, P0 net48",
			"Directory.Packages 1.0.0: P0 net48, P2 net48", "Directory.Packages 2.0.0: P0 net8.0 net9.0, P1 net9.0",
		}},
		{"one entry for all", new, []string{"net48;net8.0", "net9.0"}, []string{
			"P0 3.0.0: P0 net48 net8.0, P1 net9.0", "P1 3.0.0: P1 net9.0, P0 net48 net8.0",
			"Directory.Packages 3.0.0: P0 net48 net8.0, P1 net9.0",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write := func(name, text string) string {
				path := filepath.Join(dir, name)
				if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
				return path
			}
			write("Directory.Packages.props", `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup>`+tc.entries+`</ItemGroup></Project>`)
			var files []string
			for i, frameworks := range tc.projects {
				files = append(files, write("P"+string(rune('0'+i))+".csproj", `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFrameworks>`+frameworks+`</TargetFrameworks></PropertyGroup><ItemGroup><PackageReference Include="Db" /></ItemGroup></Project>`))
			}
			a := New(Options{})
			projects, warnings := a.Load(dir, files)
			if len(warnings) > 0 {
				t.Fatal(warnings)
			}
			var got []string
			for _, project := range projects {
				for _, dep := range project.Dependencies {
					// The file lists its entries once for each version text.
					if text := sharerText(a, project, dep); !slices.Contains(got, text) {
						got = append(got, text)
					}
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
		})
	}
}

// sharerText is "P0 1.0.0: P0 net48, P1 net48".
func sharerText(a *Adapter, project ecosystem.Project, dep ecosystem.Dependency) string {
	stem := func(name string) string { return strings.TrimSuffix(name, filepath.Ext(name)) }
	var sharers []string
	for _, sharer := range sharersOf(a.workspace, a.parsed[project.Manifest], project, dep) {
		text := stem(sharer.FileName)
		for _, tf := range sortedFrameworks(sharer) {
			text += " " + tf.String()
		}
		sharers = append(sharers, text)
	}
	return stem(project.Name) + " " + dep.Spec + ": " + strings.Join(sharers, ", ")
}
