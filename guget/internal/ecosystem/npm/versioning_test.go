package npm

import "testing"

func TestVersioningMatches(t *testing.T) {
	for _, tc := range []struct {
		spec, version string
		match, ok     bool
	}{
		{"^1.2.0", "1.4.0", true, true},
		{"^1.2.0", "2.0.0", false, true},
		{"^1.2.0", "1.1.9", false, true},
		// includePrerelease is off: a prerelease matches only a comparator
		// with a prerelease on the same major.minor.patch.
		{"^1.2.0", "1.5.0-beta.1", false, true},
		{"^1.5.0-beta.0", "1.5.0-beta.1", true, true},
		{"^1.5.0-beta.0", "1.6.0-beta.1", false, true},
		{"^1.5.0-beta.0", "1.6.0", true, true},
		{"~1.2.3", "1.2.9", true, true},
		{"~1.2.3", "1.3.0", false, true},
		{"^0.2.3", "0.2.9", true, true},
		{"^0.2.3", "0.3.0", false, true},
		{"^0.0.3", "0.0.4", false, true},
		{"1.2.3", "1.2.3", true, true},
		{"1.2.3", "1.2.4", false, true},
		{"1.x", "1.9.0", true, true},
		{">=1.0.0 <2.0.0 || ^3.0.0", "3.1.0", true, true},
		{"*", "9.0.0", true, true},
		{"*", "9.0.0-rc.1", false, true},
		{"", "1.0.0", true, true},
		// npm reads ranges loosely: a leading v or = and leading zeros.
		{"^v1.2.0", "1.3.0", true, true},
		{">=01.2.0", "1.3.0", true, true},
		// Not ranges.
		{"latest", "1.0.0", false, false},
		{"workspace:*", "1.0.0", false, false},
		{"catalog:", "1.0.0", false, false},
		{"npm:other@^1.0.0", "1.0.0", false, false},
		{"github:user/repo", "1.0.0", false, false},
		{"file:../lib", "1.0.0", false, false},
		{"^1.0.0", "not-a-version", false, false},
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
		{"1.2.3", false, 1, 2, 3, true},
		{"v1.2.3", false, 1, 2, 3, true},
		{"1.2.3-beta.1", true, 1, 2, 3, true},
		{"1.2.3+build.5", false, 1, 2, 3, true},
		{"1.2", false, 0, 0, 0, false},
		{"latest", false, 0, 0, 0, false},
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

func TestExactVersioningMatches(t *testing.T) {
	for _, tc := range []struct {
		spec, version string
		match, ok     bool
	}{
		{"3.7.1", "3.7.1", true, true},
		{"3.7.1", "3.7.2", false, true},
		{"3.7.1", "v3.7.1", true, true},
		{"4.0.0-beta.2", "4.0.0-beta.2", true, true},
		{"^3.7.1", "3.7.1", false, false},
		{"latest", "3.7.1", false, false},
	} {
		match, ok := ExactVersioning{}.Matches(tc.spec, tc.version)
		if match != tc.match || ok != tc.ok {
			t.Errorf("Matches(%q, %q) = %v, %v; want %v, %v", tc.spec, tc.version, match, ok, tc.match, tc.ok)
		}
	}
	if !(ExactVersioning{}).Prerelease("4.0.0-beta.2") || (ExactVersioning{}).Prerelease("4.0.0") {
		t.Error("Prerelease")
	}
}
