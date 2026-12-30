package model_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/cargo"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/ecosystem/pypi"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/updates"
)

// fakeAdapter is an adapter with real version rules and nothing else: Build
// only reads Versioning and Info.
type fakeAdapter struct {
	id   ecosystem.ID
	v    ecosystem.Versioning
	info ecosystem.Info
}

func (a fakeAdapter) ID() ecosystem.ID                       { return a.id }
func (a fakeAdapter) Wants(string) bool                      { return false }
func (a fakeAdapter) Info() ecosystem.Info                   { return a.info }
func (a fakeAdapter) Versioning() ecosystem.Versioning       { return a.v }
func (a fakeAdapter) PackageURL(ecosystem.Dependency) string { return "" }
func (a fakeAdapter) Load(string, []string) ([]ecosystem.Project, []string) {
	return nil, nil
}
func (a fakeAdapter) Assess(context.Context, []ecosystem.Project, func(int, int, ecosystem.Assessment)) {
}
func (a fakeAdapter) UpdateVersion(context.Context, []edit.Change, ecosystem.Project, int, string) (ecosystem.Update, error) {
	return ecosystem.Update{}, nil
}

var (
	npmAdapter   = fakeAdapter{id: ecosystem.NPM, v: npm.Versioning{}, info: ecosystem.Info{Registries: map[string]string{"registry.npmjs.org": "npmjs"}}}
	cargoAdapter = fakeAdapter{id: ecosystem.Cargo, v: cargo.Versioning{}}
	pypiAdapter  = fakeAdapter{id: ecosystem.PyPI, v: pypi.Versioning{}}
	nugetAdapter = fakeAdapter{id: ecosystem.NuGet, v: nugetversion.Versioning{}, info: ecosystem.Info{UpdatePastSpec: true}}
)

const npmjs = "https://registry.npmjs.org/"

// versions builds a list, newest first, from versions in any order: a "~x"
// suffix marks one the project's platforms cannot use, "!" one unlisted.
func versions(v ecosystem.Versioning, specs ...string) []ecosystem.PublishedVersion {
	var out []ecosystem.PublishedVersion
	for _, spec := range specs {
		var p ecosystem.PublishedVersion
		spec, p.Unlisted = strings.CutSuffix(spec, "!")
		version, incompatible := strings.CutSuffix(spec, "~x")
		if incompatible {
			p.Compat = ecosystem.Incompatible
		}
		p.Version, p.Prerelease = version, v.Prerelease(version)
		out = append(out, p)
	}
	slices.SortStableFunc(out, func(a, b ecosystem.PublishedVersion) int {
		c, _ := v.Compare(b.Version, a.Version)
		return c
	})
	return out
}

func dep(name, spec, resolved, source string) ecosystem.Dependency {
	return ecosystem.Dependency{Name: name, Spec: spec, EffectiveSpec: spec, Resolved: resolved, Source: source,
		Edit: ecosystem.EditSupport{Supported: true}}
}

func project(a fakeAdapter, name string, deps ...ecosystem.Dependency) *model.Project {
	return &model.Project{
		Project: ecosystem.Project{Ecosystem: a.id, Name: name, Manifest: "/w/" + name + "/manifest", Dependencies: deps},
		Adapter: a,
	}
}

