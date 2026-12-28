package remediation_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/remediation"
)

// registry is a fake registry: each package's versions, newest first, and
// what each version requires.
type registry map[string][]release

type release struct {
	version  string
	requires map[string]string
}

func (r registry) lookup() remediation.Lookup {
	return remediation.Lookup{
		Versions: func(name string) ([]ecosystem.PublishedVersion, error) {
			releases, ok := r[name]
			if !ok {
				return nil, fmt.Errorf("%s not found", name)
			}
			out := make([]ecosystem.PublishedVersion, len(releases))
			for i, rel := range releases {
				out[i] = ecosystem.PublishedVersion{Version: rel.version, Prerelease: strings.Contains(rel.version, "-")}
			}
			return out, nil
		},
		Requires: func(name, version string) ([]ecosystem.DeclaredDependency, error) {
			for _, rel := range r[name] {
				if rel.version == version {
					var out []ecosystem.DeclaredDependency
					for dep, spec := range rel.requires {
						out = append(out, ecosystem.DeclaredDependency{Name: dep, Spec: spec})
					}
					return out, nil
				}
			}
			return nil, fmt.Errorf("%s@%s not found", name, version)
		},
	}
}

var allFixes = []ecosystem.FixKind{ecosystem.FixLockMove, ecosystem.FixBumpParent, ecosystem.FixOverride}

// expressGraph is app > express 4.17.1 > qs 6.7.0, express asking qs for
// qsSpec.
func expressGraph(qsSpec string) ecosystem.Graph {
	return ecosystem.Graph{Nodes: []ecosystem.GraphNode{
		{Name: "express", Version: "4.17.1", Direct: true, Requires: []ecosystem.Edge{{Node: 1, Spec: qsSpec}}},
		{Name: "qs", Version: "6.7.0"},
	}}
}

func summary(fixes []remediation.Fix) string {
	var parts []string
	for _, f := range fixes {
		parts = append(parts, remediation.Describe(f))
	}
	return strings.Join(parts, "; ")
}

var qsReleases = []release{{version: "6.14.0"}, {version: "6.13.0"}, {version: "6.7.3"}, {version: "6.7.0"}}

func TestPlanMovesInTheLockfileWhenTheParentsAllowIt(t *testing.T) {
	reg := registry{"qs": qsReleases}
	fixes, notes := remediation.Plan(remediation.Request{
		Graph: expressGraph("^6.7.0"), V: npm.Versioning{}, Node: 1, Fixed: "6.7.3", Supports: allFixes, Lookup: reg.lookup(),
	})
	want := "move qs 6.7.0 → 6.7.3 in the lockfile; override qs 6.7.0 → 6.7.3"
	if got := summary(fixes); got != want || len(notes) != 0 {
		t.Errorf("fixes = %q, notes %q; want %q", got, notes, want)
	}
	// npm update takes no version: it moves qs to the newest version
	// express allows, and the plan says so. The override still sets the
	// lowest fixed version.
	fixes, _ = remediation.Plan(remediation.Request{
		Graph: expressGraph("^6.7.0"), V: npm.Versioning{}, Node: 1, Fixed: "6.7.3", Supports: allFixes, Lookup: reg.lookup(), NewestLockMove: true,
	})
	want = "move qs 6.7.0 → 6.14.0 in the lockfile; override qs 6.7.0 → 6.7.3"
	if got := summary(fixes); got != want {
		t.Errorf("newest lock move: fixes = %q, want %q", got, want)
	}
}

func TestPlanBumpsTheParentInsideThenAcrossItsSpec(t *testing.T) {
	reg := registry{
		"qs": qsReleases,
		"express": {
			{version: "5.1.0", requires: map[string]string{"qs": "^6.14.0"}},
			{version: "4.21.2", requires: map[string]string{"qs": "6.13.0"}},
			{version: "4.17.1", requires: map[string]string{"qs": "6.7.0"}},
		},
	}
	fixes, _ := remediation.Plan(remediation.Request{
		Graph: expressGraph("6.7.0"), V: npm.Versioning{}, Node: 1, Fixed: "6.7.3", Supports: allFixes, Lookup: reg.lookup(),
		Declared: func(name string) string { return map[string]string{"express": "^4.17.0"}[name] },
	})
	want := "update express 4.17.1 → 4.21.2; update express 4.17.1 → 5.1.0 (major); override qs 6.7.0 → 6.7.3"
	if got := summary(fixes); got != want {
		t.Fatalf("fixes = %q, want %q", got, want)
	}
	if !fixes[0].Direct || fixes[0].Major || !fixes[1].Major {
		t.Errorf("fixes = %+v", fixes)
	}
	if !strings.Contains(fixes[2].Note, "express 4.17.1 (6.7.0)") {
		t.Errorf("override note = %q; it names the parent that does not ask for it", fixes[2].Note)
	}
}

