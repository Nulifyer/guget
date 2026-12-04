package gomod

import "testing"

func TestVersioningMatches(t *testing.T) {
	const pseudo = "v1.2.4-0.20230101000000-abcdefabcdef"
	for _, tc := range []struct {
		spec, version string
		match, ok     bool
	}{
		// A go.mod version is a minimum within its major version.
		{"v1.2.3", "v1.2.3", true, true},
		{"v1.2.3", "v1.9.0", true, true},
		{"v1.2.3", "v1.2.2", false, true},
		{"v1.2.3", "v2.0.0", false, true},
		{"v0.4.0", "v0.9.0", true, true},
		{"v0.4.0", "v1.0.0", false, true},
		// +incompatible stays on its side.
		{"v2.0.0+incompatible", "v3.1.0+incompatible", false, true},
		{"v2.0.0+incompatible", "v2.1.0+incompatible", true, true},
		{"v2.0.0+incompatible", "v2.1.0", false, true},
		{"v1.2.3", "v1.3.0+incompatible", false, true},
		// Prereleases, pseudo-versions among them, only for a prerelease.
		{"v1.2.3", "v1.3.0-rc.1", false, true},
		{"v1.2.3", pseudo, false, true},
		{pseudo, "v1.2.4", true, true},
		{pseudo, "v1.2.5-0.20240101000000-abcdefabcdef", true, true},
		{"v1.3.0-rc.1", "v1.3.0-rc.2", true, true},
		// Not semantic versions.
		{"1.2.3", "v1.2.3", false, false},
		{"v1.2.3", "latest", false, false},
	} {
		match, ok := Versioning{}.Matches(tc.spec, tc.version)
		if match != tc.match || ok != tc.ok {
			t.Errorf("Matches(%q, %q) = %v, %v; want %v, %v", tc.spec, tc.version, match, ok, tc.match, tc.ok)
		}
	}
}

func TestVersioningPrereleaseAndRelease(t *testing.T) {
	for _, tc := range []struct {
		version             string
		pre                 bool
		major, minor, patch int
		ok                  bool
	}{
		{"v1.2.3", false, 1, 2, 3, true},
		{"v1.2", false, 1, 2, 0, true},
		{"v2.0.0+incompatible", false, 2, 0, 0, true},
		{"v1.3.0-rc.1", true, 1, 3, 0, true},
		{"v0.0.0-20230101000000-abcdefabcdef", true, 0, 0, 0, true},
		{"v1.2.4-0.20230101000000-abcdefabcdef", true, 1, 2, 4, true},
		{"1.2.3", false, 0, 0, 0, false},
	} {
		if got := (Versioning{}).Prerelease(tc.version); got != tc.pre {
			t.Errorf("Prerelease(%q) = %v", tc.version, got)
		}
		major, minor, patch, ok := Versioning{}.Release(tc.version)
		if major != tc.major || minor != tc.minor || patch != tc.patch || ok != tc.ok {
			t.Errorf("Release(%q) = %d.%d.%d %v", tc.version, major, minor, patch, ok)
		}
	}
}
