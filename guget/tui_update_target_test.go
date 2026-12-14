package main

import (
	"strings"
	"testing"

	text "github.com/nulifyer/guget/internal/ui/text"
)

// testFeedPackage is a package on newActionTestAppFeed's feed with versions
// given as "2.0.0", or "2.0.0@net9.0" for a version only that framework
// can use.
func testFeedPackage(id string, specs ...string) goldenFeedPackage {
	p := goldenFeedPackage{id: id}
	for _, spec := range specs {
		version, framework, _ := strings.Cut(spec, "@")
		v := goldenFeedVersion{version: version}
		if framework != "" {
			v.frameworks = []string{framework}
		}
		p.versions = append(p.versions, v)
	}
	return p
}

// netProject is a net8.0 project referencing each name at its version.
func netProject(refs ...string) string {
	var b strings.Builder
	b.WriteString(`<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup>`)
	for i := 0; i+1 < len(refs); i += 2 {
		b.WriteString(`<PackageReference Include="` + refs[i] + `" Version="` + refs[i+1] + `"/>`)
	}
	b.WriteString(`</ItemGroup></Project>`)
	return b.String()
}

// setRowPolicy reassesses the rows of m under policy.
func setRowPolicy(m *App, policy UpdateTarget) {
	m.updateTarget = policy
	for _, p := range m.eco.projects {
		p.updateTarget = policy
	}
	m.rebuildPackageRows()
}

// Issue #14: a preview reference sees the next preview under the default,
// a stable reference does not.
func TestTUIRowsFollowThePrereleaseRule(t *testing.T) {
	feed := []string{"10.6.0", "10.7.0", "11.0.0-preview.6", "11.0.0-preview.7"}
	m, _, _ := newActionTestAppFeed(t, netProject("A", "11.0.0-preview.6", "B", "10.6.0"), []goldenFeedPackage{testFeedPackage("A", feed...), testFeedPackage("B", feed...)})
	m.selectPackageByName("A")
	if row := selectedRow(m); row.eco.Update != "11.0.0-preview.7" || row.statusIcon() != "↑" {
		t.Fatalf("preview reference: update %s icon %s", row.eco.Update, row.statusIcon())
	}
	m.selectPackageByName("B")
	if row := selectedRow(m); row.eco.Update != "10.7.0" || availableVersionText(row) != "10.7.0" {
		t.Fatalf("stable reference: update %s available %q", row.eco.Update, availableVersionText(row))
	}
	setRowPolicy(m, UpdateTargetCompatible)
	m.selectPackageByName("B")
	if row := selectedRow(m); row.eco.Update != "11.0.0-preview.7" {
		t.Fatalf("compatible: update %s available %q", row.eco.Update, availableVersionText(row))
	}
}

// Only an incompatible newer version exists: that is not an update.
func TestTUIIncompatibleOnlyUpdateIsNotOffered(t *testing.T) {
	m, messages, path := newActionTestAppFeed(t, netProject("A", "1.0.0"), []goldenFeedPackage{testFeedPackage("A", "1.0.0", "2.0.0@net9.0", "3.0.0@net9.0")})
	m.selectPackageByName("A")
	row := selectedRow(m)
	if row.eco.Update != "" || row.statusIcon() != "✓" || row.eco.Stable != "3.0.0" {
		t.Fatalf("update %q icon %s stable %q", row.eco.Update, row.statusIcon(), row.eco.Stable)
	}
	before := readFile(t, path)
	if cmd := m.updatePackage(false, scopeSelected); cmd != nil || readFile(t, path) != before || !strings.Contains(m.ctx.StatusLine, "Nothing newer") {
		t.Fatalf("status %q", m.ctx.StatusLine)
	}
	// a takes the latest stable version, whatever the frameworks.
	executeActionCmd(t, m, m.updatePackage(true, scopeSelected))
	finishActionReload(t, m, messages)
	if !strings.Contains(readFile(t, path), `Include="A" Version="3.0.0"`) {
		t.Fatalf("a did not take the stable version: %s", readFile(t, path))
	}
}

