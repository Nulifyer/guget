package main

import (
	"path/filepath"
	"strings"
	"testing"

	ui "github.com/nulifyer/guget/internal/ui"
)

// linkedTwoFiles is linkedFiles with a second package, Log, in M and S6.
func linkedTwoFiles() map[string]string {
	files := linkedFiles()
	for _, name := range []string{"M/M.csproj", "S6/S6.csproj"} {
		files[name] = strings.Replace(files[name], "<ItemGroup>", `<ItemGroup><PackageReference Include="Log" Version="1.0.0" />`, 1)
	}
	return files
}

func linkedTwoFeed() []goldenFeedPackage {
	return append(linkedFeed(), goldenFeedPackage{id: "Log", versions: []goldenFeedVersion{{version: "1.0.0"}, {version: "1.1.0"}}})
}

// update --file without PACKAGE and Ctrl+U in one project's view move that
// project only, as update PKG --file and u do, and warn about the linked
// projects they leave lower.
func TestBulkUpdateOfOneProjectWarnsAboutLinkedProjects(t *testing.T) {
	for _, tc := range []struct {
		name      string
		files     map[string]string
		scope     []string
		want      string
		wantParts []string // of the one warning about linked projects
	}{
		{"one package", linkedFiles(), []string{"M/M.csproj"}, "M 2.0.0, S6 1.0.0, S8 1.0.0, T8 1.0.0", []string{"Db: S6.csproj and S8.csproj", "1.0.0", "update Db --all"}},
		{"two packages", linkedTwoFiles(), []string{"M/M.csproj"}, "M 2.0.0, S6 1.0.0, S8 1.0.0, T8 1.0.0", []string{"S6.csproj and S8.csproj", "Db and Log", "update --all"}},
		{"all linked", linkedFiles(), []string{"M/M.csproj", "S6/S6.csproj", "S8/S8.csproj"}, "M 2.0.0, S6 2.0.0, S8 2.0.0, T8 1.0.0", nil},
		{"not linked", linkedFiles(), []string{"T8/T8.csproj"}, "M 1.0.0, S6 1.0.0, S8 1.0.0, T8 4.0.0", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := linkedCLIRoot(t, tc.files, linkedTwoFeed())
			args := []string{"update", "--project", root, "--format", "json"}
			for _, file := range tc.scope {
				args = append(args, "--file", file)
			}
			code, stdout, stderr := runHermetic(t, args...)
			if code != ExitSuccess {
				t.Fatalf("code=%d\nstdout=%s\nstderr=%s", code, stdout, stderr)
			}
			if got := linkedVersionsOf(t, root); got != tc.want {
				t.Fatalf("versions %s, want %s", got, tc.want)
			}
			var found []string
			for _, w := range decodePlan(t, stdout).Warnings {
				if strings.Contains(w, "linked") {
					found = append(found, w)
				}
			}
			if tc.wantParts == nil {
				if len(found) > 0 {
					t.Fatalf("warnings %q", found)
				}
				return
			}
			if len(found) != 1 || !strings.Contains(stderr, found[0]) {
				t.Fatalf("warnings %q\nstderr=%s", found, stderr)
			}
			for _, part := range tc.wantParts {
				if !strings.Contains(found[0], part) {
					t.Errorf("warning %q lacks %q", found[0], part)
				}
			}
		})
	}
	for project, want := range map[string]string{"M.csproj": "2 linked projects stay lower", "S8.csproj": "linked M.csproj stays lower", "T8.csproj": ""} {
		t.Run("ctrl+u "+project, func(t *testing.T) {
			m, messages, _ := newActionTestAppFiles(t, linkedFiles(), linkedFeed())
			for _, p := range m.eco.projects {
				if ecoProjectName(p) == project {
					m.selectProjectByKey(ecoProjectKey(p))
				}
			}
			m.rebuildPackageRows()
			m.focus = focusPackages
			m.HandleEvent(ctrl('u'))
			if !m.confirmShown.active {
				t.Fatalf("ctrl+u asked nothing: %q", m.ctx.StatusLine)
			}
			executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'})))
			finishActionReload(t, m, messages)
			executeActionCmd(t, m, m.settleShown())
			status := m.ctx.StatusLine
			if want == "" && strings.Contains(status, "linked") || !strings.Contains(status, want) {
				t.Fatalf("status %q, want %q", status, want)
			}
			if want != "" && !strings.HasPrefix(status, "▲") {
				t.Errorf("status %q is no warning", status)
			}
		})
	}
}

