package model_test

import (
	"cmp"
	"slices"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/model"
)

// ChooseUpdate gives each declaration its own row's target, leaves out
// what it cannot or need not move, and with SkipPins counts the exact pins
// it held behind their target.
func TestChooseUpdate(t *testing.T) {
	const crates = "https://index.crates.io/"
	with := func(d ecosystem.Dependency, change func(*ecosystem.Dependency)) ecosystem.Dependency {
		change(&d)
		return d
	}
	free := project(cargoAdapter, "free", dep("serde", "1.0.0", "1.0.0", crates))
	pinBehind := project(cargoAdapter, "pin-behind", with(dep("serde", "=1.0.0", "1.0.0", crates), func(d *ecosystem.Dependency) { d.Pinned = true }))
	pinAt := project(cargoAdapter, "pin-at", with(dep("serde", "=2.0.0", "2.0.0", crates), func(d *ecosystem.Dependency) { d.Pinned = true }))
	current := project(cargoAdapter, "current", dep("serde", "2.0.0", "2.0.0", crates))
	readOnly := project(cargoAdapter, "read-only", with(dep("serde", "1.0.0", "1.0.0", crates), func(d *ecosystem.Dependency) {
		d.Edit = ecosystem.EditSupport{Reason: "inherited from the workspace"}
	}))
	loading := project(cargoAdapter, "loading", dep("serde", "1.0.0", "1.0.0", crates))
	list := versions(cargoAdapter.v, "2.0.0", "1.5.0", "1.0.0")
	for _, p := range []*model.Project{free, pinBehind, pinAt, current, readOnly} {
		p.Assessments = []ecosystem.Assessment{{Versions: list}}
	}
	for _, p := range []*model.Project{free, pinBehind, pinAt, current, readOnly, loading} {
		p.Dependencies[0].VersionOwner = p.Manifest
	}
	refs := []model.Ref{{Project: free}, {Project: pinBehind}, {Project: pinAt}, {Project: current}, {Project: readOnly}, {Project: loading}}
	pick := func(r model.Row) (string, bool) {
		if r.State == model.Loading {
			return "", true
		}
		return cmp.Or(r.Stable, r.UpdateTo()), false
	}

	c := model.ChooseUpdate(refs, model.UpdateOptions{SkipPins: true}, pick)
	if len(c.Edited) != 1 || c.Edited[0].Project != free || !slices.Equal(c.Versions, []string{"2.0.0"}) || !slices.Equal(c.Targets, []string{"2.0.0"}) {
		t.Errorf("edited %v to %v, targets %v", c.Edited, c.Versions, c.Targets)
	}
	if c.Pinned != 1 || c.Skipped != 1 || c.Loading != 1 || c.ReadOnly != 1 || c.ReadOnlyReason != "inherited from the workspace" {
		t.Errorf("pinned %d skipped %d loading %d read-only %d (%q)", c.Pinned, c.Skipped, c.Loading, c.ReadOnly, c.ReadOnlyReason)
	}
	if len(c.Unchanged) != 1 || c.Unchanged[0].Project != current || c.UnchangedVersions[0] != "2.0.0" {
		t.Errorf("unchanged %v at %v", c.Unchanged, c.UnchangedVersions)
	}
	// Pins lists every pin left where it is, the one at its target too.
	if len(c.Pins) != 2 || c.Pins[0].Project != pinBehind || c.Pins[1].Project != pinAt {
		t.Errorf("pins %v", c.Pins)
	}

	// Inside a project the pin moves like any other declaration.
	c = model.ChooseUpdate(refs, model.UpdateOptions{}, pick)
	if c.Pinned != 0 || len(c.Pins) != 0 || len(c.Edited) != 2 || c.Edited[1].Project != pinBehind || c.Skipped != 2 {
		t.Errorf("without SkipPins: edited %v, pinned %d, skipped %d", c.Edited, c.Pinned, c.Skipped)
	}

	// Two declarations sharing one entry move once, and a second entry in
	// the same file moves with them.
	a := project(npmAdapter, "a", with(dep("react", "^18.2.0", "18.2.0", npmjs), func(d *ecosystem.Dependency) {
		d.Via, d.VersionRef, d.VersionOwner = ecosystem.ViaCatalog, "default", "/w/pnpm-workspace.yaml"
	}))
	b := project(npmAdapter, "b", a.Dependencies[0])
	other := project(npmAdapter, "other", with(a.Dependencies[0], func(d *ecosystem.Dependency) { d.VersionRef = "react18" }))
	for _, p := range []*model.Project{a, b, other} {
		p.Assessments = []ecosystem.Assessment{{Versions: versions(npmAdapter.v, "18.3.1", "18.2.0")}}
	}
	c = model.ChooseUpdate([]model.Ref{{Project: a}, {Project: b}, {Project: other}}, model.UpdateOptions{}, pick)
	if len(c.Edited) != 2 || c.Edited[0].Project != a || c.Edited[1].Project != other || c.Again != 0 {
		t.Errorf("edited %v, again %d", c.Edited, c.Again)
	}

	// Two lines of one file in one project both move; a project that lists
	// the same file over adds nothing.
	line := func(d *ecosystem.Dependency) { d.VersionOwner = "/w/package.json" }
	twice := project(npmAdapter, "twice", with(dep("react", "18.2.0", "18.2.0", npmjs), line), with(dep("react", "18.2.0", "18.2.0", npmjs), line))
	over := project(npmAdapter, "over", twice.Dependencies...)
	for _, p := range []*model.Project{twice, over} {
		one := ecosystem.Assessment{Versions: versions(npmAdapter.v, "18.3.1", "18.2.0")}
		p.Assessments = []ecosystem.Assessment{one, one}
	}
	c = model.ChooseUpdate([]model.Ref{{Project: twice}, {Project: twice, Dep: 1}, {Project: over}, {Project: over, Dep: 1}}, model.UpdateOptions{}, pick)
	if len(c.Edited) != 2 || c.Edited[0].Project != twice || c.Edited[1].Dep != 1 || c.Edited[1].Project != twice || c.Again != 0 {
		t.Errorf("edited %v, again %d", c.Edited, c.Again)
	}
}

