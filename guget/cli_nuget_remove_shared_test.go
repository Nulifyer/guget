package main

import (
	"path/filepath"
	"strings"
	"testing"

	ui "github.com/nulifyer/guget/internal/ui"
)

// remove --all takes a reference out of the file the projects import it from,
// as d does in All Projects. remove --file refuses: that file is not the named
// project's alone.
func TestRemoveAllRemovesAReferenceFromTheFileThatDeclaresIt(t *testing.T) {
	const project = `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`
	files := map[string]string{
		"Directory.Build.props": `<Project><ItemGroup><PackageReference Include="A" Version="1.0.0"/><PackageReference Include="B" Version="1.0.0"/></ItemGroup></Project>`,
		"one/one.csproj":        project, "two/two.csproj": project,
	}
	check := func(t *testing.T, root string, removed bool) {
		t.Helper()
		want := files["Directory.Build.props"]
		if removed {
			want = strings.Replace(want, `<PackageReference Include="A" Version="1.0.0"/>`, "", 1)
		}
		if got := readFile(t, filepath.Join(root, "Directory.Build.props")); got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
		for _, name := range []string{"one/one.csproj", "two/two.csproj"} {
			if got := readFile(t, filepath.Join(root, filepath.FromSlash(name))); got != project {
				t.Errorf("%s: %s", name, got)
			}
		}
	}
	t.Run("d", func(t *testing.T) {
		m, messages, root := newActionTestAppFiles(t, files, actionTestPackages())
		m.selectProjectByKey("")
		m.rebuildPackageRows()
		m.focus = focusPackages
		m.selectPackageByName("A")
		executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'd', Text: "d"})))
		executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y', Text: "y"})))
		finishActionReload(t, m, messages)
		check(t, root, true)
	})
	t.Run("remove", func(t *testing.T) {
		root := linkedCLIRoot(t, files, actionTestPackages())
		if code, _, stderr := runHermetic(t, "remove", "A", "--file", "one/one.csproj", "--project", root); code != ExitRefused {
			t.Errorf("--file: exit %d: %s", code, stderr)
		}
		code, stdout, _ := runHermetic(t, "remove", "A", "--project", root, "--format", "json")
		if from := decodePlan(t, stdout).RemovesFrom; code != ExitRefused || strings.Join(from, " ") != "one/one.csproj two/two.csproj" {
			t.Errorf("without --all: exit %d, removesFrom %q", code, from)
		}
		check(t, root, false)
		if code, _, stderr := runHermetic(t, "remove", "A", "--all", "--project", root); code != ExitSuccess {
			t.Errorf("exit %d: %s", code, stderr)
		}
		check(t, root, true)
	})
}
