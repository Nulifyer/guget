package remediation_test

import (
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/cargo"
	"github.com/nulifyer/guget/internal/ecosystem/gomod"
	"github.com/nulifyer/guget/internal/ecosystem/maven"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/ecosystem/pypi"
	"github.com/nulifyer/guget/internal/remediation"
)

func TestPreferKeepsTheMinorThenTheMajorVersion(t *testing.T) {
	v := npm.Versioning{}
	for _, c := range []struct {
		current string
		fixed   []string
		want    string
	}{
		{"8.0.0", []string{"8.0.5", "8.0.6", "8.1.0", "9.0.0", "11.0.0"}, "8.0.5"},
		{"8.0.0", []string{"11.0.0", "8.1.2", "8.1.0", "9.0.0"}, "8.1.0"},
		{"8.0.0", []string{"11.0.0", "9.0.1", "9.0.0"}, "9.0.0"},
		// Under 1.0.0 a minor change is a major one.
		{"0.3.1", []string{"0.4.0", "0.3.4"}, "0.3.4"},
		{"8.0.0", nil, ""},
	} {
		if got := remediation.Prefer(v, c.current, c.fixed); got != c.want {
			t.Errorf("Prefer(%s, %q) = %q, want %q", c.current, c.fixed, got, c.want)
		}
	}
}

// ecosystemCase is one ecosystem's fixture for the fix-version rule: app >
// parent > vulnerable package, parent allowing every later version of it
// (spec), and versions published in the vulnerable version's minor, a
// later minor and two later majors.
type ecosystemCase struct {
	name     string
	v        ecosystem.Versioning
	supports []ecosystem.FixKind
	// newestLockMove is the tool's lock move taking no version.
	newestLockMove bool
	pkg, spec      string
	installed      string
	published      []string // newest first
	fixedInMinor   string   // the advisory's fixed version, in the installed minor
	fixedInMajor   string   // a fixed version only past the installed minor
	fixedPast      string   // a fixed version only in a later major
	want, wantMin  string   // the plan for fixedInMinor and fixedInMajor
	wantPast       string   // the plan for fixedPast
}

