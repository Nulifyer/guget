package main

import (
	"slices"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/cargo"
	"github.com/nulifyer/guget/internal/ecosystem/gomod"
	"github.com/nulifyer/guget/internal/ecosystem/libman"
	"github.com/nulifyer/guget/internal/ecosystem/maven"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/ecosystem/pypi"
)

// published is an Assessment.Versions list, newest first as adapters give
// it, with prereleases marked by v.
func published(v ecosystem.Versioning, versions ...string) []ecosystem.PublishedVersion {
	out := make([]ecosystem.PublishedVersion, 0, len(versions))
	for _, version := range versions {
		out = append(out, ecosystem.PublishedVersion{Version: version, Prerelease: v.Prerelease(version)})
	}
	return out
}

// npmVersions is published under npm's rules.
func npmVersions(versions ...string) []ecosystem.PublishedVersion {
	return published(npm.Versioning{}, versions...)
}

// TestEcoRowsChooseVersions checks that rows of every ecosystem other than
// NuGet take the update target and the latest stable version from updates.Choose over the assessment's
// Versions, with the adapter's own version rules and Info. Each case is one
// where the shared rules choose differently from the adapter's old Wanted
// and Latest, which the comments give.
func TestEcoRowsChooseVersions(t *testing.T) {
	npmAdapter := npm.New(npm.Options{})
	libmanAdapter := libman.New(libman.Options{NPM: npmAdapter.Registry()})
	goAdapter := gomod.New(gomod.Options{})
	cargoAdapter := cargo.New(cargo.Options{})
	pypiAdapter := pypi.New(pypi.Options{})
	mavenAdapter := maven.New(maven.Options{})
	incompatible := func(list []ecosystem.PublishedVersion, versions ...string) []ecosystem.PublishedVersion {
		for i := range list {
			if slices.Contains(versions, list[i].Version) {
				list[i].Compat = ecosystem.Incompatible
			}
		}
		return list
	}
	dep := func(spec, resolved string) ecosystem.Dependency {
		return ecosystem.Dependency{Name: "pkg", Spec: spec, EffectiveSpec: spec, Resolved: resolved, Source: "https://registry.example/",
			Edit: ecosystem.EditSupport{Supported: true}}
	}
	pinned := func(d ecosystem.Dependency) ecosystem.Dependency { d.Pinned = true; return d }
	for _, tc := range []struct {
		name    string
		adapter ecosystem.Adapter
		dep     ecosystem.Dependency
		a       ecosystem.Assessment
		policy  UpdateTarget
		// update is what u writes, stable the latest stable version when
		// it differs; icon the status.
		update, stable, icon string
		change               ecosystem.Change // of u's version, when there is one
	}{
		// npm: the latest dist-tag caps both, as npm-pick-manifest
		// picks it inside the range.
		{name: "npm u stops at the latest tag", adapter: npmAdapter, dep: dep("^1.0.0", "1.0.0"),
			a:      ecosystem.Assessment{Versions: published(npm.Versioning{}, "2.0.0", "1.5.0", "1.4.0", "1.0.0"), Recommended: "1.4.0"},
			update: "1.4.0", icon: "↑", change: ecosystem.ChangeMinor},
		// npm: u leaves the range for the newest version the project's
		// engines.node allows, crossing a major. Old: 4.22.3, the newest
		// in ^4.18.0.
		{name: "npm u crosses a major the project can run", adapter: npmAdapter, dep: dep("^4.18.0", "4.18.0"),
			a:      ecosystem.Assessment{Versions: incompatible(published(npm.Versioning{}, "6.0.0", "5.3.0", "4.22.3", "4.18.0"), "6.0.0")},
			update: "5.3.0", stable: "6.0.0", icon: "⇑", change: ecosystem.ChangeMajor},
		// npm: an exact version npm writes by default moves with u. Old:
		// nothing, the spec allowed only 18.2.0.
		{name: "npm u moves an exact version", adapter: npmAdapter, dep: dep("18.2.0", "18.2.0"),
			a:      ecosystem.Assessment{Versions: published(npm.Versioning{}, "19.3.1", "18.3.1", "18.2.0")},
			update: "19.3.1", icon: "↑", change: ecosystem.ChangeMajor},
		// npm: past the range, u stops at the latest tag.
		{name: "npm u past the range stops at the tag", adapter: npmAdapter, dep: dep("^1.0.0", "1.5.0"),
			a:      ecosystem.Assessment{Versions: published(npm.Versioning{}, "3.0.0", "2.0.0", "1.5.0", "1.0.0"), Recommended: "2.0.0"},
			update: "2.0.0", icon: "↑", change: ecosystem.ChangeMajor},
		// Cargo: u crosses a major within the rust-version. Old: 3.2.25.
		{name: "Cargo crosses a major within rust-version", adapter: cargoAdapter, dep: dep("3.2.0", "3.2.0"),
			a:      ecosystem.Assessment{Versions: incompatible(published(cargo.Versioning{}, "5.0.0", "4.5.0", "3.2.25", "3.2.0"), "5.0.0")},
			update: "4.5.0", stable: "5.0.0", icon: "⇑", change: ecosystem.ChangeMajor},
		// Python: u leaves >=2.0 for the newest requires-python allows.
		// Old: the same, as >=2.0 has no upper bound; ~=2.0 kept 2.x.
		{name: "Python ~= crosses a major", adapter: pypiAdapter, dep: dep("~=2.0", "2.0"),
			a:      ecosystem.Assessment{Versions: incompatible(published(pypi.Versioning{}, "4.0", "3.0", "2.5", "2.0"), "4.0")},
			update: "3.0", stable: "4.0", icon: "⇑", change: ecosystem.ChangeMajor},
		// npm under stable: u is the latest, which the tag still caps.
		// Old: Latest, the tag, which is the same here.
		{name: "npm stable stops at the tag", adapter: npmAdapter, dep: dep("^1.0.0", "1.0.0"), policy: UpdateTargetStable,
			a:      ecosystem.Assessment{Versions: published(npm.Versioning{}, "2.0.0", "1.5.0", "1.4.0", "1.0.0"), Recommended: "1.4.0"},
			update: "1.4.0", icon: "↑", change: ecosystem.ChangeMinor},
		// LibMan names one exact version, which u leaves; a prerelease the
		// CDN calls its current version is not offered to a stable
		// reference. Old: u wrote the CDN's version, 4.0.0-beta.1.
		{name: "LibMan skips a prerelease", adapter: libmanAdapter, dep: dep("3.5.1", "3.5.1"),
			a:      ecosystem.Assessment{Versions: published(npm.Versioning{}, "4.0.0-beta.1", "3.7.1", "3.5.1")},
			update: "3.7.1", icon: "↑", change: ecosystem.ChangeMinor},
		// A reference written at a prerelease gets newer prereleases until
		// a newer stable exists. Old: u wrote the CDN's version, 3.7.1.
		{name: "LibMan follows a prerelease", adapter: libmanAdapter, dep: dep("4.0.0-beta.1", "4.0.0-beta.1"),
			a:      ecosystem.Assessment{Versions: published(npm.Versioning{}, "4.0.0-beta.2", "4.0.0-beta.1", "3.7.1")},
			update: "4.0.0-beta.2", icon: "↑", change: ecosystem.ChangePatch},
		// Go: a version whose go line the project does not meet is
		// neither u's target nor an update. Old: Latest v1.3.0 made the
		// row ⇑.
		{name: "Go leaves an incompatible go line", adapter: goAdapter, dep: dep("v1.2.0", "v1.2.0"),
			a:      ecosystem.Assessment{Versions: incompatible(published(gomod.Versioning{}, "v1.3.0", "v1.2.0", "v1.0.0"), "v1.3.0")},
			stable: "v1.3.0", icon: "✓"},
		{name: "Go updates within its go line", adapter: goAdapter, dep: dep("v1.0.0", "v1.0.0"),
			a:      ecosystem.Assessment{Versions: incompatible(published(gomod.Versioning{}, "v1.3.0", "v1.2.0", "v1.0.0"), "v1.3.0")},
			update: "v1.2.0", stable: "v1.3.0", icon: "⇑", change: ecosystem.ChangeMinor},
		// Cargo: an exact pin does not limit u, which stays within the
		// rust-version. Old: Wanted was the pin itself, so only a moved it,
		// to 1.10.0.
		{name: "Cargo moves a pin within rust-version", adapter: cargoAdapter, dep: pinned(dep("=1.5.4", "1.5.4")),
			a:      ecosystem.Assessment{Versions: incompatible(published(cargo.Versioning{}, "1.10.0", "1.9.0", "1.5.4"), "1.10.0")},
			update: "1.9.0", stable: "1.10.0", icon: "⇑", change: ecosystem.ChangeMinor},
		// Python: requires-python. Old: Latest 3.0 ignored it and made the
		// row ⇑.
		{name: "Python leaves an unsupported requires-python", adapter: pypiAdapter, dep: dep(">=2.0", "2.5"),
			a:      ecosystem.Assessment{Versions: incompatible(published(pypi.Versioning{}, "3.0", "2.5", "2.0"), "3.0")},
			stable: "3.0", icon: "✓"},
		// Python: an === pin moves with u. Old: Wanted was the pin.
		{name: "Python moves a pin", adapter: pypiAdapter, dep: pinned(dep("===2.0", "2.0")),
			a:      ecosystem.Assessment{Versions: incompatible(published(pypi.Versioning{}, "3.0", "2.5", "2.0"), "3.0")},
			update: "2.5", stable: "3.0", icon: "⇑", change: ecosystem.ChangeMinor},
		// Maven: a reference at a release candidate gets the next one.
		// Old: Latest was the newest release, 1.5.0, older than the
		// reference, so nothing was offered.
		{name: "Maven follows a release candidate", adapter: mavenAdapter, dep: dep("2.0.0-RC1", "2.0.0-RC1"),
			a:      ecosystem.Assessment{Versions: published(maven.Versioning{}, "2.0.0-RC2", "2.0.0-RC1", "1.5.0")},
			update: "2.0.0-RC2", icon: "↑", change: ecosystem.ChangePatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := tc.policy
			if policy == "" {
				policy = UpdateTargetCompatibleStable
			}
			for i := range tc.a.Versions {
				if tc.a.Versions[i].Prerelease != tc.adapter.Versioning().Prerelease(tc.a.Versions[i].Version) {
					t.Fatalf("%s: prerelease flag disagrees with %s's rules", tc.a.Versions[i].Version, tc.adapter.ID())
				}
			}
			p := &ecoProject{adapter: tc.adapter, updateTarget: policy,
				project:     ecosystem.Project{Ecosystem: tc.adapter.ID(), Name: "app", Manifest: "/w/manifest", Dependencies: []ecosystem.Dependency{tc.dep}},
				assessments: []ecosystem.Assessment{tc.a}}
			row := newEcoPackageRow(p, 0)
			e := row.eco
			if e.Update != tc.update || e.Stable != tc.stable || row.statusIcon() != tc.icon {
				t.Errorf("update %q stable %q icon %q; want %q %q %q", e.Update, e.Stable, row.statusIcon(), tc.update, tc.stable, tc.icon)
			}
			if tc.update != "" && e.Offer.UpdateChange != tc.change {
				t.Errorf("u's change %s, want %s", e.Offer.UpdateChange, tc.change)
			}
			// The CLI reports the same versions.
			cli := ecoListRow(p, 0, true)
			if got := derefString(cli.UpdateTarget); got != tc.update {
				t.Errorf("CLI updateTarget %q, want %q", got, tc.update)
			}
		})
	}
}