// Past the declared spec is not across a major version: an exact spec, as
// Maven's are, leaves every update past it.
func TestPlanLabelsMajorByTheVersionsAlone(t *testing.T) {
	reg := registry{
		"qs": qsReleases,
		"express": {
			{version: "4.21.2", requires: map[string]string{"qs": "6.13.0"}},
			{version: "4.17.1", requires: map[string]string{"qs": "6.7.0"}},
		},
	}
	fixes, _ := remediation.Plan(remediation.Request{
		Graph: expressGraph("6.7.0"), V: npm.Versioning{}, Node: 1, Fixed: "6.7.3", Supports: allFixes, Lookup: reg.lookup(),
		Declared: func(string) string { return "4.17.1" },
	})
	if got, want := summary(fixes), "update express 4.17.1 → 4.21.2"; !strings.Contains(got, want) || strings.Contains(got, "(major)") {
		t.Errorf("fixes = %q, want %q and no major label", got, want)
	}
}

func TestPlanLeavesOutWhatThePackageManagerCannotDo(t *testing.T) {
	reg := registry{"qs": qsReleases}
	// Without a lock move, a version every parent allows still needs no
	// parent bump: only an override moves it.
	fixes, _ := remediation.Plan(remediation.Request{
		Graph: expressGraph("^6.7.0"), V: npm.Versioning{}, Node: 1, Fixed: "6.7.3",
		Supports: []ecosystem.FixKind{ecosystem.FixBumpParent, ecosystem.FixOverride}, Lookup: reg.lookup(),
	})
	if got, want := summary(fixes), "override qs 6.7.0 → 6.7.3"; got != want {
		t.Errorf("fixes = %q, want %q", got, want)
	}
	fixes, _ = remediation.Plan(remediation.Request{
		Graph: expressGraph("^6.7.0"), V: npm.Versioning{}, Node: 1, Fixed: "6.7.3", Supports: nil, Lookup: reg.lookup(),
	})
	if len(fixes) != 0 {
		t.Errorf("fixes = %q with nothing supported", summary(fixes))
	}
}

func TestPlanTransitiveParentMovesInTheLockfile(t *testing.T) {
	// app > a 1.0.0 (^1.0.0) > b 1.0.0 (1.0.0) > c 1.0.0; c 1.0.1 fixes it and
	// b 1.1.0 takes it, inside what a asks of b.
	g := ecosystem.Graph{Nodes: []ecosystem.GraphNode{
		{Name: "a", Version: "1.0.0", Direct: true, Requires: []ecosystem.Edge{{Node: 1, Spec: "^1.0.0"}}},
		{Name: "b", Version: "1.0.0", Requires: []ecosystem.Edge{{Node: 2, Spec: "1.0.0"}}},
		{Name: "c", Version: "1.0.0"},
	}}
	reg := registry{
		"c": {{version: "1.0.1"}, {version: "1.0.0"}},
		"b": {{version: "2.0.0", requires: map[string]string{"c": "^1.0.1"}}, {version: "1.1.0", requires: map[string]string{"c": "^1.0.1"}}, {version: "1.0.0", requires: map[string]string{"c": "1.0.0"}}},
	}
	fixes, _ := remediation.Plan(remediation.Request{Graph: g, V: npm.Versioning{}, Node: 2, Fixed: "1.0.1", Supports: allFixes, Lookup: reg.lookup()})
	want := "update b 1.0.0 → 1.1.0 in the lockfile; override c 1.0.0 → 1.0.1"
	if got := summary(fixes); got != want {
		t.Fatalf("fixes = %q, want %q", got, want)
	}
	if fixes[0].Direct || fixes[0].Note != "then move c in the lockfile" {
		t.Errorf("parent fix = %+v", fixes[0])
	}
}

func TestPlanSaysWhyItHasNothing(t *testing.T) {
	_, notes := remediation.Plan(remediation.Request{Graph: expressGraph("^6.7.0"), V: npm.Versioning{}, Node: 1, Supports: allFixes})
	if len(notes) != 1 || !strings.Contains(notes[0], "no fixed version") {
		t.Errorf("notes = %q", notes)
	}
	reg := registry{"qs": qsReleases, "express": {{version: "4.17.1", requires: map[string]string{"qs": "6.7.0"}}}}
	fixes, notes := remediation.Plan(remediation.Request{
		Graph: expressGraph("6.7.0"), V: npm.Versioning{}, Node: 1, Fixed: "6.7.3",
		Supports: []ecosystem.FixKind{ecosystem.FixLockMove, ecosystem.FixBumpParent}, Lookup: reg.lookup(),
	})
	if len(fixes) != 0 || len(notes) != 1 || notes[0] != "no newer version of express allows a fixed qs" {
		t.Errorf("fixes %q, notes = %q", summary(fixes), notes)
	}
}

