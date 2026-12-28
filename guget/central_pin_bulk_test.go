package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// update without PACKAGE moves a central version no project references as
// the run settled it, next to a package of another ecosystem: with what it
// needs, without asking, or not at all when that stays. The dry run plans
// the same.
func TestCLIUpdateAllMovesACentralPinAsSettled(t *testing.T) {
	versions := func(id string, list ...string) goldenFeedPackage {
		p := goldenFeedPackage{id: id}
		for _, v := range list {
			p.versions = append(p.versions, goldenFeedVersion{version: v, frameworks: []string{"net8.0"}})
		}
		return p
	}
	needing := func(p goldenFeedPackage, needs string) goldenFeedPackage {
		p.versions[len(p.versions)-1].deps = map[string]string{"Support": "[" + needs + ", )"}
		return p
	}
	feed := []goldenFeedPackage{
		versions("Design", "1.0.0", "2.0.0"),
		needing(versions("Relational", "1.0.0", "1.3.0"), "1.2.0"),
		versions("Support", "1.0.0", "1.2.0"),
	}
	for _, tc := range []struct {
		name, core        string
		replace           []string // what the run changes in Directory.Packages.props
		changes, warnings []string
	}{
		// Relational goes first: alone, it would ask to move Support too.
		{"with what it needs", "1.0.0",
			[]string{`"Relational" Version="1.0.0"`, `"Relational" Version="1.3.0"`, `"Support" Version="1.0.0"`, `"Support" Version="1.2.0"`},
			[]string{"Design 2.0.0", "Relational 1.3.0", "Support 1.2.0", "alpha 2.0.0"}, nil},
		{"held", "[1.0.0]", nil,
			[]string{"Design 2.0.0", "alpha 2.0.0"},
			[]string{"Update Support first", "1 outdated exact pin(s) left unchanged"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			props := `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally><CentralPackageTransitivePinningEnabled>true</CentralPackageTransitivePinningEnabled></PropertyGroup>
<ItemGroup><PackageVersion Include="Design" Version="1.0.0"/><PackageVersion Include="Relational" Version="1.0.0"/><PackageVersion Include="Support" Version="` + tc.core + `"/></ItemGroup></Project>`
			manifest := "{\n  \"name\": \"web\",\n  \"dependencies\": {\"alpha\": \"^1.0.0\"}\n}\n"
			root := linkedCLIRoot(t, map[string]string{
				"Directory.Packages.props": props,
				"App/App.csproj":           `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="Design"/></ItemGroup></Project>`,
				"web/package.json":         manifest,
			}, feed)
			serveTwoVersions(t, "alpha")

			wantProps := strings.NewReplacer(append([]string{`"Design" Version="1.0.0"`, `"Design" Version="2.0.0"`}, tc.replace...)...).Replace(props)
			var planned []string
			for _, dryRun := range []bool{true, false} {
				args := []string{"update", "--all", "--project", root, "--format", "json"}
				wantProps, wantManifest := wantProps, strings.Replace(manifest, "1.0.0", "2.0.0", 1)
				if dryRun {
					args, wantProps, wantManifest = append(args, "--dry-run"), props, manifest
				}
				code, stdout, stderr := runHermetic(t, args...)
				doc := decodePlan(t, stdout)
				if code != ExitSuccess || len(doc.AlsoUpdates) > 0 {
					t.Errorf("dry run %v: exit %d, asks about %v\n%s", dryRun, code, doc.AlsoUpdates, stderr)
				}
				var changes []string
				for _, row := range doc.Changes {
					if change := row.Package + " " + row.Version; !slices.Contains(changes, change) {
						changes = append(changes, change)
					}
				}
				slices.Sort(changes)
				if !slices.Equal(changes, tc.changes) {
					t.Errorf("dry run %v: changes %q, want %q", dryRun, changes, tc.changes)
				}
				warnings := strings.Join(doc.Warnings, "\n")
				if len(doc.Warnings) != len(tc.warnings)+1 || !strings.Contains(warnings, "needs a restore") {
					t.Errorf("dry run %v: more than the restore and %q:\n%s", dryRun, tc.warnings, warnings)
				}
				for _, want := range tc.warnings {
					if !strings.Contains(warnings, want) {
						t.Errorf("dry run %v: warnings lack %q:\n%s", dryRun, want, warnings)
					}
				}
				if dryRun {
					planned = doc.Warnings
				} else if !slices.Equal(doc.Warnings, planned) {
					t.Errorf("warnings %q, the dry run's %q", doc.Warnings, planned)
				}
				if got := readFile(t, filepath.Join(root, "Directory.Packages.props")); got != wantProps {
					t.Errorf("dry run %v: Directory.Packages.props:\n%s\nwant\n%s", dryRun, got, wantProps)
				}
				if got := readFile(t, filepath.Join(root, "web", "package.json")); got != wantManifest {
					t.Errorf("dry run %v: package.json:\n%s", dryRun, got)
				}
			}
		})
	}
}