// TestMergedEcoRowChoosesForEveryProject checks an All Projects row that
// stands for one declaration in two Python projects: the version both
// indexes list and both projects' requires-python allows is the row's
// offer, and u gives each project its own newest version.
func TestMergedEcoRowChoosesForEveryProject(t *testing.T) {
	adapter := pypi.New(pypi.Options{})
	d := ecosystem.Dependency{Name: "pkg", Spec: ">=2.0", EffectiveSpec: ">=2.0", Resolved: "2.0", Source: "https://pypi.org/simple/",
		Edit: ecosystem.EditSupport{Supported: true}}
	project := func(name string, versions []ecosystem.PublishedVersion) *ecoProject {
		return &ecoProject{adapter: adapter, updateTarget: UpdateTargetCompatibleStable,
			project:     ecosystem.Project{Ecosystem: ecosystem.PyPI, Name: name, Manifest: "/w/" + name + "/pyproject.toml", Dependencies: []ecosystem.Dependency{d}},
			assessments: []ecosystem.Assessment{{Versions: versions}}}
	}
	modern := project("modern", published(pypi.Versioning{}, "3.1", "3.0", "2.6", "2.5", "2.0"))
	legacy := project("legacy", published(pypi.Versioning{}, "3.0", "2.6", "2.5", "2.0"))
	legacy.assessments[0].Versions[1].Compat = ecosystem.Incompatible // 2.6 needs a newer Python
	rows := (&App{}).ecoRows([]*ecoProject{modern, legacy}, true)
	if len(rows) != 1 || len(rows[0].eco.refs) != 2 {
		t.Fatalf("rows = %d, want one merged row", len(rows))
	}
	e := rows[0].eco
	// 3.1 is not in legacy's index and 2.6 is not usable there; 3.0 and
	// 2.5 are. The spec allows 3.0.
	if e.Offer.Update != "3.0" || e.Offer.Latest != "3.0" || e.Offer.UpdateChange != ecosystem.ChangeMajor {
		t.Errorf("offer update %q latest %q change %s; want 3.0, 3.0, major", e.Offer.Update, e.Offer.Latest, e.Offer.UpdateChange)
	}
	// u writes 3.1 into modern and 3.0 into legacy, and the row shows the
	// newest of them.
	if e.Update != "3.1" || !slices.Equal(e.RefUpdates, []string{"3.1", "3.0"}) {
		t.Errorf("update %q per project %q; want 3.1, [3.1 3.0]", e.Update, e.RefUpdates)
	}
	// Each project alone is offered its own newest.
	if e := newEcoPackageRow(modern, 0).eco; e.Update != "3.1" {
		t.Errorf("modern alone: update %q, want 3.1", e.Update)
	}
}