func rowNamed(t *testing.T, rows []model.Row, name string) model.Row {
	t.Helper()
	for _, r := range rows {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("no row %q in %d rows", name, len(rows))
	return model.Row{}
}

func TestBuildNPMProjectRows(t *testing.T) {
	v := npm.Versioning{}
	p := project(npmAdapter, "web",
		dep("react", "^18.2.0", "18.2.0", npmjs),
		dep("lodash", "4.17.20", "4.17.20", npmjs),
		dep("@golden/core", "^1.0.0", "", ""),
		dep("axios", "~0.21.1", "0.21.1", npmjs),
		dep("left-pad", "^1.1.0", "1.1.3", npmjs),
	)
	p.Assessments = []ecosystem.Assessment{
		{Versions: versions(v, "18.2.0", "18.3.1", "19.0.0"), Source: npmjs},
		{Versions: versions(v, "4.17.20", "4.17.21")},
		{},
		{Versions: versions(v, "0.21.1", "0.21.4", "1.7.0"), Advisories: []ecosystem.Advisory{{ID: "GHSA-1", Range: "<0.21.2"}}},
		{Versions: versions(v, "1.1.3", "1.3.0"), Deprecated: "use String.prototype.padStart()"},
	}
	rows := model.Build(&model.Workspace{Projects: []*model.Project{p}}, model.View{Project: p}, updates.CompatibleStable)
	if len(rows) != 5 {
		t.Fatalf("rows = %d, want one per dependency", len(rows))
	}

	react := rowNamed(t, rows, "react")
	if react.Current != "18.2.0" || react.Target != "18.3.1" || react.Update != "18.3.1" || react.Stable != "19.0.0" || react.Status() != model.StatusLatest {
		t.Errorf("react: current %q target %q update %q stable %q status %s", react.Current, react.Target, react.Update, react.Stable, react.Status())
	}
	if react.Source != "npmjs" || react.State != model.Assessed || react.Ecosystem != ecosystem.NPM {
		t.Errorf("react: source %q state %d ecosystem %q", react.Source, react.State, react.Ecosystem)
	}
	// An exact version: only the latest stable is newer, outside the spec.
	lodash := rowNamed(t, rows, "lodash")
	if lodash.Target != "4.17.20" || lodash.Update != "" || lodash.Stable != "4.17.21" || lodash.Status() != model.StatusLatest {
		t.Errorf("lodash: target %q update %q stable %q status %s", lodash.Target, lodash.Update, lodash.Stable, lodash.Status())
	}
	if !lodash.OffersUpdate() || lodash.UpdateTo() != "" {
		t.Errorf("lodash: offers %v, u %q", lodash.OffersUpdate(), lodash.UpdateTo())
	}
	core := rowNamed(t, rows, "@golden/core")
	if core.State != model.Local || core.Source != "-" || core.Status() != model.StatusNothingToCompare {
		t.Errorf("workspace link: state %d source %q status %s", core.State, core.Source, core.Status())
	}
	if axios := rowNamed(t, rows, "axios"); axios.Status() != model.StatusVulnerable || axios.Update != "0.21.4" {
		t.Errorf("axios: status %s update %q", axios.Status(), axios.Update)
	}
	// Under the single precedence an update outranks a deprecation.
	if pad := rowNamed(t, rows, "left-pad"); pad.Status() != model.StatusUpdate || pad.Deprecated == "" {
		t.Errorf("left-pad: status %s deprecated %q", pad.Status(), pad.Deprecated)
	}
}

func TestBuildLoadingFailedAndStale(t *testing.T) {
	v := npm.Versioning{}
	p := project(npmAdapter, "web",
		dep("a", "^1.0.0", "1.0.0", npmjs),
		dep("b", "^1.0.0", "1.0.0", npmjs),
		dep("c", "^1.0.0", "1.0.0", npmjs),
	)
	p.Assessments = []ecosystem.Assessment{
		{Err: "a: registry said 500"},
		{Versions: versions(v, "1.0.0", "1.1.0")},
	}
	p.Held = []int{0, 0, 3}
	rows := model.Build(&model.Workspace{Projects: []*model.Project{p}}, model.View{Project: p}, "")
	if a := rows[0]; a.State != model.Failed || a.Problem != "a: registry said 500" || a.Status() != model.StatusFailed || a.Update != "" {
		t.Errorf("a: state %d problem %q status %s update %q", a.State, a.Problem, a.Status(), a.Update)
	}
	if c := rows[2]; c.State != model.Loading || c.Status() != model.StatusLoading || c.Held != 3 || c.Rank() != 2 {
		t.Errorf("c: state %d status %s held %d rank %d", c.State, c.Status(), c.Held, c.Rank())
	}
	// A carried-over assessment that no longer fits loads again.
	p.Stale = []bool{false, true}
	if b := model.Build(&model.Workspace{Projects: []*model.Project{p}}, model.View{Project: p}, "")[1]; b.State != model.Loading || b.Assessment != nil {
		t.Errorf("stale b: state %d assessment %v", b.State, b.Assessment)
	}
}

func TestBuildCargoPinAndPolicy(t *testing.T) {
	v := cargo.Versioning{}
	pin := dep("regex", "=1.5.4", "1.5.4", "https://github.com/rust-lang/crates.io-index")
	pin.Pinned = true
	p := project(cargoAdapter, "util", pin, dep("rand", "0.7", "0.7.3", "https://github.com/rust-lang/crates.io-index"))
	p.Assessments = []ecosystem.Assessment{
		{Versions: versions(v, "1.5.4", "1.10.0")},
		{Versions: versions(v, "0.7.3", "0.8.5")},
	}
	rows := model.Build(&model.Workspace{Projects: []*model.Project{p}}, model.View{Project: p}, updates.CompatibleStable)
	// A pin's spec does not limit u: moving it is a deliberate choice.
	if r := rows[0]; r.Update != "1.10.0" || r.Status() != model.StatusUpdate {
		t.Errorf("regex: update %q status %s", r.Update, r.Status())
	}
	if r := rows[1]; r.Update != "" || r.Target != "0.7.3" || r.Stable != "0.8.5" || r.Status() != model.StatusLatest {
		t.Errorf("rand: update %q stable %q status %s", r.Update, r.Stable, r.Status())
	}
	// The project's own policy wins over Build's: under stable u writes
	// the latest.
	p.Policy = updates.Stable
	if r := model.Build(&model.Workspace{Projects: []*model.Project{p}}, model.View{Project: p}, updates.CompatibleStable)[1]; r.Update != "0.8.5" {
		t.Errorf("rand under stable: update %q, want 0.8.5", r.Update)
	}
}

// TestBuildPinUnderConstraints checks that u moves a pin only within the
// constraints a pip constraints file puts on it, as the edit refuses
// anything else; the latest stable version is still shown.
func TestBuildPinUnderConstraints(t *testing.T) {
	pin := dep("flask", "==2.0.0", "2.0.0", "https://pypi.org/simple/")
	pin.Pinned, pin.EffectiveSpec, pin.Constraints = true, "==2.0.0,<2.3", "<2.3"
	p := project(pypiAdapter, "app", pin)
	p.Assessments = []ecosystem.Assessment{{Versions: versions(pypi.Versioning{}, "2.0.0", "2.2.5", "2.3.0", "3.0.0")}}
	r := model.Build(&model.Workspace{Projects: []*model.Project{p}}, model.View{Project: p}, updates.CompatibleStable)[0]
	if r.Update != "2.2.5" || r.Stable != "3.0.0" {
		t.Errorf("flask: update %q stable %q, want 2.2.5 and 3.0.0", r.Update, r.Stable)
	}
}

func TestBuildLockfileBehind(t *testing.T) {
	v := pypi.Versioning{}
	d := dep("pkg", ">=2.5", "2.0", "https://pypi.org/simple/")
	p := project(pypiAdapter, "app", d)
	p.Assessments = []ecosystem.Assessment{{Versions: versions(v, "2.0", "2.5", "2.6")}}
	installed := []ecosystem.Advisory{{ID: "PYSEC-1"}}
	p.InstalledAdvisories = [][]ecosystem.Advisory{installed}
	r := model.Build(&model.Workspace{Projects: []*model.Project{p}}, model.View{Project: p}, "")[0]
	if !r.LockBehind || r.Current != "2.5" || len(r.InstalledAdvisories) != 1 || r.Update != "2.6" {
		t.Errorf("behind %v current %q installed %v update %q", r.LockBehind, r.Current, r.InstalledAdvisories, r.Update)
	}
	if requested, behind := model.LockBehind(d, v); !behind || requested != "2.5" {
		t.Errorf("LockBehind = %q, %v", requested, behind)
	}
}

// TestIncompatibleOnlyNewerShowsCurrent: a newer version the project's
// platforms cannot use is not an update; the offer says why.
func TestIncompatibleOnlyNewerShowsCurrent(t *testing.T) {
	v := pypi.Versioning{}
	p := project(pypiAdapter, "app", dep("pkg", ">=2.0", "2.0", "https://pypi.org/simple/"))
	p.Assessments = []ecosystem.Assessment{{Versions: versions(v, "2.0", "3.0~x")}}
	r := model.Build(&model.Workspace{Projects: []*model.Project{p}}, model.View{Project: p}, "")[0]
	if r.Update != "" || r.Stable != "3.0" || r.Offer.Skipped != "3.0" || r.OffersUpdate() || r.Status() != model.StatusCurrent {
		t.Errorf("update %q stable %q skipped %q offers %v status %s", r.Update, r.Stable, r.Offer.Skipped, r.OffersUpdate(), r.Status())
	}
}

func TestBuildUnusableInstall(t *testing.T) {
	v := pypi.Versioning{}
	p := project(pypiAdapter, "app", dep("pkg", "==2.0", "2.0", "https://pypi.org/simple/"))
	p.Assessments = []ecosystem.Assessment{{Versions: versions(v, "2.0~x")}}
	r := model.Build(&model.Workspace{Projects: []*model.Project{p}}, model.View{Project: p}, "")[0]
	want := []model.Unusable{{Version: "2.0", Project: "/w/app/manifest"}}
	if !slices.Equal(r.Unusable, want) || r.Status() != model.StatusUnusable {
		t.Errorf("unusable %v status %s", r.Unusable, r.Status())
	}
}

// An installed version the package manager installs with only a warning
// (npm's engines.node) is listed apart and keeps the row's status.
func TestBuildWarnOnlyInstall(t *testing.T) {
	v := pypi.Versioning{}
	p := project(pypiAdapter, "app", dep("pkg", "==2.0", "2.0", "https://pypi.org/simple/"))
	vs := versions(v, "2.0~x")
	vs[0].WarnOnly, vs[0].Reason = true, "2.0 needs more."
	p.Assessments = []ecosystem.Assessment{{Versions: vs}}
	r := model.Build(&model.Workspace{Projects: []*model.Project{p}}, model.View{Project: p}, "")[0]
	want := []model.Unusable{{Version: "2.0", Project: "/w/app/manifest", Reason: "2.0 needs more."}}
	if len(r.Unusable) != 0 || !slices.Equal(r.InstalledWarnings, want) || r.Status() != model.StatusCurrent {
		t.Errorf("unusable %v warnings %v status %s", r.Unusable, r.InstalledWarnings, r.Status())
	}
}

// A version in use that no source lists, newer than every listed one (a
// typo such as 99.0.0), is unchecked, not current. A floor that was never
// published itself, older than a listed version, is not.
func TestBuildUnlistedVersionIsNotCurrent(t *testing.T) {
	v := pypi.Versioning{}
	cases := []struct {
		spec, resolved, unlisted string
		status                   model.Status
	}{
		{"==99.0.0", "", "99.0.0", model.StatusUnchecked},
		{">=2.1", "", "", model.StatusUpdate},
		{"==8.4.0", "8.4.0", "", model.StatusCurrent},
	}
	for _, tc := range cases {
		p := project(pypiAdapter, "app", dep("polly", tc.spec, tc.resolved, "https://pypi.org/simple/"))
		p.Assessments = []ecosystem.Assessment{{Versions: versions(v, "8.4.0", "2.1.3", "1.0")}}
		r := model.Build(&model.Workspace{Projects: []*model.Project{p}}, model.View{Project: p}, "")[0]
		if r.Unlisted != tc.unlisted || r.Status() != tc.status {
			t.Errorf("%s: unlisted %q status %s, want %q %s", tc.spec, r.Unlisted, r.Status(), tc.unlisted, tc.status)
		}
	}
}

func TestBuildVendoredUnchecked(t *testing.T) {
	vendored := ecosystem.Dependency{Name: "jquery", Role: ecosystem.RoleVendored, Source: "vendored"}
	p := project(npmAdapter, "site", vendored)
	p.Assessments = []ecosystem.Assessment{{Err: "not found", Source: "https://registry.npmjs.org/"}}
	r := model.Build(&model.Workspace{Projects: []*model.Project{p}}, model.View{Project: p}, "")[0]
	if r.State != model.Unchecked || !strings.Contains(r.Unchecked, "No package on registry.npmjs.org is named jquery") || r.Status() != model.StatusUnchecked || r.Source != "vendored" {
		t.Errorf("state %d unchecked %q status %s source %q", r.State, r.Unchecked, r.Status(), r.Source)
	}
	// Without the registry the adapter asked, no registry is named.
	p.Assessments = []ecosystem.Assessment{{Err: "not found"}}
	r = model.Build(&model.Workspace{Projects: []*model.Project{p}}, model.View{Project: p}, "")[0]
	if !strings.Contains(r.Unchecked, "No registry has a package named jquery") {
		t.Errorf("unchecked %q", r.Unchecked)
	}
}

func TestAllProjectsMergesByName(t *testing.T) {
	v := npm.Versioning{}
	list := versions(v, "4.17.19", "4.17.20", "4.17.21")
	web := project(npmAdapter, "web", dep("lodash", "4.17.20", "4.17.20", npmjs), dep("react", "^18.2.0", "18.2.0", npmjs))
	web.Assessments = []ecosystem.Assessment{{Versions: list}, {Versions: versions(v, "18.2.0")}}
	core := project(npmAdapter, "core", dep("lodash", "^4.17.19", "4.17.21", npmjs))
	core.Assessments = []ecosystem.Assessment{{Versions: list}}
	files := project(npmAdapter, "files", ecosystem.Dependency{Name: "lodash", Role: ecosystem.RoleVendored, Resolved: "4.17.20", Source: "vendored"})
	files.Assessments = []ecosystem.Assessment{{Versions: list}}
	crate := project(cargoAdapter, "app", dep("lodash", "1", "1.0.0", "https://github.com/rust-lang/crates.io-index"))
	crate.Assessments = []ecosystem.Assessment{{Versions: versions(cargo.Versioning{}, "1.0.0")}}
	ws := &model.Workspace{Projects: []*model.Project{web, core, files, crate}}

	rows := model.Build(ws, model.View{Ecosystem: ecosystem.NPM}, "")
	// lodash merged across web and core, the vendored copy on its own, and
	// react; the Cargo crate of the same name is another ecosystem's.
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3", len(rows))
	}
	merged := rows[0]
	if merged.Name != "lodash" || len(merged.Refs) != 2 || !merged.Diverged || merged.Current != "4.17.20" || merged.Newest != "4.17.21" {
		t.Fatalf("merged: name %q refs %d diverged %v current %q newest %q", merged.Name, len(merged.Refs), merged.Diverged, merged.Current, merged.Newest)
	}
	// u would move web's exact 4.17.20 past its spec and nothing is newer
	// than core's 4.17.21: no update, only a newer latest stable for web.
	if merged.Update != "" || merged.Offer.LatestUpdate != "4.17.21" {
		t.Errorf("merged: update %q latest update %q", merged.Update, merged.Offer.LatestUpdate)
	}
	if rows[1].Name != "react" || rows[2].Dep.Role != ecosystem.RoleVendored {
		t.Errorf("rows: %q, %q (%s)", rows[1].Name, rows[2].Name, rows[2].Dep.Role)
	}
	if all := model.Build(ws, model.View{}, ""); len(all) != 4 {
		t.Errorf("every ecosystem: %d rows, want 4", len(all))
	}
}