// Projects that take the version from one Directory.Packages.props move
// together, so none is left behind.
func TestBulkUpdateOfASharedVersionLeavesNoLinkedProject(t *testing.T) {
	files := map[string]string{
		"Directory.Packages.props": `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup><PackageVersion Include="Log" Version="1.0.0"/></ItemGroup></Project>`,
		"Lib/Lib.csproj":           `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="Log"/></ItemGroup></Project>`,
		"App/App.csproj":           `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="Log"/><ProjectReference Include="../Lib/Lib.csproj"/></ItemGroup></Project>`,
	}
	root := linkedCLIRoot(t, files, linkedTwoFeed())
	_, stdout, stderr := runHermetic(t, "update", "--file", "Lib/Lib.csproj", "--project", root, "--format", "json")
	if strings.Contains(stdout+stderr, "linked") {
		t.Errorf("warns about linked projects:\n%s\n%s", stdout, stderr)
	}
	for _, key := range []ui.KeyEvent{ctrl('u'), ui.KeyPress(ui.Key{Code: 'u', Text: "u"})} {
		m, messages, _ := newActionTestAppFiles(t, files, linkedTwoFeed())
		for _, p := range m.eco.projects {
			if ecoProjectName(p) == "Lib.csproj" {
				m.selectProjectByKey(ecoProjectKey(p))
			}
		}
		m.rebuildPackageRows()
		m.focus = focusPackages
		m.selectPackageByName("Log")
		executeActionCmd(t, m, m.HandleEvent(key))
		if asked := askedNeeded(m); m.confirmUpdate.active && asked != "Log 1.0.0 → 1.1.0" {
			t.Errorf("asked about %q", asked)
		}
		if m.confirmShown.active || m.confirmUpdate.active {
			executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'})))
		}
		finishActionReload(t, m, messages)
		executeActionCmd(t, m, m.settleShown())
		if status := m.ctx.StatusLine; !strings.Contains(status, "Updated") || strings.Contains(status, "linked") {
			t.Errorf("status %q", status)
		}
	}
}

// A linked project that defines the package once per framework moves every
// definition to the version the linked projects share.
func TestUpdateMovesEveryDefinitionOfALinkedProject(t *testing.T) {
	files := map[string]string{
		"Lib/Lib.csproj": `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFrameworks>net8.0;net10.0</TargetFrameworks></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0"/></ItemGroup></Project>`,
		"App/App.csproj": `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFrameworks>net8.0;net10.0</TargetFrameworks></PropertyGroup><ItemGroup><ProjectReference Include="../Lib/Lib.csproj"/>
<PackageReference Include="A" Version="1.1.0" Condition="'$(TargetFramework)' == 'net8.0'"/>
<PackageReference Include="A" Version="1.0.0" Condition="'$(TargetFramework)' == 'net10.0'"/></ItemGroup></Project>`,
	}
	feed := []goldenFeedPackage{{id: "A", versions: []goldenFeedVersion{
		{version: "1.0.0", frameworks: []string{"net8.0", "net10.0"}}, {version: "1.1.0", frameworks: []string{"net8.0", "net10.0"}}, {version: "2.0.0", frameworks: []string{"net10.0"}},
	}}}
	check := func(t *testing.T, root, output string) {
		t.Helper()
		app, lib := versionsIn(t, filepath.Join(root, "App", "App.csproj")), versionsIn(t, filepath.Join(root, "Lib", "Lib.csproj"))
		if app != "A 1.1.0, A 1.1.0" || lib != "A 1.1.0" {
			t.Fatalf("App %s; Lib %s\n%s", app, lib, output)
		}
	}
	for _, args := range [][]string{{"update", "--all"}, {"update", "A", "--all"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			root := linkedCLIRoot(t, files, feed)
			code, stdout, stderr := runHermetic(t, append(args, "--project", root)...)
			if code != ExitSuccess {
				t.Fatalf("code %d\n%s", code, stderr)
			}
			check(t, root, stdout+stderr)
		})
	}
	t.Run("list --outdated", func(t *testing.T) {
		root := linkedCLIRoot(t, files, feed)
		_, stdout, _ := runHermetic(t, "list", "--outdated", "--project", root, "--format", "json")
		var got []string
		for _, row := range decodeList(t, stdout).Packages {
			got = append(got, filepath.Base(row.ProjectPath)+" "+*row.TargetFramework+" "+*row.UpdateTarget)
		}
		if want := "App.csproj net10.0 1.1.0, Lib.csproj net10.0 1.1.0, Lib.csproj net8.0 1.1.0"; strings.Join(got, ", ") != want {
			t.Fatalf("outdated %q, want %s", got, want)
		}
	})
	t.Run("ctrl+u", func(t *testing.T) {
		m, messages, root := newActionTestAppFiles(t, files, feed)
		m.selectProjectByKey("")
		m.rebuildPackageRows()
		m.HandleEvent(ctrl('u'))
		executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'})))
		finishActionReload(t, m, messages)
		check(t, root, m.ctx.StatusLine)
	})
}
