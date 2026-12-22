package main

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	ui "github.com/nulifyer/guget/internal/ui"
	"github.com/nulifyer/guget/internal/ui/text"
)

// compatFeed is a feed shaped like the review's compat workspace: Core needs
// Cache, Rel needs Core, at the same version, and each major needs a newer
// framework (1.x any, 2.x net6.0, 3.x net8.0).
func compatFeed() []goldenFeedPackage {
	versions := func(deps map[string]bool) []goldenFeedVersion {
		var out []goldenFeedVersion
		for _, v := range []struct{ version, framework string }{{"1.0.0", ""}, {"2.0.0", "net6.0"}, {"3.0.0", "net8.0"}} {
			gv := goldenFeedVersion{version: v.version}
			if v.framework != "" {
				gv.frameworks = []string{v.framework}
			}
			for dep := range deps {
				if gv.deps == nil {
					gv.deps = map[string]string{}
				}
				gv.deps[dep] = "[" + v.version + ", )"
			}
			out = append(out, gv)
		}
		return out
	}
	return []goldenFeedPackage{
		{id: "Cache", versions: versions(nil)},
		{id: "Core", versions: versions(map[string]bool{"Cache": true})},
		{id: "Rel", versions: versions(map[string]bool{"Core": true})},
	}
}

// compatFiles are the workspace: Web (net8.0) can move everything to 3.0.0;
// Locked (net8.0) pins Cache, so Core and Rel must stay there; the central
// file's Core and Cache serve a net6.0 and a net8.0 project, so they share
// 2.0.0; Old (net48) has nothing newer it can use.
func compatFiles() map[string]string {
	project := func(tfm string, refs ...string) string {
		var items []string
		for i := 0; i+1 < len(refs); i += 2 {
			if refs[i+1] == "" {
				items = append(items, `<PackageReference Include="`+refs[i]+`" />`)
				continue
			}
			items = append(items, `<PackageReference Include="`+refs[i]+`" Version="`+refs[i+1]+`" />`)
		}
		return "<Project>\n  <PropertyGroup><TargetFramework>" + tfm + "</TargetFramework></PropertyGroup>\n  <ItemGroup>\n    " + strings.Join(items, "\n    ") + "\n  </ItemGroup>\n</Project>\n"
	}
	return map[string]string{
		"Web/Web.csproj":       project("net8.0", "Core", "1.0.0", "Rel", "1.0.0", "Cache", "1.0.0"),
		"Locked/Locked.csproj": project("net8.0", "Core", "1.0.0", "Rel", "1.0.0", "Cache", "[1.0.0]"),
		"Old/Old.csproj":       project("net48", "Core", "1.0.0", "Cache", "1.0.0"),
		"cpm/Directory.Packages.props": `<Project>
  <PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup>
  <ItemGroup>
    <PackageVersion Include="Core" Version="1.0.0" />
    <PackageVersion Include="Cache" Version="1.0.0" />
  </ItemGroup>
</Project>
`,
		"cpm/A6/A6.csproj": project("net6.0", "Core", "", "Cache", ""),
		"cpm/B8/B8.csproj": project("net8.0", "Core", "", "Cache", ""),
	}
}

var (
	versionAttr = regexp.MustCompile(`<(?:PackageReference|PackageVersion) Include="([^"]+)" Version="([^"]+)"`)
	bareRef     = regexp.MustCompile(`<PackageReference Include="([^"]+)" />`)
)

