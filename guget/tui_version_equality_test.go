package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// registrationPackage is A with 2.0.0, 1.5.0, and a vulnerable 1.0.0.
func registrationPackage(id string) goldenFeedPackage {
	return goldenFeedPackage{id: id, versions: []goldenFeedVersion{{version: "1.0.0", vulnerable: 3}, {version: "1.5.0"}, {version: "2.0.0"}}}
}

// useNuGetFeed makes a feed with 1.0.0, 1.5.0 and 2.0.0 of each of ids the
// only source of the projects under root.
func useNuGetFeed(t *testing.T, root string, ids ...string) {
	t.Helper()
	packages := make([]goldenFeedPackage, len(ids))
	for i, id := range ids {
		packages[i] = registrationPackage(id)
	}
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+newGoldenFeed(t, packages, false).indexURL()+`"/></packageSources></configuration>`)
}

func TestShortInstalledVersionMatchesRegistrationVersion(t *testing.T) {
	m, _, _ := newActionTestAppFeed(t, netProject("A", "1.0"), []goldenFeedPackage{registrationPackage("A")})
	m.selectPackageByName("A")
	row := selectedRow(m)
	if !row.eco.Vulnerable() {
		t.Fatal("installed 1.0 is the vulnerable registration version 1.0.0")
	}
	if got := currentVersionText(row); got != "1.0" {
		t.Fatalf("the Requested column changed to %q", got)
	}
}

func TestAllProjectsViewComparesVersionsByNuGetEquality(t *testing.T) {
	m, _, _ := newActionTestAppFiles(t, map[string]string{
		"A/A.csproj": netProject("A", "1.0"),
		"B/B.csproj": netProject("A", "1.0.0"),
	}, []goldenFeedPackage{registrationPackage("A")})
	m.projects.cursor = 0
	m.rebuildPackageRows()
	m.selectPackageByName("A")
	row := selectedRow(m)
	if row.eco.Diverged {
		t.Fatal("1.0 and 1.0.0 are the same version, not a divergence")
	}
	if !row.eco.Vulnerable() {
		t.Fatal("the shared vulnerable version must be flagged")
	}
}

func TestFloatingRequestUsesTheVersionRestoreSelects(t *testing.T) {
	m, _, _ := newActionTestAppFeed(t, netProject("A", "1.*", "B", "(,0.5]"), []goldenFeedPackage{registrationPackage("A"), registrationPackage("B")})
	for _, row := range m.packages.rows {
		switch row.name {
		case "A":
			// 1.* is a hold with 2.0.0 past it, so the column tags it "pin".
			if row.eco.Current != "1.5.0" || currentVersionText(row) != "1.* pin" {
				t.Fatalf("1.* resolved to %q and shows %q", row.eco.Current, currentVersionText(row))
			}
			if row.statusIcon() != "⇑" {
				t.Fatalf("1.* at 1.5.0 with 2.0.0 past it shows %q", row.statusIcon())
			}
		case "B":
			if currentVersionText(row) != "(,0.5]" || row.statusIcon() == "↑" {
				t.Fatalf("an unsatisfiable request must stay unknown: current %q icon %q", row.eco.Current, row.statusIcon())
			}
		}
	}
}

func TestQuickUpdateTreatsShortVersionAsCurrent(t *testing.T) {
	m, _, path := newActionTestApp(t, netProject("A", "2.0"))
	m.selectPackageByName("A")
	before := readFile(t, path)
	if cmd := afterSettle(m, m.updatePackage(scopeSelected)); cmd != nil {
		t.Fatal("an update to the version already requested scheduled work")
	}
	if !strings.HasPrefix(m.ctx.StatusLine, "Nothing newer for A") {
		t.Fatalf("status = %q", m.ctx.StatusLine)
	}
	if readFile(t, path) != before {
		t.Fatal("project changed")
	}
}

func TestUnlistedInstalledVersionStaysVisible(t *testing.T) {
	// The installed unlisted version still shows, with its vulnerabilities.
	a := registrationPackage("A")
	a.versions[0].unlisted = true
	m, _, _ := newActionTestAppFeed(t, netProject("A", "1.0.0"), []goldenFeedPackage{a})
	m.selectPackageByName("A")
	if row := selectedRow(m); !row.eco.Vulnerable() || currentVersionText(row) != "1.0.0" {
		t.Fatal("an unlisted installed version must stay visible and flagged")
	}
}
