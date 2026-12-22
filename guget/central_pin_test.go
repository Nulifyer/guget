package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	ui "github.com/nulifyer/guget/internal/ui"
)

func centralPinFeed() []goldenFeedPackage {
	return []goldenFeedPackage{
		{id: "Design", versions: []goldenFeedVersion{
			{version: "1.0.0", frameworks: []string{"net8.0"}, deps: map[string]string{"Relational": "[1.0.0, )"}},
			{version: "2.0.0", frameworks: []string{"net8.0"}, deps: map[string]string{"Relational": "[2.0.0, )"}},
		}},
		{id: "Relational", versions: []goldenFeedVersion{
			{version: "1.0.0", frameworks: []string{"net8.0"}},
			{version: "2.0.0", frameworks: []string{"net8.0"}},
		}},
	}
}

// centralPinFiles is App, which references Design and gets Relational
// transitively, with both versions in Directory.Packages.props. With
// other, a second project references Relational itself.
func centralPinFiles(pinning string, other bool) map[string]string {
	project := func(id string) string {
		return `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="` + id + `"/></ItemGroup></Project>`
	}
	files := map[string]string{
		"Directory.Packages.props": `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally><CentralPackageTransitivePinningEnabled>` + pinning + `</CentralPackageTransitivePinningEnabled></PropertyGroup>
<ItemGroup><PackageVersion Include="Design" Version="1.0.0"/><PackageVersion Include="Relational" Version="1.0.0"/></ItemGroup></Project>`,
		"App/App.csproj": project("Design"),
	}
	if other {
		files["Data/Data.csproj"] = project("Relational")
	}
	return files
}

func centralVersionsIn(t *testing.T, root string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, "Directory.Packages.props"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, id := range []string{"Design", "Relational"} {
		_, after, _ := strings.Cut(string(data), `Include="`+id+`" Version="`)
		version, _, _ := strings.Cut(after, `"`)
		out = append(out, id+" "+version)
	}
	return strings.Join(out, ", ")
}

// With CentralPackageTransitivePinningEnabled, a PackageVersion also pins a
// package a project only gets transitively, and restore refuses a package
// that needs a newer one (NU1109). A bulk update leaves that package where
// it is and names the pin, unless the run moves the pin too; a package the
// user names moves, with a warning.
func TestUpdateMindsCentralTransitivePins(t *testing.T) {
	for _, tc := range []struct {
		name          string
		pinning       string
		other         bool
		args          []string
		want, warning string
	}{
		{"bulk", "true", false, []string{"--all"}, "Design 1.0.0, Relational 1.0.0", "Update Relational first: 1.0.0 -> >=2.0.0 (Directory.Packages.props)"},
		{"bulk moves the pin", "true", true, []string{"--all"}, "Design 2.0.0, Relational 2.0.0", ""},
		{"pinning off", "false", false, []string{"--all"}, "Design 2.0.0, Relational 1.0.0", ""},
		{"named", "true", false, []string{"Design", "--all", "--latest-stable"}, "Design 2.0.0, Relational 1.0.0", "Design 2.0.0 needs Relational >=2.0.0, and Directory.Packages.props has 1.0.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := linkedCLIRoot(t, centralPinFiles(tc.pinning, tc.other), centralPinFeed())
			// Opened through a symlink, as a macOS temp folder is.
			workspace := filepath.Join(t.TempDir(), "ws")
			if err := os.Symlink(root, workspace); err != nil {
				workspace = root
			}
			code, stdout, stderr := runHermetic(t, append(append([]string{"update"}, tc.args...), "--project", workspace, "--format", "json")...)
			if code != ExitSuccess {
				t.Fatalf("code=%d\nstdout=%s\nstderr=%s", code, stdout, stderr)
			}
			if got := centralVersionsIn(t, root); got != tc.want {
				t.Fatalf("versions %s, want %s\nstderr=%s", got, tc.want, stderr)
			}
			warnings := strings.Join(decodePlan(t, stdout).Warnings, "\n")
			if tc.warning == "" && strings.Contains(warnings, "Relational") || !strings.Contains(warnings, tc.warning) {
				t.Fatalf("warnings %q, want %q", warnings, tc.warning)
			}
		})
	}
	t.Run("u", func(t *testing.T) {
		m, _, root := newActionTestAppFiles(t, centralPinFiles("true", false), centralPinFeed())
		m.selectProjectByKey("")
		m.rebuildPackageRows()
		m.focus = focusPackages
		m.selectPackageByName("Design")
		m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"}))
		if got := centralVersionsIn(t, root); got != "Design 1.0.0, Relational 1.0.0" || askedNeeded(m) != "Relational 1.0.0 → 2.0.0" {
			t.Fatalf("versions %s, asks %q, status %q", got, askedNeeded(m), m.ctx.StatusLine)
		}
		executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y', Text: "y"})))
		if got := centralVersionsIn(t, root); got != "Design 2.0.0, Relational 2.0.0" {
			t.Fatalf("versions %s, status %q", got, m.ctx.StatusLine)
		}
	})
}