// TestMergedRowIntersectsVersions: an All Projects row takes only a version
// every project's list has and every project can use.
func TestMergedRowIntersectsVersions(t *testing.T) {
	v := pypi.Versioning{}
	d := dep("pkg", ">=2.0", "2.0", "https://pypi.org/simple/")
	modern := project(pypiAdapter, "modern", d)
	modern.Assessments = []ecosystem.Assessment{{Versions: versions(v, "3.1", "3.0", "2.6", "2.5", "2.0")}}
	legacy := project(pypiAdapter, "legacy", d)
	legacy.Assessments = []ecosystem.Assessment{{Versions: versions(v, "3.0", "2.6~x", "2.5", "2.0")}}
	rows := model.Build(&model.Workspace{Projects: []*model.Project{modern, legacy}}, model.View{}, "")
	if len(rows) != 1 || rows[0].Diverged {
		t.Fatalf("rows = %d (diverged %v), want one row at one version", len(rows), len(rows) == 1 && rows[0].Diverged)
	}
	if r := rows[0]; r.Offer.Update != "3.0" || r.Offer.Latest != "3.0" || r.Offer.UpdateChange != ecosystem.ChangeMajor {
		t.Errorf("offer update %q latest %q change %s; want 3.0, 3.0, major", r.Offer.Update, r.Offer.Latest, r.Offer.UpdateChange)
	}
	// u gives each project its own newest version: modern's list has 3.1.
	if r := rows[0]; r.Update != "3.1" || !slices.Equal(r.RefUpdates, []string{"3.1", "3.0"}) || r.UpdateChange != ecosystem.ChangeMajor {
		t.Errorf("update %q per project %q change %s; want 3.1, [3.1 3.0], major", r.Update, r.RefUpdates, r.UpdateChange)
	}
	// Python names compare as PEP 503 does.
	other := project(pypiAdapter, "other", dep("Pkg_Name", ">=1", "1.0", "https://pypi.org/simple/"))
	again := project(pypiAdapter, "again", dep("pkg.name", ">=1", "1.0", "https://pypi.org/simple/"))
	if rows := model.Build(&model.Workspace{Projects: []*model.Project{other, again}}, model.View{}, ""); len(rows) != 1 {
		t.Errorf("Pkg_Name and pkg.name: %d rows, want 1", len(rows))
	}
	// Lists that share no version offer each project its own newest one.
	apart := project(pypiAdapter, "apart", d)
	apart.Assessments = []ecosystem.Assessment{{Versions: versions(v, "9.0")}}
	r := model.Build(&model.Workspace{Projects: []*model.Project{modern, apart}}, model.View{}, "")[0]
	if r.State != model.NoCommonVersion || r.Status() != model.StatusUpdate || !slices.Equal(r.RefUpdates, []string{"3.1", "9.0"}) {
		t.Errorf("no common version: state %d status %s per project %q", r.State, r.Status(), r.RefUpdates)
	}
	// With nothing newer in any of them, there is nothing to offer.
	apart.Assessments = []ecosystem.Assessment{{Versions: versions(v, "1.0")}}
	modern.Assessments = []ecosystem.Assessment{{Versions: versions(v, "2.0")}}
	r = model.Build(&model.Workspace{Projects: []*model.Project{modern, apart}}, model.View{}, "")[0]
	if r.State != model.NoCommonVersion || r.Update != "" || r.Status() != model.StatusUnchecked {
		t.Errorf("a version no source lists: state %d update %q status %s", r.State, r.Update, r.Status())
	}
	older := project(pypiAdapter, "older", dep("pkg", ">=1.0", "1.0", "https://pypi.org/simple/"))
	for _, c := range []struct {
		listed []ecosystem.PublishedVersion
		want   model.Status
	}{{versions(v, "1.0"), model.StatusCurrent}, {nil, model.StatusUnchecked}} {
		older.Assessments = []ecosystem.Assessment{{Versions: c.listed}}
		r = model.Build(&model.Workspace{Projects: []*model.Project{modern, older}}, model.View{}, "")[0]
		if r.State != model.NoCommonVersion || r.Update != "" || r.Status() != c.want {
			t.Errorf("%d listed: state %d update %q status %s, want %s", len(c.listed), r.State, r.Update, r.Status(), c.want)
		}
	}
}