// compatVersions are the versions each project of compatFiles under root
// asks for, central ones included: "Web/Web.csproj Core 3.0.0".
func compatVersions(t *testing.T, root string) map[string]map[string]string {
	t.Helper()
	read := func(rel string) string {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	central := map[string]string{}
	for _, m := range versionAttr.FindAllStringSubmatch(read("cpm/Directory.Packages.props"), -1) {
		central[m[1]] = m[2]
	}
	out := map[string]map[string]string{}
	for rel := range compatFiles() {
		if !strings.HasSuffix(rel, ".csproj") {
			continue
		}
		text := read(rel)
		out[rel] = map[string]string{}
		for _, m := range versionAttr.FindAllStringSubmatch(text, -1) {
			out[rel][m[1]] = strings.Trim(m[2], "[]")
		}
		for _, m := range bareRef.FindAllStringSubmatch(text, -1) {
			out[rel][m[1]] = central[m[1]]
		}
	}
	return out
}

// checkCompatConstraints fails when a project asks for a version of one
// package below what its version of another needs: the downgrade NuGet's
// restore refuses (NU1605).
func checkCompatConstraints(t *testing.T, versions map[string]map[string]string) {
	t.Helper()
	feed := map[string]map[string]map[string]string{}
	for _, p := range compatFeed() {
		feed[p.id] = map[string]map[string]string{}
		for _, v := range p.versions {
			feed[p.id][v.version] = v.deps
		}
	}
	for project, refs := range versions {
		for pkg, version := range refs {
			for dep, spec := range feed[pkg][version] {
				have, direct := refs[dep]
				minimum := strings.TrimSuffix(strings.TrimPrefix(spec, "["), ", )")
				if direct && nugetversion.ParseSemVer(minimum).IsNewerThan(nugetversion.ParseSemVer(have)) {
					t.Errorf("%s: %s %s needs %s >= %s, the project asks for %s", project, pkg, version, dep, minimum, have)
				}
			}
		}
	}
}

func compatSummary(versions map[string]map[string]string) string {
	var lines []string
	for project, refs := range versions {
		for pkg, version := range refs {
			lines = append(lines, project+" "+pkg+" "+version)
		}
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

// Ctrl+U on All Projects and the CLI's update --all leave the same
// workspace, one whose versions meet what each other needs: a package the
// run moves far enough counts as updated first, one a project keeps (an
// exact pin) holds back only that project's packages that need it, and a
// central entry meets the needs of every project it serves.
func TestBulkUpdateLeavesAWorkspaceThatRestores(t *testing.T) {
	want := strings.Join([]string{
		"Locked/Locked.csproj Cache 1.0.0",
		"Locked/Locked.csproj Core 1.0.0",
		"Locked/Locked.csproj Rel 1.0.0",
		"Old/Old.csproj Cache 1.0.0",
		"Old/Old.csproj Core 1.0.0",
		"Web/Web.csproj Cache 3.0.0",
		"Web/Web.csproj Core 3.0.0",
		"Web/Web.csproj Rel 3.0.0",
		"cpm/A6/A6.csproj Cache 2.0.0",
		"cpm/A6/A6.csproj Core 2.0.0",
		"cpm/B8/B8.csproj Cache 2.0.0",
		"cpm/B8/B8.csproj Core 2.0.0",
	}, "\n")

	t.Run("ctrl+u", func(t *testing.T) {
		m, messages, root := newActionTestAppFiles(t, compatFiles(), compatFeed())
		m.projects.cursor = 0 // All Projects
		m.rebuildPackageRows()
		m.HandleEvent(ctrl('u'))
		if !m.confirmShown.active {
			t.Fatalf("ctrl+u asked nothing: %q", m.ctx.StatusLine)
		}
		executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'})))
		finishActionReload(t, m, messages)
		executeActionCmd(t, m, m.settleShown())
		versions := compatVersions(t, root)
		checkCompatConstraints(t, versions)
		if got := compatSummary(versions); got != want {
			t.Fatalf("versions:\n%s\nwant:\n%s\nstatus %q", got, want, m.ctx.StatusLine)
		}
		status := m.ctx.StatusLine
		if !strings.HasPrefix(status, "▲ Updated 3 packages (NuGet 3)") || !strings.Contains(status, "2 kept in some projects") {
			t.Fatalf("status %q", status)
		}
	})

	// Ctrl+A settles its moves the same way: the latest stable version
	// of each package, as a picks it, held back where a project keeps
	// what it needs.
	t.Run("ctrl+a", func(t *testing.T) {
		want := strings.Join([]string{
			"Locked/Locked.csproj Cache 1.0.0",
			"Locked/Locked.csproj Core 1.0.0",
			"Locked/Locked.csproj Rel 1.0.0",
			"Old/Old.csproj Cache 3.0.0",
			"Old/Old.csproj Core 3.0.0",
			"Web/Web.csproj Cache 3.0.0",
			"Web/Web.csproj Core 3.0.0",
			"Web/Web.csproj Rel 3.0.0",
			"cpm/A6/A6.csproj Cache 3.0.0",
			"cpm/A6/A6.csproj Core 3.0.0",
			"cpm/B8/B8.csproj Cache 3.0.0",
			"cpm/B8/B8.csproj Core 3.0.0",
		}, "\n")
		m, messages, root := newActionTestAppFiles(t, compatFiles(), compatFeed())
		m.projects.cursor = 0 // All Projects
		m.rebuildPackageRows()
		m.HandleEvent(ctrl('a'))
		if !m.confirmShown.active {
			t.Fatalf("ctrl+a asked nothing: %q", m.ctx.StatusLine)
		}
		executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'})))
		finishActionReload(t, m, messages)
		executeActionCmd(t, m, m.settleShown())
		versions := compatVersions(t, root)
		checkCompatConstraints(t, versions)
		if got := compatSummary(versions); got != want {
			t.Fatalf("versions:\n%s\nwant:\n%s\nstatus %q", got, want, m.ctx.StatusLine)
		}
		status := m.ctx.StatusLine
		if !strings.HasPrefix(status, "▲ Updated 3 packages (NuGet 3)") || !strings.Contains(status, "2 kept in some projects") {
			t.Fatalf("status %q", status)
		}
		log := m.logPlainText()
		for _, note := range []string{"Core stays in Locked", "Rel stays in Locked"} {
			if !strings.Contains(log, note) {
				t.Fatalf("log lacks %q:\n%s", note, log)
			}
		}
	})

	t.Run("update --all", func(t *testing.T) {
		isolateNuGetUser(t)
		feed := newGoldenFeed(t, compatFeed(), false)
		root := t.TempDir()
		for name, content := range compatFiles() {
			mustWriteFile(t, filepath.Join(root, filepath.FromSlash(name)), content)
		}
		mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+feed.indexURL()+`"/></packageSources></configuration>`)
		code, stdout, stderr := runHermetic(t, "update", "--all", "--project", root, "--format", "json")
		if code != ExitSuccess {
			t.Fatalf("code=%d\nstdout=%s\nstderr=%s", code, stdout, stderr)
		}
		versions := compatVersions(t, root)
		checkCompatConstraints(t, versions)
		if got := compatSummary(versions); got != want {
			t.Fatalf("versions:\n%s\nwant:\n%s\nstdout=%s", got, want, stdout)
		}
		document := decodePlan(t, stdout)
		if warnings := strings.Join(document.Warnings, "\n"); !strings.Contains(warnings, "Core left unchanged in Locked.csproj: Update Cache first") || !strings.Contains(warnings, "Rel left unchanged in Locked.csproj: Update Core first") {
			t.Fatalf("warnings %q", document.Warnings)
		}
	})
}

// On All Projects a row whose projects each get their own target shows the
// spread in Available, heads each project's update requirements with that
// project's target, and lists the projects' targets before the package's
// description.
func TestAllProjectsRowShowsEachProjectsTarget(t *testing.T) {
	m, _, root := newActionTestAppFiles(t, compatFiles(), compatFeed())
	m.selectProjectByKey("")
	m.rebuildPackageRows()
	m.focus = focusPackages
	for i, row := range m.packages.rows {
		if row.eco != nil && row.name == "Core" {
			m.packages.cursor = i
		}
	}
	row := selectedRow(m)
	if got := availableText(&row.eco.Row); got != "2.0.0–3.0.0 [deps]" {
		t.Fatalf("Available %q", got)
	}
	detail := text.Strip(m.renderEcoDetail(row))
	want := []string{"per project", "also updates", "Locked/Locked.csproj  3.0.0", "Web/Web.csproj  3.0.0", "cpm/A6/A6.csproj  2.0.0", "Cache  1.0.0 → 2.0.0"}
	at := 0
	for _, w := range want {
		i := strings.Index(detail[at:], w)
		if i < 0 {
			t.Fatalf("detail lacks %q after offset %d:\n%s", w, at, detail)
		}
		at += i + len(w)
	}

	// The question names Cache in each project, and one yes moves both
	// packages to versions every project can use.
	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"}))
	if got := askedNeeded(m); got != "Cache [1.0.0] → [3.0.0] pinned, Cache 1.0.0 → 3.0.0, Cache 1.0.0 → 2.0.0" {
		t.Fatalf("asks %q", got)
	}
	executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y', Text: "y"})))
	checkCompatConstraints(t, compatVersions(t, root))
}
