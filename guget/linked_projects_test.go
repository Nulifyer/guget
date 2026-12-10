package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	ui "github.com/nulifyer/guget/internal/ui"
)

// linkedFeed has Db 2.0.0 for netstandard2.0, 3.0.0 for net6.0, and 4.0.0
// for net8.0, as Npgsql has in the review's c2 workspace.
func linkedFeed() []goldenFeedPackage {
	return []goldenFeedPackage{{id: "Db", versions: []goldenFeedVersion{
		{version: "1.0.0"},
		{version: "2.0.0", frameworks: []string{"netstandard2.0"}},
		{version: "3.0.0", frameworks: []string{"net6.0"}},
		{version: "4.0.0", frameworks: []string{"net8.0"}},
	}}}
}

// linkedFiles is c2 with ProjectReference links: S6 and S8 build against
// the library M (netstandard2.0;net8.0); T8 stands alone.
func linkedFiles() map[string]string {
	project := func(frameworks string, refs ...string) string {
		items := `<PackageReference Include="Db" Version="1.0.0" />`
		for _, ref := range refs {
			items += `<ProjectReference Include="` + ref + `" />`
		}
		return "<Project>\n  <PropertyGroup><TargetFrameworks>" + frameworks + "</TargetFrameworks></PropertyGroup>\n  <ItemGroup>" + items + "</ItemGroup>\n</Project>\n"
	}
	return map[string]string{
		"M/M.csproj":   project("netstandard2.0;net8.0"),
		"S6/S6.csproj": project("net6.0", `..\M\M.csproj`),
		"S8/S8.csproj": project("net8.0", "../M/M.csproj"),
		"T8/T8.csproj": project("net8.0"),
	}
}

var dbVersion = regexp.MustCompile(`Include="Db" Version="([^"]+)"`)

func linkedVersionsOf(t *testing.T, root string) string {
	t.Helper()
	var out []string
	for _, name := range []string{"M", "S6", "S8", "T8"} {
		data, err := os.ReadFile(filepath.Join(root, name, name+".csproj"))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, name+" "+dbVersion.FindStringSubmatch(string(data))[1])
	}
	return strings.Join(out, ", ")
}

// On All Projects, projects linked by ProjectReference share the newest
// version all of them can use, and a project with no link keeps its own:
// u, Ctrl+U, update PKG --all, and update --all write the same.
func TestLinkedProjectsShareOneVersion(t *testing.T) {
	const want = "M 2.0.0, S6 2.0.0, S8 2.0.0, T8 4.0.0"
	const status = "✓ Updated Db: linked projects share 2.0.0; the others get their own newest usable version"

	tui := func(t *testing.T, press func(m *App)) {
		m, messages, root := newActionTestAppFiles(t, linkedFiles(), linkedFeed())
		m.selectProjectByKey("")
		m.rebuildPackageRows()
		m.focus = focusPackages
		press(m)
		finishActionReload(t, m, messages)
		if got := linkedVersionsOf(t, root); got != want {
			t.Fatalf("versions %s, want %s; status %q", got, want, m.ctx.StatusLine)
		}
	}
	t.Run("u", func(t *testing.T) {
		tui(t, func(m *App) {
			for i, row := range m.packages.rows {
				if row.eco != nil && row.name == "Db" {
					m.packages.cursor = i
				}
			}
			if row := selectedRow(m); row.eco.UpdateTo(false) != "4.0.0" || row.eco.RefUpdates == nil {
				t.Fatalf("row u %q, per project %v", row.eco.UpdateTo(false), row.eco.RefUpdates)
			}
			executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"})))
			if !strings.HasPrefix(m.ctx.StatusLine, status) {
				t.Errorf("status %q, want %q", m.ctx.StatusLine, status)
			}
		})
	})
	t.Run("ctrl+u", func(t *testing.T) {
		tui(t, func(m *App) {
			m.HandleEvent(ctrl('u'))
			executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'})))
		})
	})
	for _, args := range [][]string{{"update", "Db", "--all"}, {"update", "--all"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			isolateNuGetUser(t)
			feed := newGoldenFeed(t, linkedFeed(), false)
			root := t.TempDir()
			for name, content := range linkedFiles() {
				mustWriteFile(t, filepath.Join(root, filepath.FromSlash(name)), content)
			}
			mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+feed.indexURL()+`"/></packageSources></configuration>`)
			code, stdout, stderr := runHermetic(t, append(args, "--project", root, "--format", "json")...)
			if code != ExitSuccess {
				t.Fatalf("code=%d\nstdout=%s\nstderr=%s", code, stdout, stderr)
			}
			if got := linkedVersionsOf(t, root); got != want {
				t.Fatalf("versions %s, want %s\nstdout=%s", got, want, stdout)
			}
			if notes := decodePlan(t, stdout).Notes; len(notes) != 1 || notes[0] != "Db: linked projects share 2.0.0" {
				t.Fatalf("notes %q", notes)
			}
		})
	}
}
