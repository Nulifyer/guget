package main

import (
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// detailTestProject is an npm project with a lockfile whose dependencies
// are assessed with versions.
func detailTestProject(name, dir string, deps ...ecosystem.Dependency) *ecoProject {
	adapter := &resolvedAdapter{versioningAdapter: versioningAdapter{v: npm.Versioning{}}}
	p := &ecoProject{adapter: adapter, project: ecosystem.Project{
		Ecosystem: ecosystem.NPM, Name: name, Tool: "npm",
		Manifest: dir + "/package.json", Lockfile: dir + "/package-lock.json", Dependencies: deps,
	}}
	for range deps {
		p.assessments = append(p.assessments, ecosystem.Assessment{Versions: npmVersions("4.13.23", "4.2.1", "4.0.5")})
	}
	return p
}

func detailTestApp(t *testing.T) *App {
	t.Helper()
	m := NewApp(".", &workspaceSnapshot{}, nil, BuiltFlags{})
	m.ctx.Width, m.ctx.Height = 140, 40
	m.relayout()
	return m
}

func ecoRowNamed(t *testing.T, rows []packageRow, name string) packageRow {
	t.Helper()
	for _, row := range rows {
		if row.eco != nil && row.eco.Name == name {
			return row
		}
	}
	t.Fatalf("no row %q", name)
	return packageRow{}
}

// A merged All Projects row whose projects are at different versions lists
// every project's request, installed version, and version owner, instead
// of describing only the first project's declaration.
func TestMergedDivergedRowListsEachDeclaration(t *testing.T) {
	m := detailTestApp(t)
	shared := behindDependency("hono", "^4.2.0", "4.2.1")
	shared.VersionOwner = "/w/package.json" // a workspace root sets it
	web := detailTestProject("web", "/w/web", behindDependency("hono", "^4.0.0", "4.0.5"))
	api := detailTestProject("api", "/w/api", shared)

	row := ecoRowNamed(t, m.ecoRows([]*ecoProject{web, api}, true), "hono")
	if !row.eco.Diverged || len(row.eco.refs) != 2 {
		t.Fatalf("row is not a diverged merge of two projects: diverged %v, refs %d", row.eco.Diverged, len(row.eco.refs))
	}
	detail := text.Strip(m.renderDetail(row))
	lines := strings.Split(detail, "\n")
	var block []string
	for i, line := range lines {
		if line == "Project versions" {
			for _, l := range lines[i+1:] {
				if strings.TrimSpace(l) == "" {
					break
				}
				block = append(block, strings.Join(strings.Fields(l), " "))
			}
		}
	}
	// A line too long for the panel puts the project name on a row of its
	// own, so compare words.
	want := "web ^4.0.0 installed 4.0.5 api ^4.2.0 installed 4.2.1 (/w/package.json)"
	if got := strings.Join(block, " "); got != want {
		t.Fatalf("Project versions = %q, want %q\n%s", got, want, detail)
	}
	for _, firstOnly := range []string{"\nRequested\n", "\nInstalled\n", "\nDefined in\n", "\nProjects\n"} {
		if strings.Contains(detail, firstOnly) {
			t.Errorf("detail still describes one declaration under %q:\n%s", strings.TrimSpace(firstOnly), detail)
		}
	}

	// At one version, the shared blocks still describe the declaration and
	// the projects are listed with it.
	api.project.Dependencies[0] = behindDependency("hono", "^4.0.0", "4.0.5")
	row = ecoRowNamed(t, m.ecoRows([]*ecoProject{web, api}, true), "hono")
	detail = text.Strip(m.renderDetail(row))
	for _, want := range []string{"Requested\n^4.0.0", "Installed\n4.0.5", "Project versions\n"} {
		if !strings.Contains(detail, want) {
			t.Errorf("detail lacks %q:\n%s", want, detail)
		}
	}
}

// The adapter's notes on a declaration show in every ecosystem's detail,
// for a row of one declaration only.
func TestDetailShowsAdapterNotes(t *testing.T) {
	m := detailTestApp(t)
	dep := behindDependency("hono", "^4.0.0", "4.0.5")
	dep.Notes = []ecosystem.Note{{Label: "Override", Text: "overrides the version the workspace sets"}}
	web := detailTestProject("web", "/w/web", dep)
	row := ecoRowNamed(t, m.ecoRows([]*ecoProject{web}, false), "hono")
	if detail := text.Strip(m.renderDetail(row)); !strings.Contains(detail, "Override\noverrides the version the workspace sets") {
		t.Fatalf("note is not shown:\n%s", detail)
	}

	api := detailTestProject("api", "/w/api", behindDependency("hono", "^4.2.0", "4.2.1"))
	row = ecoRowNamed(t, m.ecoRows([]*ecoProject{web, api}, true), "hono")
	if detail := text.Strip(m.renderDetail(row)); strings.Contains(detail, "Override") {
		t.Fatalf("a merged row shows the first declaration's note:\n%s", detail)
	}
}

// NuGet rows come from the adapter like every other ecosystem's: a version
// the frameworks cannot use is Offer.Skipped and what a writes, with the
// change it makes.
func TestNuGetModelRowCarriesTheSkippedVersion(t *testing.T) {
	m, _, _ := newActionTestApp(t, `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0" PrivateAssets="all"/></ItemGroup></Project>`)
	m.selectPackageByName("A")
	row := selectedRow(m)
	mr := row.model()
	if mr.Ecosystem != ecosystem.NuGet || mr.Name != "A" || len(mr.Refs) != 1 || mr.Dep.Spec != "1.0.0" {
		t.Fatalf("converted row = %+v", mr)
	}
	if len(mr.Dep.Notes) != 1 || mr.Dep.Notes[0].Label != "Private assets" || mr.Dep.Notes[0].Text != "all" {
		t.Fatalf("notes = %+v", mr.Dep.Notes)
	}
	// The fixture's 3.0.0 needs net9.0; 2.0.0 runs on net8.0.
	o := mr.Offer
	if o.Skipped != "3.0.0" || mr.Stable != "3.0.0" || o.LatestCompat != ecosystem.Incompatible {
		t.Errorf("skipped %q, stable %q, latest compat %v; want 3.0.0 skipped", o.Skipped, mr.Stable, o.LatestCompat)
	}
	if o.Update != "2.0.0" || o.UpdateChange != ecosystem.ChangeMajor || mr.Current != "1.0.0" {
		t.Errorf("update %q (%v) from %q; want 2.0.0, major, from 1.0.0", o.Update, o.UpdateChange, mr.Current)
	}
	detail := strings.Join(strings.Fields(text.Strip(m.renderDetail(row))), " ")
	if !strings.Contains(detail, "Newer version not offered 3.0.0 is not usable by every target framework of the affected projects. v shows the versions this project can use.") {
		t.Errorf("detail does not explain the skipped version: %s", detail)
	}
}

// The line under a merged row's name names every project that declares the
// package, and every kind of declaration, not only the first project's; it
// counts the projects when their names do not fit on one line.
func TestMergedRowHeaderNamesEveryProject(t *testing.T) {
	m := detailTestApp(t)
	prod := behindDependency("hono", "^4.0.0", "4.0.5")
	prod.Kind = "dependencies"
	web := detailTestProject("web", "/w/web", prod)
	dev := behindDependency("hono", "^4.0.0", "4.0.5")
	dev.Kind = "devDependencies"
	api := detailTestProject("api", "/w/api", dev)

	row := ecoRowNamed(t, m.ecoRows([]*ecoProject{web, api}, true), "hono")
	if len(row.eco.refs) != 2 {
		t.Fatalf("row merges %d declarations, want 2", len(row.eco.refs))
	}
	if got, want := m.ecoDetailWhere(row.eco, 60), "npm · web, api · dependencies, devDependencies"; got != want {
		t.Errorf("header = %q, want %q", got, want)
	}
	if got, want := m.ecoDetailWhere(row.eco, 7), "npm · 2 projects · dependencies, devDependencies"; got != want {
		t.Errorf("narrow header = %q, want %q", got, want)
	}
}

// On a merged row, the Updating text names every request u rewrites and
// every lockfile that comes along, and Lockfile behind names the
// declarations whose lockfile is behind, not the first project's.
func TestMergedRowUpdatingAndLockfileBehindDescribeEveryDeclaration(t *testing.T) {
	m := detailTestApp(t)
	declared := func(dir, spec string) ecosystem.Dependency {
		dep := behindDependency("hono", spec, "4.0.5")
		dep.VersionOwner = dir + "/package.json"
		return dep
	}
	web := detailTestProject("web", "/w/web", declared("/w/web", "^4.0.0"))
	api := detailTestProject("api", "/w/api", declared("/w/api", "^4.2.0"))
	row := ecoRowNamed(t, m.ecoRows([]*ecoProject{web, api}, true), "hono")
	if len(row.eco.refs) != 2 || !row.eco.LockBehind {
		t.Fatalf("row merges %d declarations, lockfile behind %v", len(row.eco.refs), row.eco.LockBehind)
	}
	detail := strings.Join(strings.Fields(text.Strip(m.renderDetail(row))), " ")
	for _, want := range []string{
		"Press u to rewrite ^4.0.0 and ^4.2.0 to ^4.13.23 in 2 files:",
		"lockfiles.",
		"api's package-lock.json still has 4.0.5, older than the requested ^4.2.0.",
	} {
		if !strings.Contains(detail, want) {
			t.Errorf("detail lacks %q:\n%s", want, detail)
		}
	}
	for _, firstOnly := range []string{"rewrite ^4.0.0 to", "^4.0.0. Press r", "to update package-lock.json"} {
		if strings.Contains(detail, firstOnly) {
			t.Errorf("detail describes the first declaration only (%q):\n%s", firstOnly, detail)
		}
	}

	// Both lockfiles behind: each is named, with one way to update them.
	web = detailTestProject("web", "/w/web", declared("/w/web", "^4.1.0"))
	row = ecoRowNamed(t, m.ecoRows([]*ecoProject{web, api}, true), "hono")
	detail = strings.Join(strings.Fields(text.Strip(m.renderDetail(row))), " ")
	for _, want := range []string{
		"web's package-lock.json still has 4.0.5, older than the requested ^4.1.0.",
		"api's package-lock.json still has 4.0.5, older than the requested ^4.2.0.",
	} {
		if !strings.Contains(detail, want) {
			t.Errorf("detail lacks %q:\n%s", want, detail)
		}
	}
}

func TestRewriteWords(t *testing.T) {
	for _, test := range []struct {
		rewrites []specRewrite
		want     string
	}{
		{[]specRewrite{{"^1.0.0", "^2.0.0"}}, "^1.0.0 to ^2.0.0"},
		{[]specRewrite{{"^1.0.0", "^2.0.0"}, {"~1.1.0", "^2.0.0"}}, "^1.0.0 and ~1.1.0 to ^2.0.0"},
		{[]specRewrite{{"1.0.0", "2.0.0"}, {"^1.0.0", "^2.0.0"}}, "1.0.0 to 2.0.0 and ^1.0.0 to ^2.0.0"},
		{[]specRewrite{{"1", "4"}, {"2", "4"}, {"3", "4"}, {"5", "4"}}, "4 requests to 4"},
		{[]specRewrite{{"1", "4"}, {"2", "5"}, {"3", "4"}}, "3 requests"},
	} {
		if got := rewriteWords(test.rewrites); got != test.want {
			t.Errorf("rewriteWords(%v) = %q, want %q", test.rewrites, got, test.want)
		}
	}
}
