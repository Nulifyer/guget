package remediation_test

import (
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/remediation"
)

// An advisory's range decides what a version fixes, so a version of a
// newer line that is affected again does not count, though it is past the
// fixed version of the installed line.
func TestFixesReadsTheAdvisoryRange(t *testing.T) {
	v := npm.New(npm.Options{}).Versioning()
	for _, tc := range []struct {
		name   string
		adv    ecosystem.Advisory
		target string
		want   bool
	}{
		{"past the fixed version", ecosystem.Advisory{ID: "A", Range: "<5.4.15", Fixed: "5.4.15"}, "5.4.15", true},
		{"before it", ecosystem.Advisory{ID: "A", Range: "<5.4.15", Fixed: "5.4.15"}, "5.4.14", false},
		{"affected again in the next major", ecosystem.Advisory{ID: "A", Range: "<5.4.15 || >=6.0.0 <6.0.12", Fixed: "5.4.15"}, "6.0.1", false},
		{"past both ranges", ecosystem.Advisory{ID: "A", Range: "<5.4.15 || >=6.0.0 <6.0.12", Fixed: "5.4.15"}, "6.0.12", true},
		{"spaces and commas", ecosystem.Advisory{ID: "A", Range: ">= 5.0.0, <= 5.4.14"}, "5.4.15", true},
		{"every version", ecosystem.Advisory{ID: "A", Range: "*"}, "9.0.0", false},
		{"a range it cannot read", ecosystem.Advisory{ID: "A", Range: "^5.0.0", Fixed: "5.4.15"}, "5.4.15", true},
		{"nothing known", ecosystem.Advisory{ID: "A"}, "9.0.0", false},
		{"not a move up", ecosystem.Advisory{ID: "A", Range: ">=5.1.0 <5.2.0"}, "5.0.0", false},
		{"no target", ecosystem.Advisory{ID: "A", Range: "<5.4.15"}, "", false},
	} {
		if got := remediation.Fixes(v, "5.1.4", tc.target, tc.adv, nil); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A registry that lists advisories per version (NuGet) is taken at its
// word, and a version it does not list fixes nothing that can be told.
func TestFixesReadsTheVersionsAdvisories(t *testing.T) {
	v := npm.New(npm.Options{}).Versioning()
	adv := ecosystem.Advisory{URL: "https://example.test/GHSA-1"}
	versions := []ecosystem.PublishedVersion{
		{Version: "2.0.0"},
		{Version: "1.2.0", Advisories: []ecosystem.Advisory{adv}},
		{Version: "1.1.0", Advisories: []ecosystem.Advisory{adv}},
	}
	for target, want := range map[string]bool{"1.2.0": false, "2.0.0": true, "3.0.0": false} {
		if got := remediation.Fixes(v, "1.1.0", target, adv, versions); got != want {
			t.Errorf("%s: %v, want %v", target, got, want)
		}
	}
}

func TestLowestFixingIsAVersionTheProjectCanInstall(t *testing.T) {
	v := npm.New(npm.Options{}).Versioning()
	advisories := []ecosystem.Advisory{
		{ID: "A", Range: "<1.2.0", Fixed: "1.2.0"},
		{ID: "B", Range: "<1.3.0", Fixed: "1.3.0"},
		{ID: "C", Informational: "unmaintained"},
	}
	versions := []ecosystem.PublishedVersion{
		{Version: "2.0.0"},
		{Version: "1.5.0"},
		{Version: "1.4.0", Compat: ecosystem.Incompatible},
		{Version: "1.3.1", Unlisted: true},
		{Version: "1.3.0-beta.1", Prerelease: true},
		{Version: "1.2.0"},
	}
	if got := remediation.LowestFixing(v, "1.0.0", advisories, versions); got != "1.5.0" {
		t.Errorf("lowest %q, want 1.5.0", got)
	}
	advisories = append(advisories, ecosystem.Advisory{ID: "D"})
	if got := remediation.LowestFixing(v, "1.0.0", advisories, versions); got != "" {
		t.Errorf("lowest %q for an advisory with no known fix", got)
	}
}
