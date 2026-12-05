package main

import (
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/model"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// A bare requirement or a range whose lockfile installs a newer version
// than it names shows both, so a ✓ row never reads as "1.5.4, up to date
// at 1.13.2", and an npm row reads differently before and after u.
func TestRequestedShowsTheInstalledVersionWhenTheLockfileMovedPastIt(t *testing.T) {
	cases := []struct {
		spec, resolved, current string
		lockBehind              bool
		want                    string
	}{
		{"1.5.4", "1.13.2", "1.13.2", false, "1.5.4 → 1.13.2"},
		{"1.13.2", "1.13.2", "1.13.2", false, "1.13.2"},
		{"^5.3.3", "5.9.3", "5.9.3", false, "^5.3.3 → 5.9.3"},
		{"^5.3.3", "5.3.3", "5.3.3", false, "^5.3.3"},               // at the range's base
		{">=1.0, <2", "1.4.0", "1.4.0", false, ">=1.0, <2 → 1.4.0"}, // a floor of two parts
		{"~0.21", "0.21.4", "0.21.4", false, "~0.21 → 0.21.4"},
		{"latest", "5.9.3", "5.9.3", false, "latest"}, // no version to compare
		{"2.0.0", "1.5.0", "1.5.0", true, "2.0.0"},    // a stale lockfile is not an upgrade
		{"^2.0.0", "1.5.0", "1.5.0", true, "^2.0.0"},  // nor for a range
		{"1.5.4", "", "1.5.4", false, "1.5.4"},        // nothing installed
	}
	project := &model.Project{Adapter: versioningAdapter{v: npm.Versioning{}}}
	for _, tc := range cases {
		r := &model.Row{Dep: ecosystem.Dependency{Spec: tc.spec, EffectiveSpec: tc.spec, Resolved: tc.resolved, Edit: ecosystem.EditSupport{Supported: true}}, Current: tc.current, LockBehind: tc.lockBehind, Refs: []model.Ref{{Project: project}}}
		if got, _ := requestedText(r); got != tc.want {
			t.Errorf("%s with %q installed: got %q, want %q", tc.spec, tc.resolved, got, tc.want)
		}
	}
}

// A NuGet reference to a version the feed does not list, newer than every
// version it does, is ? with "Not listed" in the detail, never ✓.
func TestNuGetVersionNoSourceListsIsUnchecked(t *testing.T) {
	m, _, _ := newActionTestApp(t, `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="99.0.0" /><PackageReference Include="B" Version="1.0.0" /></ItemGroup></Project>`)
	m.packages.cursor = rowNamed(t, m, "A")
	row := m.packages.rows[m.packages.cursor]
	if got := row.model().Status(); got != model.StatusUnchecked {
		t.Fatalf("A 99.0.0 status %s, want unchecked", got)
	}
	m.refreshDetail()
	detail := strings.Join(strings.Fields(text.Strip(m.renderEcoDetail(row))), " ")
	if !strings.Contains(detail, "Not listed 99.0.0 is not listed by any source") {
		t.Fatalf("detail:\n%s", detail)
	}
	// u and a say the same, never "up to date".
	for _, useStable := range []bool{false, true} {
		m.ctx.StatusLine = ""
		m.updatePackage(useStable, scopeSelected)
		if !strings.Contains(m.ctx.StatusLine, "A 99.0.0 is not listed by any source; v picks a version") {
			t.Errorf("useStable %v: status %q", useStable, m.ctx.StatusLine)
		}
	}
}

// Once u has installed the newest version in range, Available no longer
// offers it: an npm row at 5.9.3 whose next major is 7.0.2 shows (7.0.2).
func TestAvailableDropsTheTargetAlreadyInstalled(t *testing.T) {
	project := &model.Project{Adapter: versioningAdapter{v: npm.Versioning{}}}
	cases := []struct {
		current, target, update, stable string
		want                            string
	}{
		{"5.3.3", "5.9.3", "5.9.3", "7.0.2", "5.9.3 (7.0.2)"}, // before u
		{"5.9.3", "5.9.3", "", "7.0.2", "(7.0.2)"},            // after u
		{"7.0.2", "7.0.2", "", "", "7.0.2"},                   // up to date
	}
	for _, tc := range cases {
		r := &model.Row{Current: tc.current, Target: tc.target, Update: tc.update, Stable: tc.stable, Refs: []model.Ref{{Project: project}}}
		if got := availableText(r); got != tc.want {
			t.Errorf("at %s: Available %q, want %q", tc.current, got, tc.want)
		}
		target, stable := availableParts(r)
		if got := strings.TrimSpace(text.Strip(target + " " + stable)); got != tc.want {
			t.Errorf("at %s: styled Available %q, want %q", tc.current, got, tc.want)
		}
	}
}

// A narrow Requested column cuts the request, never the installed version
// the arrow is there to show.
func TestRequestedCellKeepsTheInstalledVersion(t *testing.T) {
	cases := []struct {
		text string
		room int
		want string
	}{
		{"1.0.150 → 1.0.229", 17, "1.0.150 → 1.0.229"},
		{"1.0.150 → 1.0.229", 16, "1.0.1… → 1.0.229"},
		{"^5.3.3 → 5.9.3", 11, "→ 5.9.3"},
		{">=1.0, <2.0.0", 9, ">=1.0,..."},
	}
	for _, tc := range cases {
		if got := text.Strip(fitRequested(tc.text, tc.room)); got != tc.want {
			t.Errorf("fitRequested(%q, %d) = %q, want %q", tc.text, tc.room, got, tc.want)
		}
	}
}