// TestAllProjectsMergesDivergedDeclarations checks that All Projects
// merges a package's declarations by name even when the projects ask for
// and install different versions, and shows the oldest and newest in the
// Requested column, as NuGet's rows do.
func TestAllProjectsMergesDivergedDeclarations(t *testing.T) {
	adapter := npm.New(npm.Options{})
	versions := npmVersions("4.17.21", "4.17.20")
	project := func(name, spec, resolved string) *ecoProject {
		d := ecosystem.Dependency{Name: "lodash", Spec: spec, EffectiveSpec: spec, Resolved: resolved, Source: "https://registry.npmjs.org/",
			Edit: ecosystem.EditSupport{Supported: true}}
		return &ecoProject{adapter: adapter, updateTarget: UpdateTargetCompatibleStable,
			project:     ecosystem.Project{Ecosystem: ecosystem.NPM, Name: name, Manifest: "/w/" + name + "/package.json", Dependencies: []ecosystem.Dependency{d}},
			assessments: []ecosystem.Assessment{{Versions: versions}}}
	}
	rows := (&App{}).ecoRows([]*ecoProject{project("web", "4.17.20", "4.17.20"), project("core", "^4.17.21", "4.17.21")}, true)
	if len(rows) != 1 || len(rows[0].eco.refs) != 2 || rows[0].eco.refs[1].project.project.Name != "core" {
		t.Fatalf("rows = %d, want one merged row for web and core", len(rows))
	}
	if !rows[0].eco.Diverged || currentVersionText(rows[0]) != "4.17.20–4.17.21" {
		t.Errorf("diverged %v, Requested %q; want 4.17.20–4.17.21", rows[0].eco.Diverged, currentVersionText(rows[0]))
	}
}

func derefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
