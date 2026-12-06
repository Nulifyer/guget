package main

import (
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// An installed version the project's frameworks cannot use, such as one
// taken with a, used to read as up to date: a green check and no note. The
// row now carries its own marker and the detail panel says why.
func TestInstalledVersionTheFrameworksCannotUseIsFlagged(t *testing.T) {
	initTheme("auto-dark", false)
	// The test feed lists 3.0.0 for net9.0 only, 2.0.0 for net8.0, and 1.0.0
	// without frameworks; C 5.0.0 is not on the feed at all.
	m, _, _ := newActionTestApp(t, `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="3.0.0"/><PackageReference Include="B" Version="2.0.0"/><PackageReference Include="C" Version="5.0.0"/></ItemGroup></Project>`)
	rows := func() map[string]packageRow {
		byName := map[string]packageRow{}
		for _, row := range m.packages.rows {
			byName[row.name] = row
		}
		return byName
	}

	selected := rows()
	a := selected["A"]
	if a.statusIcon() != "!" || a.statusStyle().Render("x") != styleYellow.Render("x") || len(a.eco.Unusable) != 1 {
		t.Fatalf("A: icon=%q unusable=%+v", a.statusIcon(), a.eco.Unusable)
	}
	if b := selected["B"]; b.statusIcon() != "✓" || len(b.eco.Unusable) != 0 {
		t.Fatalf("B, on a usable version: icon=%q unusable=%+v", b.statusIcon(), b.eco.Unusable)
	}
	if c := selected["C"]; len(c.eco.Unusable) != 0 {
		t.Fatalf("C, on a version the feed does not list: unusable=%+v", c.eco.Unusable)
	}
	detail := strings.Join(strings.Fields(text.Strip(m.renderEcoDetail(a))), " ")
	if !strings.Contains(detail, "Installed version not usable 3.0.0 is not usable by every target framework of the affected projects. v marks the versions that do.") {
		t.Fatalf("selected project detail: %s", detail)
	}
	if detail := text.Strip(m.renderEcoDetail(selected["B"])); strings.Contains(detail, "Installed version not usable") {
		t.Fatalf("B gained the note:\n%s", detail)
	}

	// All Projects marks the row too.
	m.projects.cursor = 0
	m.rebuildPackageRows()
	if a := rows()["A"]; a.statusIcon() != "!" || !strings.Contains(text.Strip(m.renderEcoDetail(a)), "Installed version not usable") {
		t.Fatalf("All Projects A: icon=%q", a.statusIcon())
	}
}

// An installed npm version whose engines.node the project's own does not
// meet keeps its status, because npm only warns about it (EBADENGINE); the
// detail says so instead.
func TestInstalledVersionNpmOnlyWarnsAboutKeepsItsStatus(t *testing.T) {
	m := detailTestApp(t)
	dep := behindDependency("lib", "^2.0.0", "2.0.0")
	dep.VersionOwner = "/w/web/package.json"
	p := detailTestProject("web", "/w/web", dep)
	reason := "2.0.0 needs Node.js >=20, but this project's engines.node (>=18) includes 18.0.0."
	p.assessments[0].Versions = []ecosystem.PublishedVersion{{Version: "2.0.0", Compat: ecosystem.Incompatible, Reason: reason, WarnOnly: true}}
	row := ecoRowNamed(t, m.ecoRows([]*ecoProject{p}, false), "lib")
	if icon := row.statusIcon(); icon == "!" {
		t.Errorf("status icon %q: npm installs the version with a warning", icon)
	}
	detail := strings.Join(strings.Fields(text.Strip(m.renderDetail(row))), " ")
	if want := "Installed with a warning " + reason + " npm installs it anyway, with a warning."; !strings.Contains(detail, want) {
		t.Errorf("detail lacks %q:\n%s", want, detail)
	}
	if strings.Contains(detail, "not usable") {
		t.Errorf("detail calls the installed version not usable:\n%s", detail)
	}
}
