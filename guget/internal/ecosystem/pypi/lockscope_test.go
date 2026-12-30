package pypi

import "testing"

func TestLockScopeTakes(t *testing.T) {
	for _, tc := range []struct {
		python, requires string
		openEnded        bool
		fits, ok         bool
	}{
		{">=3.9", "", false, true, true},
		{">=3.9", ">=2.7, !=3.0.*, !=3.1.*", false, true, true},
		{">=3.9", ">=2.7,!=3.10.*", false, false, true},
		{">=3.9", ">=3.10", false, false, true},
		{">=3.9", ">=3.8,<4.0", false, false, true},
		{">=3.9", ">=3.8,<4.0", true, true, true}, // PDM
		{"^3.9", ">=3.8,<4.0", false, true, true},
		{"^3.9", ">=3.8,<3.13", false, false, true},
		{"~3.9", ">=3.8,<3.10", false, true, true},
		{">=3.9", ">=3.6.*", false, false, false},
		{"3.9 || 3.11", ">=3.6", false, false, false},
	} {
		s := newLockScope(tc.python)
		if s != nil {
			s.openEnded = tc.openEnded
		}
		if fits, ok := s.takes(tc.requires); fits != tc.fits || ok != tc.ok {
			t.Errorf("python %s, requires %q: fits=%v ok=%v", tc.python, tc.requires, fits, ok)
		}
	}
}

func TestPrereleaseRanges(t *testing.T) {
	for spec, want := range map[string]bool{
		"<2.0a.0,>=1.12.36": true, "<3.0.0dev": true, "!=4.0.0a1": true, ">=1": true, "": true,
		">=0.43.0dev0": false, "==0.46b0": false, "<=3.1.0-dev0,>=3.0": false, ">1.0rc1": false, "~=1.0b2": false,
	} {
		if _, why := newLockDep("p", spec); (why == "") != want {
			t.Errorf("%q: %q", spec, why)
		}
	}
}