// TestMergedRowGivesEachProjectItsOwnTarget: in All Projects, a NuGet
// package whose projects target different frameworks has no one version
// u can write into all of them. u gives each project its own newest
// usable version, so the row offers an update while any project has one.
func TestMergedRowGivesEachProjectItsOwnTarget(t *testing.T) {
	v := nugetversion.Versioning{}
	const nugetOrg = "https://api.nuget.org/v3/index.json"
	api := project(nugetAdapter, "Shop.Api", dep("Microsoft.EntityFrameworkCore.Sqlite", "8.0.2", "8.0.2", nugetOrg))
	api.Assessments = []ecosystem.Assessment{{Versions: versions(v, "6.0.0", "7.0.20", "8.0.2", "9.0.23", "11.0.0~x")}}
	tests := project(nugetAdapter, "Shop.Api.Tests", dep("Microsoft.EntityFrameworkCore.Sqlite", "6.0.0", "6.0.0", nugetOrg))
	tests.Assessments = []ecosystem.Assessment{{Versions: versions(v, "6.0.0", "7.0.20", "8.0.2~x", "9.0.23~x", "11.0.0~x")}}
	rows := model.Build(&model.Workspace{Projects: []*model.Project{api, tests}}, model.View{}, "")
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	r := rows[0]
	if !slices.Equal(r.RefUpdates, []string{"9.0.23", "7.0.20"}) {
		t.Errorf("per project = %q, want [9.0.23 7.0.20]", r.RefUpdates)
	}
	if r.Update != "9.0.23" || r.Target != "9.0.23" || r.UpdateTo() != "9.0.23" {
		t.Errorf("update %q target %q u %q, want 9.0.23", r.Update, r.Target, r.UpdateTo())
	}
	if r.UpdateChange != ecosystem.ChangeMajor {
		t.Errorf("change = %s, want major", r.UpdateChange)
	}
	if s := r.Status(); s == model.StatusCurrent {
		t.Errorf("status = %s, want an update", s)
	}
	if r.RefUpdate(0) != "9.0.23" || r.RefUpdate(1) != "7.0.20" {
		t.Errorf("RefUpdate = %q, %q", r.RefUpdate(0), r.RefUpdate(1))
	}

	// Projects that agree keep one target, and a project already at it
	// gets nothing.
	tests.Assessments = []ecosystem.Assessment{{Versions: versions(v, "6.0.0", "7.0.20", "8.0.2", "9.0.23", "11.0.0~x")}}
	tests.Dependencies[0] = dep("Microsoft.EntityFrameworkCore.Sqlite", "9.0.23", "9.0.23", nugetOrg)
	r = model.Build(&model.Workspace{Projects: []*model.Project{api, tests}}, model.View{}, "")[0]
	if r.RefUpdates != nil || r.Update != "9.0.23" || r.RefUpdate(0) != "9.0.23" || r.RefUpdate(1) != "" {
		t.Errorf("agreeing: per project %q update %q, RefUpdate %q %q", r.RefUpdates, r.Update, r.RefUpdate(0), r.RefUpdate(1))
	}
}

