package maven

import "testing"

func TestVersioningMatches(t *testing.T) {
	for _, tc := range []struct {
		spec, version string
		match, ok     bool
	}{
		// A plain version matches itself under ComparableVersion.
		{"1.0", "1.0", true, true},
		{"1.0", "1.0.0", true, true},
		{"1.0", "1.0.Final", true, true},
		{"1.0", "1.1", false, true},
		// Ranges.
		{"[1.0,2.0)", "1.5", true, true},
		{"[1.0,2.0)", "2.0", false, true},
		{"[1.0,2.0)", "2.0-alpha1", true, true},
		{"(1.0,2.0]", "1.0", false, true},
		{"(1.0,2.0]", "2.0", true, true},
		{"[1.0,)", "99", true, true},
		{"(,1.0]", "0.9", true, true},
		{"(,1.0]", "1.0.1", false, true},
		{"[1.5]", "1.5", true, true},
		{"[1.5]", "1.5.1", false, true},
		{"(,1.0],[1.2,)", "1.1", false, true},
		{"(,1.0],[1.2,)", "1.3", true, true},
		{"[1.0, 2.0)", "1.5", true, true},
		// Gradle forms.
		{"1.+", "1.9.3", true, true},
		{"1.+", "2.0", false, true},
		{"1.2.+", "1.2.7", true, true},
		{"1.2.+", "1.20.0", false, true},
		{"+", "5.0", true, true},
		{"1.0!!", "1.0", true, true},
		{"1.0!!", "1.1", false, true},
		{"[1.0,2.0)!!1.5", "1.7", true, true},
		// Not judged.
		{"latest.release", "1.0", false, false},
		{"RELEASE", "1.0", false, false},
		{"${junit.version}", "1.0", false, false},
		{"", "1.0", false, false},
		{"[2.0,1.0]", "1.5", false, false},
		{"(1.0)", "1.0", false, false},
		{"[1.0,2.0", "1.5", false, false},
		{"1.0", "[1.0]", false, false},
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
		{"5.3.9", false, 5, 3, 9, true},
		{"31.1-jre", false, 31, 1, 0, true},
		{"2.0-M3", true, 2, 0, 0, true},
		{"1.0.0-SNAPSHOT", true, 1, 0, 0, true},
		{"1.0.0.Final", false, 1, 0, 0, true},
		{"20230227", false, 20230227, 0, 0, true},
		{"5.0.0.RC1", true, 5, 0, 0, true},
		{"r09", false, 0, 0, 0, false},
		{"[1.0,2.0)", false, 0, 0, 0, false},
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
