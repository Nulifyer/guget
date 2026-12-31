package pypi

import "testing"

// TestSameUVRange has pairs of specifiers, and whether uv 0.14 takes uv.lock
// as up to date when an edit turns one into the other.
func TestSameUVRange(t *testing.T) {
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{">=3.0,<4.0", "~=3.0", true}, {">=3.0", ">=3", true}, {"<4,>=3", ">=3,<4", true}, {">=3,>=2", ">=3", true},
		{">=3,!=2.0", ">=3", true}, {"!=3.1,>=3", ">=3,!=3.1.0", true}, {"~=3.1.0", ">=3.1,<3.2", true}, {"~=3.1.0", "==3.1.*,>=3.1", true},
		{"==3.7", ">=3.7,<=3.7", false}, {"==3.7", "===3.7", false}, {"==3.*", ">=3,<4", false}, {"==3.*", "~=3.0", false},
		{">=3", ">=3.0,<5000000,<6000000", false}, {"", ">=0", false}, {">3.0,<4", ">=3.0.1,<4", false},
	} {
		if got := sameUVRange(c.a, c.b); got != c.same {
			t.Errorf("%q and %q: %v", c.a, c.b, got)
		}
	}
}

// TestUVRangeAllows has what uv 0.14 locks of a at 1.0, 1.0+cu1, 1.0+cu2, and
// 1.1 for a specifier.
func TestUVRangeAllows(t *testing.T) {
	var all []Version
	for _, s := range []string{"1.0", "1.0+cu1", "1.0+cu2", "1.1"} {
		v, err := ParseVersion(s)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, v)
	}
	for spec, want := range map[string]string{
		"==1.0": "1.0+cu2", "<=1.0": "1.0+cu2", ">=1.0,<=1.0": "1.0+cu2", "!=1.1": "1.0+cu2", "~=1.0,!=1.1": "1.0+cu2", "~=1.0": "1.1",
		"===1.0": "1.0", "==1.0+cu1": "1.0+cu1", "!=1.0+cu2,<1.1": "1.0+cu1", ">1.0,<1.1": "", "!=1.0,<1.1": "",
	} {
		c, err := parseConstraint(spec)
		if err != nil {
			t.Fatal(err)
		}
		in, ok := uvRangeOf(c)
		got := ""
		for _, v := range all {
			if in.allows(v) {
				got = v.String()
			}
		}
		if !ok || got != want {
			t.Errorf("%s takes %q, want %q (read %v)", spec, got, want, ok)
		}
	}
}