func TestPlanOverrideStaysInsideTheMajorVersion(t *testing.T) {
	reg := registry{"qs": {{version: "7.0.0"}, {version: "6.7.3"}, {version: "6.7.0"}}}
	fixes, _ := remediation.Plan(remediation.Request{
		Graph: expressGraph("6.7.0"), V: npm.Versioning{}, Node: 1, Fixed: "6.7.3",
		Supports: []ecosystem.FixKind{ecosystem.FixOverride}, Lookup: reg.lookup(),
	})
	if got, want := summary(fixes), "override qs 6.7.0 → 6.7.3"; got != want {
		t.Errorf("fixes = %q, want %q", got, want)
	}
	reg = registry{"qs": {{version: "7.0.0"}, {version: "6.7.0"}}}
	fixes, _ = remediation.Plan(remediation.Request{
		Graph: expressGraph("6.7.0"), V: npm.Versioning{}, Node: 1, Fixed: "7.0.0",
		Supports: []ecosystem.FixKind{ecosystem.FixOverride}, Lookup: reg.lookup(),
	})
	if got, want := summary(fixes), "override qs 6.7.0 → 7.0.0 (major)"; got != want {
		t.Errorf("fixes = %q, want %q", got, want)
	}
}

// An override sets every copy of the package: one that would move a copy
// at a higher version down is left out, and a copy moved past what its
// parents ask is named.
func TestPlanOverrideMovesEveryCopy(t *testing.T) {
	graph := func(other string) ecosystem.Graph {
		return ecosystem.Graph{Nodes: []ecosystem.GraphNode{
			{Name: "mm3", Version: "3.1.2", Direct: true, Requires: []ecosystem.Edge{{Node: 1, Spec: "^1.1.7"}}},
			{Name: "be", Version: "1.1.11"},
			{Name: "mm9", Version: "9.0.5", Direct: true, Requires: []ecosystem.Edge{{Node: 3, Spec: other}}},
			{Name: "be", Version: "1.1.5"},
		}}
	}
	reg := registry{"be": {{version: "2.0.2"}, {version: "1.1.12"}, {version: "1.1.11"}, {version: "1.1.5"}}}
	fixes, _ := remediation.Plan(remediation.Request{
		Graph: graph("1.1.5"), V: npm.Versioning{}, Node: 1, Fixed: "1.1.12",
		Supports: []ecosystem.FixKind{ecosystem.FixOverride}, Lookup: reg.lookup(),
	})
	if len(fixes) != 1 || fixes[0].Note != "forces a version mm9 9.0.5 (1.1.5) does not ask for" {
		t.Errorf("a copy moved up: %+v", fixes)
	}
	g := graph("^2.0.1")
	g.Nodes[3].Version = "2.0.1"
	fixes, notes := remediation.Plan(remediation.Request{
		Graph: g, V: npm.Versioning{}, Node: 1, Fixed: "1.1.12",
		Supports: []ecosystem.FixKind{ecosystem.FixOverride}, Lookup: reg.lookup(),
	})
	if len(fixes) != 0 || !strings.Contains(strings.Join(notes, "; "), "an override of be would move be 2.0.1 down to 1.1.12 too") {
		t.Errorf("a copy moved down: fixes %+v, notes %q", fixes, notes)
	}
}

func TestFixedVersionIsTheHighestFix(t *testing.T) {
	v := npm.Versioning{}
	fixed, unfixed := remediation.FixedVersion(v, []ecosystem.Advisory{{ID: "A", Fixed: "1.2.3"}, {ID: "B", Fixed: "1.10.0"}, {ID: "C", Informational: "unmaintained"}})
	if fixed != "1.10.0" || unfixed != nil {
		t.Errorf("fixed %q, unfixed %q", fixed, unfixed)
	}
	if fixed, unfixed := remediation.FixedVersion(v, []ecosystem.Advisory{{ID: "A", Fixed: "1.2.3"}, {ID: "B"}}); fixed != "" || len(unfixed) != 1 || unfixed[0] != "B" {
		t.Errorf("fixed %q, unfixed %q", fixed, unfixed)
	}
}

// manager is a PackageManager whose fixes are canned.
type manager struct {
	ecosystem.PackageManager
	lockMove error
}

func (m manager) LockMove(ecosystem.Project, string, string) ([]ecosystem.Command, error) {
	if m.lockMove != nil {
		return nil, m.lockMove
	}
	return []ecosystem.Command{{Argv: []string{"tool", "move"}}}, nil
}

