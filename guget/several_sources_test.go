package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ui"
	"github.com/nulifyer/guget/internal/ui/text"
)

// severalSources is a workspace whose App takes packages from a private and
// a public feed without source mapping, as beside a company feed, and whose
// Other takes them only from the public feed. Contoso.Lib is on both feeds
// and Public.Lib only on the public one.
func severalSources(t *testing.T) (root string) {
	t.Helper()
	isolateNuGetUser(t)
	feeds := newTestFeeds(t)
	feeds.add("private", "Contoso.Lib", testLeaf{Version: "1.0.0"}, testLeaf{Version: "1.1.0"})
	feeds.add("public", "Contoso.Lib", testLeaf{Version: "1.0.0"}, testLeaf{Version: "9.0.0"})
	feeds.add("public", "Public.Lib", testLeaf{Version: "1.0.0"}, testLeaf{Version: "2.0.0", Description: "A public library"})
	project := func(refs string) string {
		return `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup>` + refs + `</ItemGroup></Project>`
	}
	root = t.TempDir()
	mustWriteFile(t, filepath.Join(root, "app", "NuGet.Config"), feeds.config([]string{"private", "public"}, nil))
	mustWriteFile(t, filepath.Join(root, "other", "NuGet.Config"), feeds.config([]string{"public"}, nil))
	mustWriteFile(t, filepath.Join(root, "app", "App.csproj"), project(`<PackageReference Include="Public.Lib" Version="1.0.0"/>`))
	mustWriteFile(t, filepath.Join(root, "other", "Other.csproj"), project(`<PackageReference Include="Contoso.Lib" Version="1.0.0"/>`))
	return root
}

// A project with several sources and no mapping does not say which source a
// package comes from. v, t, n and the detail panel still ask them.
func TestPackageActionsAskEverySourceOfAProject(t *testing.T) {
	root := severalSources(t)
	m := loadTestApp(t, root, BuiltFlags{SortBy: "name:asc", NoUpdateCheck: true})
	m.focus = focusPackages
	m.selectPackageByName("Public.Lib")
	row := selectedRow(m)
	if row.eco.Dep.Source != "" || !row.eco.Dep.Remote {
		t.Fatalf("bad fixture: source %q, remote %v", row.eco.Dep.Source, row.eco.Dep.Remote)
	}

	openPicker(t, m)
	if got := len(m.ecoPicker.info.Versions); got != 2 {
		t.Fatalf("picker lists %d versions, want 2", got)
	}
	m.handleKey(ui.KeyPress(ui.Key{Code: ui.KeyEscape}))

	m.refreshDetail()
	if detail := text.Strip(m.renderEcoDetail(selectedRow(m))); !strings.Contains(detail, "A public library") {
		t.Errorf("the detail panel has no package information:\n%s", detail)
	}
	for _, key := range []rune{'t', 'n'} {
		executeActionCmd(t, m, afterSettle(m, m.handleKey(ui.KeyPress(ui.Key{Code: key}))))
		if strings.Contains(m.ctx.StatusLine, "no registry") {
			t.Errorf("%c: %s", key, m.ctx.StatusLine)
		}
		m.handleKey(ui.KeyPress(ui.Key{Code: ui.KeyEscape}))
	}
}

// Two projects can get a package of one name from different sources, and
// build for different frameworks: each has its own answer.
func TestPackageDataIsKeptPerProject(t *testing.T) {
	m := loadTestApp(t, severalSources(t), BuiltFlags{SortBy: "name:asc", NoUpdateCheck: true})
	var keys []string
	for _, p := range m.eco.projects {
		keys = append(keys, ecoPackageKey(p, "", "Contoso.Lib"))
	}
	if len(keys) != 2 || keys[0] == keys[1] {
		t.Fatalf("keys = %q, want one for each project", keys)
	}
	if got := ecoPackageWarning(keys[0], "no answer"); got != "package data for contoso.lib (nuget): no answer" {
		t.Errorf("warning = %q", got)
	}
}

func TestListReportsUpdatesForAProjectWithSeveralSources(t *testing.T) {
	code, stdout, stderr := runHermetic(t, "list", "--project", filepath.Join(severalSources(t), "app"), "--outdated", "--format", "json")
	if code != ExitSuccess && code != ExitPartial { // the project is not restored
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	rows := decodeList(t, stdout).Packages
	if len(rows) != 1 || rows[0].UpdateTarget == nil || *rows[0].UpdateTarget != "2.0.0" {
		t.Fatalf("rows = %s", stdout)
	}
}
