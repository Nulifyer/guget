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
	for i := range deps {
		if deps[i].VersionOwner == "" { // as the adapters set it
			deps[i].VersionOwner = p.project.Manifest
		}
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

	m.eco.projects = []*ecoProject{web, api}
	row := ecoRowNamed(t, m.ecoRows(m.eco.projects, true), "hono")
	if !row.eco.Diverged || len(row.eco.refs) != 2 {
		t.Fatalf("row is not a diverged merge of two projects: diverged %v, refs %d", row.eco.Diverged, len(row.eco.refs))
	}
	m.detail.vp.SetWidth(60)
	detail := strings.Join(strings.Fields(text.Strip(m.renderDetail(row))), " ")
	if want := "web ^4.0.0 → ^4.13.23 at 4.0.5 package.json ^4.2.0 → ^4.13.23 at 4.2.1 api"; !strings.Contains(detail, want) {
		t.Fatalf("detail lacks %q:\n%s", want, detail)
	}

	// At one version, the projects still have a row each.
	api.project.Dependencies[0] = behindDependency("hono", "^4.0.0", "4.0.5")
	api.project.Dependencies[0].VersionOwner = api.project.Manifest
	row = ecoRowNamed(t, m.ecoRows([]*ecoProject{web, api}, true), "hono")
	detail = strings.Join(strings.Fields(text.Strip(m.renderDetail(row))), " ")
	if want := "web ^4.0.0 → ^4.13.23 at 4.0.5 api ^4.0.0 → ^4.13.23 at 4.0.5"; !strings.Contains(detail, want) {
		t.Errorf("detail lacks %q:\n%s", want, detail)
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
	if detail := text.Strip(m.renderDetail(row)); !strings.Contains(strings.Join(strings.Fields(detail), " "), "Override overrides the version the workspace sets") {
		t.Fatalf("note is not shown:\n%s", detail)
	}

	api := detailTestProject("api", "/w/api", behindDependency("hono", "^4.2.0", "4.2.1"))
	row = ecoRowNamed(t, m.ecoRows([]*ecoProject{web, api}, true), "hono")
	if detail := text.Strip(m.renderDetail(row)); strings.Contains(detail, "Override") {
		t.Fatalf("a merged row shows the first declaration's note:\n%s", detail)
	}
}

// NuGet rows come from the adapter like every other ecosystem's: a version
// the frameworks cannot use is Offer.Skipped and the latest stable, with the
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
	if !strings.Contains(detail, "v 3.0.0 major ! not net8.0") {
		t.Errorf("detail does not explain the skipped version: %s", detail)
	}
}

// The line under a merged row's name names every project that declares the
// package, or counts them when their names do not fit on one line, and says
// what the package is for when that is the same in all of them.
func TestMergedRowHeaderNamesEveryProject(t *testing.T) {
	m := detailTestApp(t)
	prod := behindDependency("hono", "^4.0.0", "4.0.5")
	web := detailTestProject("web", "/w/web", prod)
	dev := behindDependency("hono", "^4.0.0", "4.0.5")
	dev.Role = ecosystem.RoleDev
	api := detailTestProject("api", "/w/api", dev)

	m.eco.projects = []*ecoProject{web, api}
	row := ecoRowNamed(t, m.ecoRows(m.eco.projects, true), "hono")
	if len(row.eco.refs) != 2 {
		t.Fatalf("row merges %d declarations, want 2", len(row.eco.refs))
	}
	if got, want := ecoDetailWhere(row.eco, 60), "web, api"; got != want {
		t.Errorf("where = %q, want %q", got, want)
	}
	if got, want := ecoDetailWhere(row.eco, 7), "2 projects"; got != want {
		t.Errorf("narrow = %q, want %q", got, want)
	}
	web.project.Dependencies[0].Role = ecosystem.RoleDev
	row = ecoRowNamed(t, m.ecoRows([]*ecoProject{web, api}, true), "hono")
	if got, want := ecoDetailWhere(row.eco, 60), "web, api · dev"; got != want {
		t.Errorf("both dev = %q, want %q", got, want)
	}
}

// On a merged row, the files table has every request u rewrites, the
// lockfile versions that are behind, and the lockfiles that come along.
func TestMergedRowFilesDescribeEveryDeclaration(t *testing.T) {
	m := detailTestApp(t)
	declared := func(dir, spec string) ecosystem.Dependency {
		dep := behindDependency("hono", spec, "4.0.5")
		dep.VersionOwner = dir + "/package.json"
		return dep
	}
	web := detailTestProject("web", "/w/web", declared("/w/web", "^4.0.0"))
	api := detailTestProject("api", "/w/api", declared("/w/api", "^4.2.0"))
	m.eco.projects = []*ecoProject{web, api}
	row := ecoRowNamed(t, m.ecoRows(m.eco.projects, true), "hono")
	if len(row.eco.refs) != 2 || !row.eco.LockBehind {
		t.Fatalf("row merges %d declarations, lockfile behind %v", len(row.eco.refs), row.eco.LockBehind)
	}
	m.detail.vp.SetWidth(70)
	detail := strings.Join(strings.Fields(text.Strip(m.renderDetail(row))), " ")
	for _, want := range []string{
		"web ^4.0.0 → ^4.13.23 at 4.0.5",
		"api ^4.2.0 → ^4.13.23 lock 4.0.5",
		"2 lockfiles then",
	} {
		if !strings.Contains(detail, want) {
			t.Errorf("detail lacks %q:\n%s", want, detail)
		}
	}
}