func (m manager) UpdateVersion(_ context.Context, _ []edit.Change, _ ecosystem.Project, dep int, version string) (ecosystem.Update, error) {
	return ecosystem.Update{Changes: []edit.Change{{Path: fmt.Sprintf("dep%d@%s", dep, version)}}}, nil
}

func (m manager) Override(context.Context, []edit.Change, ecosystem.Project, string, string) ([]edit.Change, error) {
	return nil, ecosystem.UnsupportedFix("no overrides here")
}

func TestPrepareAsksThePackageManagerForEachFix(t *testing.T) {
	project := ecosystem.Project{Name: "app", Dependencies: []ecosystem.Dependency{
		{Name: "other", Edit: ecosystem.EditSupport{Supported: true}},
		{Name: "Express", Edit: ecosystem.EditSupport{Supported: true}},
	}}
	fixes := []remediation.Fix{
		{Kind: ecosystem.FixLockMove, Package: "qs", To: "6.7.3"},
		{Kind: ecosystem.FixBumpParent, Package: "express", To: "4.21.2", Direct: true},
		{Kind: ecosystem.FixBumpParent, Package: "body-parser", To: "1.20.3"},
		{Kind: ecosystem.FixOverride, Package: "qs", To: "6.7.3"},
	}
	steps := remediation.Prepare(context.Background(), nil, manager{lockMove: errors.New("locked")}, project, fixes, nil)
	if steps[0].Refused != "locked" || steps[0].Unsupported {
		t.Errorf("lock move = %+v", steps[0])
	}
	if len(steps[1].Changes) != 1 || steps[1].Changes[0].Path != "dep1@4.21.2" {
		t.Errorf("direct parent = %+v", steps[1])
	}
	if steps[2].Refused != "locked" {
		t.Errorf("transitive parent moves through LockMove: %+v", steps[2])
	}
	if !steps[3].Unsupported || !strings.Contains(steps[3].Refused, "no overrides here") {
		t.Errorf("override = %+v", steps[3])
	}
	if remediation.Usable(steps) != &steps[1] {
		t.Errorf("usable = %+v", remediation.Usable(steps))
	}
}

// A project of the workspace that requires the package (a NuGet
// ProjectReference) is a parent no registry is asked about: its name is
// not a package, and its requirement changes in that project.
func TestPlanNeverLooksUpAWorkspaceProject(t *testing.T) {
	g := ecosystem.Graph{Nodes: []ecosystem.GraphNode{
		{Name: "Lib", Version: "1.0.0", Direct: true, Local: true, Requires: []ecosystem.Edge{{Node: 1, Spec: "6.7.0"}}},
		{Name: "qs", Version: "6.7.0"},
	}}
	var asked []string
	reg := registry{"qs": qsReleases}
	lookup := reg.lookup()
	versions, requires := lookup.Versions, lookup.Requires
	lookup.Versions = func(name string) ([]ecosystem.PublishedVersion, error) {
		asked = append(asked, name)
		return versions(name)
	}
	lookup.Requires = func(name, version string) ([]ecosystem.DeclaredDependency, error) {
		asked = append(asked, name)
		return requires(name, version)
	}
	fixes, notes := remediation.Plan(remediation.Request{Graph: g, V: npm.Versioning{}, Node: 1, Fixed: "6.7.3", Supports: allFixes, Lookup: lookup})
	for _, name := range asked {
		if name == "Lib" {
			t.Fatalf("the workspace project was looked up: %q", asked)
		}
	}
	if got, want := summary(fixes), "override qs 6.7.0 → 6.7.3"; got != want {
		t.Errorf("fixes = %q, want %q", got, want)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "Lib is a project of the workspace") {
		t.Errorf("notes = %q", notes)
	}
}

// The override's note names a workspace project that blocks it without a
// version, as every path display does.
func TestPlanNamesAWorkspaceProjectWithoutAVersion(t *testing.T) {
	g := ecosystem.Graph{Nodes: []ecosystem.GraphNode{
		{Name: "Lib", Version: "1.0.0", Direct: true, Local: true, Requires: []ecosystem.Edge{{Node: 1, Spec: "6.7.0"}}},
		{Name: "qs", Version: "6.7.0"},
	}}
	reg := registry{"qs": qsReleases}
	fixes, _ := remediation.Plan(remediation.Request{Graph: g, V: npm.Versioning{}, Node: 1, Fixed: "6.7.3", Supports: allFixes, Lookup: reg.lookup()})
	if len(fixes) != 1 || !strings.Contains(fixes[0].Note, "Lib (6.7.0)") || strings.Contains(fixes[0].Note, "1.0.0") {
		t.Errorf("fixes = %+v", fixes)
	}
}
