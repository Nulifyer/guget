package cargo

import "testing"

func TestVersioningMatches(t *testing.T) {
	for _, tc := range []struct {
		spec, version string
		match, ok     bool
	}{
		// A bare version is a caret requirement.
		{"1.2.3", "1.9.0", true, true},
		{"1.2.3", "2.0.0", false, true},
		{"1.2.3", "1.2.2", false, true},
		{"0.4.19", "0.4.30", true, true},
		{"0.4.19", "0.5.0", false, true},
		{"0.0.3", "0.0.4", false, true},
		{"0.0", "0.0.9", true, true},
		{"1", "1.99.0", true, true},
		{"~1.2", "1.2.9", true, true},
		{"~1.2", "1.3.0", false, true},
		{"=1.2.3", "1.2.3", true, true},
		{"=1.2.3", "1.2.4", false, true},
		{">=1.2, <1.5", "1.4.9", true, true},
		{">=1.2, <1.5", "1.5.0", false, true},
		{"1.*", "1.8.0", true, true},
		{"*", "3.0.0", true, true},
		// A prerelease matches only a comparator naming a prerelease of
		// the same major.minor.patch.
		{"1.2.3", "1.3.0-alpha.1", false, true},
		{"*", "3.0.0-rc.1", false, true},
		{"^1.3.0-alpha.1", "1.3.0-alpha.2", true, true},
		{"^1.3.0-alpha.1", "1.4.0-alpha.1", false, true},
		// Not requirements Cargo reads, or not full versions.
		{"", "1.0.0", false, false},
		{"1.2.3 1.4", "1.0.0", false, false},
		{"^1.0", "1.0", false, false},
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
		{"1.2", false, 1, 2, 0, true},
		{"1.2.3-alpha.1", true, 1, 2, 3, true},
		{"1.2.3+meta", false, 1, 2, 3, true},
		{"1.*", false, 0, 0, 0, false},
		{"v1.2.3", false, 0, 0, 0, false},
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

func TestExactPin(t *testing.T) {
	for spec, want := range map[string]bool{
		"=1.2.3":        true,
		"= 1.2.3":       true,
		"=1.2.3-beta.1": true,
		"=1.2":          false, // the patch may still move
		"1.2.3":         false,
		"^1.2.3":        false,
		"=1.2.3, <2":    false,
		">=1.2.3":       false,
		"*":             false,
		"":              false,
	} {
		if got := exactPin(spec); got != want {
			t.Errorf("exactPin(%q) = %v, want %v", spec, got, want)
		}
	}
}