func TestSamePackage(t *testing.T) {
	for _, tc := range []struct {
		id   ecosystem.ID
		a, b string
		want bool
	}{
		{ecosystem.PyPI, "Requests_OAuthlib", "requests-oauthlib", true},
		{ecosystem.NuGet, "Newtonsoft.Json", "newtonsoft.json", true},
		{ecosystem.Cargo, "serde", "serde_json", false},
		{ecosystem.NPM, "react", "react", true},
	} {
		if got := model.SamePackage(tc.id, tc.a, tc.b); got != tc.want {
			t.Errorf("SamePackage(%s, %q, %q) = %v", tc.id, tc.a, tc.b, got)
		}
	}
}

// ChooseUpdate never moves a declaration down, whatever the pick names,
// unless the pick is a version the user chose (Downgrade).
func TestChooseUpdateNeverMovesADeclarationDown(t *testing.T) {
	const crates = "https://index.crates.io/"
	p := project(cargoAdapter, "app", dep("serde", "2.0.0", "2.0.0", crates))
	p.Dependencies[0].VersionOwner = p.Manifest
	p.Assessments = []ecosystem.Assessment{{Versions: versions(cargoAdapter.v, "2.0.0", "1.5.0", "1.0.0")}}
	older := func(model.Row) (string, bool) { return "1.5.0", false }
	c := model.ChooseUpdate([]model.Ref{{Project: p}}, model.UpdateOptions{SkipPins: true}, older)
	if len(c.Edited) != 0 || c.Skipped != 1 {
		t.Fatalf("moved down: edited %d to %v, skipped %d", len(c.Edited), c.Versions, c.Skipped)
	}
	c = model.ChooseUpdate([]model.Ref{{Project: p}}, model.UpdateOptions{Downgrade: true}, older)
	if len(c.Edited) != 1 || c.Versions[0] != "1.5.0" {
		t.Fatalf("a chosen version: edited %d to %v", len(c.Edited), c.Versions)
	}
}