var ecosystemCases = []ecosystemCase{
	{
		// The reported case: a NuGet dependency range is a minimum, so
		// every later major is allowed, and the plan used to take the
		// newest (11.0.0).
		name: "NuGet", v: nugetversion.Versioning{}, supports: []ecosystem.FixKind{ecosystem.FixBumpParent, ecosystem.FixOverride},
		pkg: "System.Text.Json", spec: "8.0.0", installed: "8.0.0",
		published:    []string{"11.0.0", "10.0.1", "9.0.0", "8.1.0", "8.0.6", "8.0.5", "8.0.0"},
		fixedInMinor: "8.0.5", fixedInMajor: "8.1.0", fixedPast: "9.0.0",
		want:     "override System.Text.Json 8.0.0 → 8.0.5",
		wantMin:  "override System.Text.Json 8.0.0 → 8.1.0",
		wantPast: "override System.Text.Json 8.0.0 → 9.0.0 (major)",
	},
	{
		name: "npm", v: npm.Versioning{}, supports: []ecosystem.FixKind{ecosystem.FixLockMove, ecosystem.FixBumpParent, ecosystem.FixOverride},
		newestLockMove: true,
		pkg:            "qs", spec: ">=6.7.0", installed: "6.7.0",
		published:    []string{"8.0.0", "7.0.0", "6.8.0", "6.7.4", "6.7.3", "6.7.0"},
		fixedInMinor: "6.7.3", fixedInMajor: "6.8.0", fixedPast: "7.0.0",
		// npm update takes no version and moves qs to the newest allowed.
		want:     "move qs 6.7.0 → 8.0.0 in the lockfile (major); override qs 6.7.0 → 6.7.3",
		wantMin:  "move qs 6.7.0 → 8.0.0 in the lockfile (major); override qs 6.7.0 → 6.8.0",
		wantPast: "move qs 6.7.0 → 8.0.0 in the lockfile (major); override qs 6.7.0 → 7.0.0 (major)",
	},
	{
		name: "Cargo", v: cargo.Versioning{}, supports: []ecosystem.FixKind{ecosystem.FixLockMove, ecosystem.FixBumpParent},
		pkg: "regex", spec: ">=1.5.4", installed: "1.5.4",
		published:    []string{"3.0.0", "2.0.0", "1.6.0", "1.5.6", "1.5.5", "1.5.4"},
		fixedInMinor: "1.5.5", fixedInMajor: "1.6.0", fixedPast: "2.0.0",
		want:     "move regex 1.5.4 → 1.5.5 in the lockfile",
		wantMin:  "move regex 1.5.4 → 1.6.0 in the lockfile",
		wantPast: "move regex 1.5.4 → 2.0.0 in the lockfile (major)",
	},
	{
		name: "Go", v: gomod.Versioning{}, supports: []ecosystem.FixKind{ecosystem.FixBumpParent, ecosystem.FixOverride},
		pkg: "golang.org/x/net", spec: "v0.17.0", installed: "v0.17.0",
		published:    []string{"v0.30.0", "v0.23.0", "v0.17.2", "v0.17.1", "v0.17.0"},
		fixedInMinor: "v0.17.1", fixedInMajor: "v0.23.0", fixedPast: "v0.23.0",
		// Under v1 every minor is a major change.
		want:     "override golang.org/x/net v0.17.0 → v0.17.1",
		wantMin:  "override golang.org/x/net v0.17.0 → v0.23.0 (major)",
		wantPast: "override golang.org/x/net v0.17.0 → v0.23.0 (major)",
	},
	{
		name: "Maven/Gradle", v: maven.Versioning{}, supports: []ecosystem.FixKind{ecosystem.FixBumpParent, ecosystem.FixOverride},
		pkg: "com.fasterxml.jackson.core:jackson-databind", spec: "[2.13.0,)", installed: "2.13.0",
		published:    []string{"3.0.0", "2.17.0", "2.14.0", "2.13.5", "2.13.4", "2.13.0"},
		fixedInMinor: "2.13.4", fixedInMajor: "2.14.0", fixedPast: "3.0.0",
		want:     "override com.fasterxml.jackson.core:jackson-databind 2.13.0 → 2.13.4",
		wantMin:  "override com.fasterxml.jackson.core:jackson-databind 2.13.0 → 2.14.0",
		wantPast: "override com.fasterxml.jackson.core:jackson-databind 2.13.0 → 3.0.0 (major)",
	},
	{
		// uv lock --upgrade-package takes the version.
		name: "Python (uv)", v: pypi.Versioning{}, supports: []ecosystem.FixKind{ecosystem.FixLockMove, ecosystem.FixBumpParent, ecosystem.FixOverride},
		pkg: "urllib3", spec: ">=1.26.0", installed: "1.26.0",
		published:    []string{"2.2.0", "2.0.0", "1.27.0", "1.26.18", "1.26.17", "1.26.0"},
		fixedInMinor: "1.26.17", fixedInMajor: "1.27.0", fixedPast: "2.0.0",
		want:     "move urllib3 1.26.0 → 1.26.17 in the lockfile; override urllib3 1.26.0 → 1.26.17",
		wantMin:  "move urllib3 1.26.0 → 1.27.0 in the lockfile; override urllib3 1.26.0 → 1.27.0",
		wantPast: "move urllib3 1.26.0 → 2.0.0 in the lockfile (major); override urllib3 1.26.0 → 2.0.0 (major)",
	},
	{
		// poetry update takes no version.
		name: "Python (poetry)", v: pypi.Versioning{}, supports: []ecosystem.FixKind{ecosystem.FixLockMove, ecosystem.FixBumpParent, ecosystem.FixOverride},
		newestLockMove: true,
		pkg:            "urllib3", spec: ">=1.26.0", installed: "1.26.0",
		published:    []string{"2.2.0", "2.0.0", "1.27.0", "1.26.18", "1.26.17", "1.26.0"},
		fixedInMinor: "1.26.17", fixedInMajor: "1.27.0", fixedPast: "2.0.0",
		want:     "move urllib3 1.26.0 → 2.2.0 in the lockfile (major); override urllib3 1.26.0 → 1.26.17",
		wantMin:  "move urllib3 1.26.0 → 2.2.0 in the lockfile (major); override urllib3 1.26.0 → 1.27.0",
		wantPast: "move urllib3 1.26.0 → 2.2.0 in the lockfile (major); override urllib3 1.26.0 → 2.0.0 (major)",
	},
}