// TestStatusPrecedence checks each status against the one after it: a row
// meeting both conditions has the earlier status.
func TestStatusPrecedence(t *testing.T) {
	vulnerable := []ecosystem.Advisory{{ID: "GHSA-1"}}
	assessed := func(r model.Row) model.Row {
		r.Dep.Edit.Supported = r.Dep.Edit.Reason == ""
		if r.Dep.Source == "" {
			r.Dep.Source = npmjs
		}
		if r.Current == "" {
			r.Current = "1.0.0"
		}
		if r.Target == "" {
			r.Target = r.Current
		}
		if r.Offer.Latest == "" {
			r.Offer.Latest = r.Target
		}
		return r
	}
	for _, tc := range []struct {
		name string
		row  model.Row
		want model.Status
	}{
		{"loading over vulnerable", model.Row{State: model.Loading, Advisories: vulnerable}, model.StatusLoading},
		{"vulnerable over failed", model.Row{State: model.Failed, Advisories: vulnerable}, model.StatusVulnerable},
		{"failed over update", model.Row{State: model.Failed, Update: "2.0.0"}, model.StatusFailed},
		{"⇑ when a reaches past u", assessed(model.Row{Update: "1.1.0", Stable: "2.0.0"}), model.StatusLatest},
		{"⇑ when guget cannot edit it", assessed(model.Row{Update: "1.1.0", Dep: ecosystem.Dependency{Edit: ecosystem.EditSupport{Reason: "vendored"}}}), model.StatusLatest},
		{"↑ over deprecated", assessed(model.Row{Update: "1.1.0", Deprecated: "gone"}), model.StatusUpdate},
		{"⇑ when only a has a usable version", assessed(model.Row{Stable: "2.0.0"}), model.StatusLatest},
		{"incompatible a is no update", assessed(model.Row{Stable: "2.0.0", Offer: updates.Offer{LatestCompat: ecosystem.Incompatible}}), model.StatusCurrent},
		{"deprecated over unusable", assessed(model.Row{Deprecated: "gone", Unusable: []model.Unusable{{Version: "1.0.0"}}}), model.StatusDeprecated},
		{"unusable over unchecked", assessed(model.Row{State: model.Unchecked, Unusable: []model.Unusable{{Version: "1.0.0"}}}), model.StatusUnusable},
		{"unchecked over nothing to compare", model.Row{State: model.Unchecked}, model.StatusUnchecked},
		{"nothing to compare over no common version", model.Row{State: model.NoCommonVersion}, model.StatusNothingToCompare},
		{"no common version", model.Row{State: model.NoCommonVersion, Current: "1.0.0", Dep: ecosystem.Dependency{Source: npmjs}}, model.StatusUnchecked},
		{"no listed version", model.Row{Current: "1.0.0", Dep: ecosystem.Dependency{Source: npmjs}}, model.StatusUnchecked},
		{"informational advisory only", assessed(model.Row{Advisories: []ecosystem.Advisory{{ID: "RUSTSEC-1", Informational: "unmaintained"}}}), model.StatusCurrent},
		{"current", assessed(model.Row{}), model.StatusCurrent},
	} {
		if got := tc.row.Status(); got != tc.want {
			t.Errorf("%s: status %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestSort(t *testing.T) {
	at := func(day int) time.Time { return time.Date(2026, 1, day, 0, 0, 0, 0, time.UTC) }
	current := model.Row{Name: "a-current", Source: "z", Current: "1.0.0", Target: "1.0.0", Offer: updates.Offer{Latest: "1.0.0"}, Dep: ecosystem.Dependency{Source: npmjs}, CurrentPublished: at(3), TargetPublished: at(1)}
	update := model.Row{Name: "b-update", Source: "y", Current: "1.0.0", Target: "1.1.0", Update: "1.1.0", Dep: ecosystem.Dependency{Source: npmjs}, CurrentPublished: at(1), TargetPublished: at(3)}
	latest := model.Row{Name: "c-latest", Source: "x", Current: "1.0.0", Target: "1.0.0", Stable: "2.0.0", Dep: ecosystem.Dependency{Source: npmjs}, CurrentPublished: at(2), TargetPublished: at(2)}
	vulnerable := model.Row{Name: "d-vulnerable", Source: "x", Advisories: []ecosystem.Advisory{{ID: "GHSA-1"}}}
	held := model.Row{Name: "e-held", State: model.Loading, Held: 1} // was vulnerable
	loading := model.Row{Name: "f-loading", State: model.Loading}
	names := func(rows []model.Row) string {
		var out []string
		for _, r := range rows {
			out = append(out, r.Name)
		}
		return strings.Join(out, " ")
	}
	all := func() []model.Row { return []model.Row{loading, current, held, latest, update, vulnerable} }

	for _, tc := range []struct {
		mode model.SortMode
		asc  bool
		want string
	}{
		// ⇑ and ↑ share a rank, so they keep name order.
		{model.SortStatus, true, "d-vulnerable e-held b-update c-latest a-current f-loading"},
		{model.SortStatus, false, "f-loading a-current c-latest b-update e-held d-vulnerable"},
		{model.SortName, true, "a-current b-update c-latest d-vulnerable e-held f-loading"},
		{model.SortSource, true, "e-held f-loading c-latest d-vulnerable b-update a-current"},
		{model.SortCurrent, true, "d-vulnerable e-held f-loading b-update c-latest a-current"},
		{model.SortAvailable, true, "d-vulnerable e-held f-loading a-current c-latest b-update"},
	} {
		rows := all()
		model.Sort(rows, tc.mode, tc.asc)
		if got := names(rows); got != tc.want {
			t.Errorf("mode %d asc %v:\n got %s\nwant %s", tc.mode, tc.asc, got, tc.want)
		}
	}
}

// TestSortHoistsBlockers: a row another row's update waits for moves just
// before it, in both directions.
func TestSortHoistsBlockers(t *testing.T) {
	row := func(name, update string, blockers ...string) model.Row {
		r := model.Row{Ecosystem: ecosystem.NuGet, Name: name, Current: "1.0.0", Target: update, Update: update, Dep: ecosystem.Dependency{Source: npmjs}}
		for _, b := range blockers {
			r.Blockers = append(r.Blockers, model.Blocker{Name: b, Minimum: "2.0.0"})
		}
		return r
	}
	for _, asc := range []bool{true, false} {
		rows := []model.Row{row("Consumer", "2.0.0", "core"), row("Core", "2.0.0"), row("Other", "")}
		model.Sort(rows, model.SortStatus, asc)
		var at = map[string]int{}
		for i, r := range rows {
			at[r.Name] = i
		}
		if at["Core"] > at["Consumer"] {
			t.Errorf("asc %v: Core at %d after Consumer at %d", asc, at["Core"], at["Consumer"])
		}
	}
	// A blocker already at its target does not move.
	rows := []model.Row{row("Consumer", "2.0.0", "Core"), row("Core", "")}
	model.Sort(rows, model.SortStatus, true)
	if rows[0].Name != "Consumer" {
		t.Errorf("blocker with no update moved: %s first", rows[0].Name)
	}
}

func TestFilterMatch(t *testing.T) {
	outdated := model.Row{Ecosystem: ecosystem.NPM, Update: "2.0.0"}
	vulnerable := model.Row{Ecosystem: ecosystem.Cargo, Advisories: []ecosystem.Advisory{{ID: "RUSTSEC-1"}}}
	informational := model.Row{Ecosystem: ecosystem.Cargo, Advisories: []ecosystem.Advisory{{ID: "RUSTSEC-2", Informational: "unmaintained"}}}
	deprecated := model.Row{Ecosystem: ecosystem.NPM, Deprecated: "gone"}
	// Only a has a version: not outdated, as the CLI's updateTarget is
	// empty.
	onlyLatest := model.Row{Ecosystem: ecosystem.NPM, Stable: "2.0.0"}
	for _, tc := range []struct {
		filter model.Filter
		row    model.Row
		want   bool
	}{
		{model.Filter{}, informational, true},
		{model.Filter{Outdated: true}, outdated, true},
		{model.Filter{Outdated: true}, onlyLatest, false},
		{model.Filter{Outdated: true}, deprecated, false},
		{model.Filter{Vulnerable: true}, vulnerable, true},
		{model.Filter{Vulnerable: true}, informational, false},
		{model.Filter{Deprecated: true}, deprecated, true},
		{model.Filter{Outdated: true, Deprecated: true}, deprecated, true},
		{model.Filter{Ecosystem: ecosystem.Cargo}, outdated, false},
		{model.Filter{Ecosystem: ecosystem.Cargo, Vulnerable: true}, vulnerable, true},
	} {
		if got := tc.filter.Match(tc.row); got != tc.want {
			t.Errorf("%+v on %+v: %v, want %v", tc.filter, tc.row.Name, got, tc.want)
		}
	}
}

// An adapter's reason for a version u passes over reaches the row:
// for a newer version kept from both (another build flavour), for a
// latest stable one the platforms cannot use, and for an unusable install.
func TestBuildCarriesAdapterReasons(t *testing.T) {
	v := pypi.Versioning{}
	withReason := func(list []ecosystem.PublishedVersion, version, reason string) []ecosystem.PublishedVersion {
		for i := range list {
			if list[i].Version == version {
				list[i].Reason = reason
			}
		}
		return list
	}
	p := project(pypiAdapter, "app",
		dep("flavoured", "==1.0", "1.0", "https://pypi.org/simple/"),
		dep("engines", ">=1.0", "1.0", "https://pypi.org/simple/"),
		dep("installed", "==2.0", "2.0", "https://pypi.org/simple/"),
		dep("quiet", ">=1.0", "1.0", "https://pypi.org/simple/"),
	)
	p.Assessments = []ecosystem.Assessment{
		{Versions: withReason(withReason(versions(v, "1.0", "1.1", "2.0!", "3.0rc1!"), "2.0", "2.0 is another build."), "3.0rc1", "3.0rc1 is another build.")},
		{Versions: withReason(versions(v, "1.0", "1.1", "2.0~x"), "2.0", "2.0 needs more.")},
		{Versions: withReason(versions(v, "2.0~x"), "2.0", "2.0 needs more.")},
		// An unlisted version with no reason is not explained.
		{Versions: versions(v, "1.0", "2.0!")},
	}
	rows := model.Build(&model.Workspace{Projects: []*model.Project{p}}, model.View{Project: p}, updates.CompatibleStable)
	// The prerelease is passed over: prereleases are not candidates.
	if r := rowNamed(t, rows, "flavoured"); r.Withheld != "2.0" || r.WithheldReason != "2.0 is another build." || r.Stable != "1.1" {
		t.Errorf("flavoured: withheld %q %q stable %q", r.Withheld, r.WithheldReason, r.Stable)
	}
	if r := rowNamed(t, rows, "engines"); r.Stable != "2.0" || r.StableReason != "2.0 needs more." || r.Withheld != "" {
		t.Errorf("engines: stable %q reason %q withheld %q", r.Stable, r.StableReason, r.Withheld)
	}
	if r := rowNamed(t, rows, "installed"); len(r.Unusable) != 1 || r.Unusable[0].Reason != "2.0 needs more." {
		t.Errorf("installed: unusable %+v", r.Unusable)
	}
	if r := rowNamed(t, rows, "quiet"); r.Withheld != "" || r.WithheldReason != "" {
		t.Errorf("quiet: withheld %q %q", r.Withheld, r.WithheldReason)
	}
}

func TestPlatformLabel(t *testing.T) {
	for _, tc := range []struct {
		project ecosystem.Project
		want    string
	}{
		{ecosystem.Project{Ecosystem: ecosystem.NPM, Platforms: []string{"node >=18.0.0"}}, "node >=18.0.0"},
		{ecosystem.Project{Ecosystem: ecosystem.PyPI, Platforms: []string{">=3.8"}}, "python >=3.8"},
		{ecosystem.Project{Ecosystem: ecosystem.Cargo, Platforms: []string{"1.70"}}, "rust 1.70"},
		{ecosystem.Project{Ecosystem: ecosystem.Go, Platforms: []string{"go 1.20", "toolchain go1.21.0"}}, "go 1.20, toolchain go1.21.0"},
		{ecosystem.Project{Ecosystem: ecosystem.NuGet, Platforms: []string{"net48", "net8.0"}}, "net48, net8.0"},
		{ecosystem.Project{Ecosystem: ecosystem.Maven, Platforms: []string{"17"}}, "java 17"},
		{ecosystem.Project{Ecosystem: ecosystem.Maven}, ""},
	} {
		if got := model.PlatformLabel(tc.project); got != tc.want {
			t.Errorf("%s %q: %q, want %q", tc.project.Ecosystem, tc.project.Platforms, got, tc.want)
		}
	}
}
