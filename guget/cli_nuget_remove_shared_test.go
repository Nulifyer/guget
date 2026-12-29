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
	t.Run("d on the file", func(t *testing.T) {
		m, messages, root := newActionTestAppFiles(t, files, actionTestPackages())
		m.selectProjectByKey("")
		selectProjectFile(t, m, filepath.Join(root, "Directory.Packages.props"))
		m.rebuildPackageRows()
		m.focus = focusPackages
		m.selectPackageByName("A")
		for _, key := range []string{"d", "y"} {
			executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: rune(key[0]), Text: key})))
		}
		if !strings.Contains(m.ctx.StatusLine, "Removed A") {
			t.Fatalf("status %q", m.ctx.StatusLine)
		}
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

// A GlobalPackageReference is removed the same way, from the central file. d on
// one project refuses before it asks, and names that file.
func TestRemoveAllRemovesAGlobalPackageReference(t *testing.T) {
	const project = `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`
	const global = `<GlobalPackageReference Include="A" Version="1.0.0"/>`
	files := map[string]string{
		"Directory.Packages.props": `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup>` + global + `<PackageVersion Include="B" Version="1.0.0"/></ItemGroup></Project>`,
		"one/one.csproj":           project, "two/two.csproj": project,
	}
	const refusal = "A is a GlobalPackageReference in Directory.Packages.props; remove it from all projects"
	check := func(t *testing.T, root string, removed bool) {
		t.Helper()
		for name, want := range files {
			if removed {
				want = strings.Replace(want, global, "", 1)
			}
			if got := readFile(t, filepath.Join(root, filepath.FromSlash(name))); got != want {
				t.Errorf("%s\ngot  %s\nwant %s", name, got, want)
			}
		}
	}
	t.Run("d", func(t *testing.T) {
		m, messages, root := newActionTestAppFiles(t, files, actionTestPackages())
		press := func(key string) {
			executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: rune(key[0]), Text: key})))
		}
		choose := func(project string) {
			m.selectProjectByKey("")
			if project != "" {
				selectProjectFile(t, m, filepath.Join(root, project))
			}
			m.rebuildPackageRows()
			m.focus = focusPackages
			m.selectPackageByName("A")
		}
		choose("one/one.csproj")
		press("d")
		if m.confirmRemove.active || !strings.Contains(m.ctx.StatusLine, refusal) {
			t.Errorf("one project: asks %v, status %q", m.confirmRemove.active, m.ctx.StatusLine)
		}
		check(t, root, false)
		m.confirmRemove.active = false
		choose("")
		press("d")
		if !m.confirmRemove.active {
			t.Fatalf("All Projects does not ask, status %q", m.ctx.StatusLine)
		}
		press("y")
		if !strings.Contains(m.ctx.StatusLine, "Removed A") {
			t.Fatalf("status %q", m.ctx.StatusLine)
		}
		finishActionReload(t, m, messages)
		check(t, root, true)
	})
	t.Run("d on the file", func(t *testing.T) {
		m, messages, root := newActionTestAppFiles(t, files, actionTestPackages())
		m.selectProjectByKey("")
		selectProjectFile(t, m, filepath.Join(root, "Directory.Packages.props"))
		m.rebuildPackageRows()
		m.focus = focusPackages
		m.selectPackageByName("A")
		for _, key := range []string{"d", "y"} {
			executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: rune(key[0]), Text: key})))
		}
		if !strings.Contains(m.ctx.StatusLine, "Removed A") {
			t.Fatalf("status %q", m.ctx.StatusLine)
		}
		finishActionReload(t, m, messages)
		check(t, root, true)
	})
	t.Run("remove", func(t *testing.T) {
		root := linkedCLIRoot(t, files, actionTestPackages())
		if code, _, stderr := runHermetic(t, "remove", "A", "--file", "one/one.csproj", "--project", root); code != ExitRefused || !strings.Contains(stderr, refusal) {
			t.Errorf("--file: exit %d: %s", code, stderr)
		}
		check(t, root, false)
		if code, _, stderr := runHermetic(t, "remove", "A", "--all", "--project", root); code != ExitSuccess {
			t.Errorf("exit %d: %s", code, stderr)
		}
		check(t, root, true)
	})
}