// A fix moves to the lowest fixed version in the installed minor, then
// major, version, and to the lowest fixed version past it, labelled
// major, only when no other is published. A lock move the tool makes
// without a version names where the tool moves it.
func TestPlanPrefersTheLowestFixedVersionInEachEcosystem(t *testing.T) {
	for _, c := range ecosystemCases {
		t.Run(c.name, func(t *testing.T) {
			g := ecosystem.Graph{Nodes: []ecosystem.GraphNode{
				{Name: "parent", Version: "1.0.0", Direct: true, Requires: []ecosystem.Edge{{Node: 1, Spec: c.spec}}},
				{Name: c.pkg, Version: c.installed},
			}}
			var releases []release
			for _, version := range c.published {
				releases = append(releases, release{version: version})
			}
			reg := registry{c.pkg: releases}
			for fixed, want := range map[string]string{c.fixedInMinor: c.want, c.fixedInMajor: c.wantMin, c.fixedPast: c.wantPast} {
				fixes, notes := remediation.Plan(remediation.Request{
					Graph: g, V: c.v, Node: 1, Fixed: fixed, Supports: c.supports, NewestLockMove: c.newestLockMove, Lookup: reg.lookup(),
				})
				if got := summary(fixes); got != want {
					t.Errorf("fixed in %s: fixes = %q (notes %q), want %q", fixed, got, notes, want)
				}
			}
		})
	}
}

// A parent's update moves it to its lowest version that takes a fixed
// version, inside its declared spec and past it, rather than its newest.
func TestPlanBumpsTheParentToItsLowestFixingVersion(t *testing.T) {
	reg := registry{
		"qs": qsReleases,
		"express": {
			{version: "6.0.0", requires: map[string]string{"qs": "^6.14.0"}},
			{version: "5.1.0", requires: map[string]string{"qs": "^6.14.0"}},
			{version: "5.0.0", requires: map[string]string{"qs": "^6.13.0"}},
			{version: "4.22.0", requires: map[string]string{"qs": "6.14.0"}},
			{version: "4.21.2", requires: map[string]string{"qs": "6.13.0"}},
			{version: "4.20.0", requires: map[string]string{"qs": "6.7.3"}},
			{version: "4.18.0", requires: map[string]string{"qs": "6.7.0"}},
			{version: "4.17.1", requires: map[string]string{"qs": "6.7.0"}},
		},
	}
	var asked int
	lookup := reg.lookup()
	requires := lookup.Requires
	lookup.Requires = func(name, version string) ([]ecosystem.DeclaredDependency, error) {
		asked++
		return requires(name, version)
	}
	fixes, _ := remediation.Plan(remediation.Request{
		Graph: expressGraph("6.7.0"), V: npm.Versioning{}, Node: 1, Fixed: "6.7.3", Supports: []ecosystem.FixKind{ecosystem.FixBumpParent}, Lookup: lookup,
		Declared: func(name string) string { return map[string]string{"express": "^4.17.0"}[name] },
	})
	want := "update express 4.17.1 → 4.20.0; update express 4.17.1 → 5.0.0 (major)"
	if got := summary(fixes); got != want {
		t.Fatalf("fixes = %q, want %q", got, want)
	}
	// A search, not a walk: each version may be a registry request.
	if asked > 6 {
		t.Errorf("asked about %d parent versions", asked)
	}
}