func TestTUIQuickUpdateNeverLowersAPrerelease(t *testing.T) {
	m, messages, path := newActionTestAppFeed(t, netProject("A", "3.0.0-beta"), []goldenFeedPackage{testFeedPackage("A", "1.0.0", "2.0.0", "3.0.0-beta")})
	m.selectPackageByName("A")
	before := readFile(t, path)
	for _, stable := range []bool{false, true} {
		if cmd := m.updatePackage(stable, scopeSelected); cmd != nil {
			executeActionCmd(t, m, cmd)
			finishActionReload(t, m, messages)
		}
	}
	if after := readFile(t, path); before != after {
		t.Fatalf("quick update lowered a prerelease: %s", after)
	}
	if row := selectedRow(m); row.eco.Update != "" || row.statusIcon() != "✓" {
		t.Fatalf("icon %s", row.statusIcon())
	}
}

func TestTUIDeprecationFollowsTheInstalledVersion(t *testing.T) {
	for _, deprecated := range []bool{false, true} {
		a := testFeedPackage("A", "1.0.0", "2.0.0")
		a.versions[1].deprecation, a.versions[1].alternate = "2.0.0 is broken", "A2"
		if deprecated {
			a.versions[0].deprecation, a.versions[0].alternate = "1.0.0 is legacy", "A2"
		}
		m, _, _ := newActionTestAppFeed(t, netProject("A", "1.0.0"), []goldenFeedPackage{a})
		m.selectPackageByName("A")
		row := selectedRow(m)
		detail := text.Strip(m.renderEcoDetail(row))
		if !deprecated && (row.eco.Deprecated != "" || strings.Contains(detail, "~ deprecated")) {
			t.Fatalf("installed 1.0.0 is not deprecated:\n%s", detail)
		}
		if deprecated && (row.eco.Deprecated == "" || !strings.Contains(detail, "1.0.0 is legacy") || !strings.Contains(detail, "A2")) {
			t.Fatalf("deprecated=%q detail=%s", row.eco.Deprecated, detail)
		}
	}
}

func TestTUIPickerDefaultFollowsThePolicy(t *testing.T) {
	m, _, _ := newActionTestAppFeed(t, netProject("A", "2.0.0-beta"), []goldenFeedPackage{testFeedPackage("A", "1.0.0", "2.0.0-beta", "2.0.0-rc")})
	m.selectPackageByName("A")
	row := selectedRow(m)
	info := m.cachedEcoPackage(ecoPackageKey(m.selectedEco(), row.eco.Dep.Source, "A"))
	if info == nil {
		executeActionCmd(t, m, m.awaitEcoPackage("versions", row, m.selectedEco(), row.eco.Dep.Source, "A"))
	} else {
		executeActionCmd(t, m, m.openEcoVersionPicker(row, *info))
	}
	if !m.ecoPicker.active || m.ecoPicker.info.Versions[m.ecoPicker.cursor].Version != "2.0.0-rc" {
		t.Fatalf("picker default: active=%v cursor=%d", m.ecoPicker.active, m.ecoPicker.cursor)
	}
}

// A preview reference follows previews only until a newer stable ships; then
// u offers the stable, never an older one and never the next major's preview.
func TestTUIPreviewReferenceMovesToTheNewerStable(t *testing.T) {
	m, messages, path := newActionTestAppFeed(t, netProject("A", "11.0.0-preview.6"), []goldenFeedPackage{testFeedPackage("A", "10.7.0", "11.0.0-preview.6", "11.0.0-preview.7", "11.0.0", "12.0.0-preview.1")})
	m.selectPackageByName("A")
	if row := selectedRow(m); row.eco.Update != "11.0.0" || row.statusIcon() != "↑" {
		t.Fatalf("update %s icon %s", row.eco.Update, row.statusIcon())
	}
	executeActionCmd(t, m, m.updatePackage(false, scopeSelected))
	finishActionReload(t, m, messages)
	if !strings.Contains(readFile(t, path), `Include="A" Version="11.0.0"`) {
		t.Fatalf("u did not take the newer stable: %s", readFile(t, path))
	}
}
