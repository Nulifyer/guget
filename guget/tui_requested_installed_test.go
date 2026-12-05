package main

import (
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/model"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// A bare requirement whose lockfile installs a newer version shows both,
// so a ✓ row never reads as "1.5.4, up to date at 1.13.2".
func TestRequestedShowsTheInstalledVersionWhenTheLockfileMovedPastIt(t *testing.T) {
	cases := []struct {
		spec, resolved, current string
		lockBehind              bool
		want                    string
	}{
		{"1.5.4", "1.13.2", "1.13.2", false, "1.5.4 → 1.13.2"},
		{"1.13.2", "1.13.2", "1.13.2", false, "1.13.2"},
		{"^4.17.0", "4.17.21", "4.17.21", false, "^4.17.0"}, // the range says it
		{">=1.0, <2", "1.4.0", "1.4.0", false, ">=1.0, <2"}, // so does this one
		{"2.0.0", "1.5.0", "1.5.0", true, "2.0.0"},          // a stale lockfile is not an upgrade
		{"1.5.4", "", "1.5.4", false, "1.5.4"},              // nothing installed
	}
	for _, tc := range cases {
		r := &model.Row{Dep: ecosystem.Dependency{Spec: tc.spec, EffectiveSpec: tc.spec, Resolved: tc.resolved, Edit: ecosystem.EditSupport{Supported: true}}, Current: tc.current, LockBehind: tc.lockBehind}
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
