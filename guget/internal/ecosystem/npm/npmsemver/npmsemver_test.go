package npmsemver

import (
	"errors"
	"slices"
	"testing"
)

func TestParse(t *testing.T) {
	cases := []struct {
		in, want string
		ok       bool
	}{
		{"1.2.3", "1.2.3", true},
		{" v1.2.3 ", "1.2.3", true},
		{"=v1.2.3", "1.2.3", true},
		{"==1.2.3", "1.2.3", true},
		{"1.2.3-beta.1+build.5", "1.2.3-beta.1", true},
		{"1.2.3-0abc", "1.2.3-0abc", true},
		{"1.2.3--", "1.2.3--", true},
		{"1.2", "", false},
		{"01.2.3", "", false},
		{"1.2.3-01", "", false},
		{"1.2.3-", "", false},
		{"1.2.3+", "", false},
		{"1.2.3.4", "", false},
		{"9007199254740992.0.0", "", false},
		{"9007199254740991.0.0", "9007199254740991.0.0", true},
		{"latest", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		v, err := Parse(c.in)
		if (err == nil) != c.ok {
			t.Errorf("Parse(%q) error = %v, want ok=%v", c.in, err, c.ok)
			continue
		}
		if err != nil {
			if !errors.Is(err, ErrInvalidVersion) {
				t.Errorf("Parse(%q) error %v does not wrap ErrInvalidVersion", c.in, err)
			}
			continue
		}
		if got := v.String(); got != c.want {
			t.Errorf("Parse(%q).String() = %q, want %q", c.in, got, c.want)
		}
	}
	if v := MustParse("1.0.0+exp.sha.5114f85"); !slices.Equal(v.Build, []string{"exp", "sha", "5114f85"}) || v.IsPrerelease() {
		t.Errorf("build metadata = %v, prerelease = %v", v.Build, v.IsPrerelease())
	}
}

func TestCompare(t *testing.T) {
	// SemVer 2.0 §11 precedence example, in ascending order.
	ordered := []string{
		"1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-alpha.beta", "1.0.0-beta",
		"1.0.0-beta.2", "1.0.0-beta.11", "1.0.0-rc.1", "1.0.0", "1.0.1", "1.1.0", "2.0.0",
	}
	for i := range ordered {
		for j := range ordered {
			want := 0
			if i < j {
				want = -1
			} else if i > j {
				want = 1
			}
			if got := Compare(MustParse(ordered[i]), MustParse(ordered[j])); got != want {
				t.Errorf("Compare(%s, %s) = %d, want %d", ordered[i], ordered[j], got, want)
			}
		}
	}
	more := []struct {
		a, b string
		want int
	}{
		{"1.0.0+a", "1.0.0+b", 0},
		{"1.0.0-2", "1.0.0-10", -1},
		{"1.0.0-a", "1.0.0-B", 1}, // ASCII: uppercase before lowercase
		{"1.0.0-1", "1.0.0-a", -1},
		{"1.0.0-a.1", "1.0.0-a", 1},
		{"10.0.0", "9.0.0", 1},
	}
	for _, c := range more {
		if got := Compare(MustParse(c.a), MustParse(c.b)); got != c.want {
			t.Errorf("Compare(%s, %s) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

// TestParseRangeLoose checks the forms npm accepts in a dependency range
// but strict node-semver rejects. Expected values are node-semver 7.8's
// new Range(r, {loose: true}).range.
func TestParseRangeLoose(t *testing.T) {
	for in, want := range map[string]string{
		"1.2.3beta":    "1.2.3-beta",
		"01.2.3":       "1.2.3",
		"~01.2":        ">=1.2.0 <1.3.0-0",
		">= 1.0.0 foo": ">=1.0.0",
		"1.x foo || 2": ">=1.0.0 <2.0.0-0||>=2.0.0 <3.0.0-0",
		"^1.2.3beta":   ">=1.2.3-beta <2.0.0-0",
		"1.2.3-01":     "1.2.3-1",
		">1.2.3 <bar":  ">1.2.3",
	} {
		if _, err := ParseRange(in); err == nil {
			t.Errorf("strict ParseRange(%q) accepted it", in)
		}
		r, err := ParseRangeLoose(in)
		if err != nil {
			t.Errorf("ParseRangeLoose(%q): %v", in, err)
			continue
		}
		if got := r.String(); got != want {
			t.Errorf("ParseRangeLoose(%q) = %q, want %q", in, got, want)
		}
	}
	if _, err := ParseRangeLoose("foo"); err == nil {
		t.Error(`ParseRangeLoose("foo") accepted it`)
	}
}

func TestRangeString(t *testing.T) {
	// Expansions from node-semver's README.
	cases := map[string]string{
		"":              "",
		"*":             "",
		"x":             "",
		">=0.0.0":       "",
		"1.2.3":         "1.2.3",
		"=1.2.3":        "1.2.3",
		"v1.2.3":        "1.2.3",
		"1.2.3 - 2.3.4": ">=1.2.3 <=2.3.4",
		"1.2 - 2.3.4":   ">=1.2.0 <=2.3.4",
		"1.2.3 - 2.3":   ">=1.2.3 <2.4.0-0",
		"1.2.3 - 2":     ">=1.2.3 <3.0.0-0",
		"1.x":           ">=1.0.0 <2.0.0-0",
		"1.2.x":         ">=1.2.0 <1.3.0-0",
		"1":             ">=1.0.0 <2.0.0-0",
		"1.2":           ">=1.2.0 <1.3.0-0",
		"~1.2.3":        ">=1.2.3 <1.3.0-0",
		"~1.2":          ">=1.2.0 <1.3.0-0",
		"~1":            ">=1.0.0 <2.0.0-0",
		"~0.2.3":        ">=0.2.3 <0.3.0-0",
		"~1.2.3-beta.2": ">=1.2.3-beta.2 <1.3.0-0",
		"~>1.2.3":       ">=1.2.3 <1.3.0-0",
		"~ 1.2.3":       ">=1.2.3 <1.3.0-0",
		"^1.2.3":        ">=1.2.3 <2.0.0-0",
		"^0.2.3":        ">=0.2.3 <0.3.0-0",
		"^0.0.3":        ">=0.0.3 <0.0.4-0",
		"^1.2.3-beta.2": ">=1.2.3-beta.2 <2.0.0-0",
		"^0.0.3-beta":   ">=0.0.3-beta <0.0.4-0",
		"^1.2.x":        ">=1.2.0 <2.0.0-0",
		// >=0.0.0 becomes *, so the lower bound disappears.
		"^0.0.x":                          "<0.1.0-0",
		"^0.0":                            "<0.1.0-0",
		"^1.x":                            ">=1.0.0 <2.0.0-0",
		"^0.x":                            "<1.0.0-0",
		"^ 1.2.3":                         ">=1.2.3 <2.0.0-0",
		">1":                              ">=2.0.0",
		">1.2":                            ">=1.3.0",
		"<=1.2":                           "<1.3.0-0",
		"<=1":                             "<2.0.0-0",
		"<1.2":                            "<1.2.0-0",
		"> 1.2.3":                         ">1.2.3",
		"<*":                              "<0.0.0-0",
		">=1.2.3 <2.0.0":                  ">=1.2.3 <2.0.0",
		"1.2.7 || >=1.2.9 <2.0.0":         "1.2.7||>=1.2.9 <2.0.0",
		"^1.2.3+build":                    ">=1.2.3 <2.0.0-0",
		">=1.2.3 >=1.2.3":                 ">=1.2.3",
		"* || 1.2.3-beta":                 "",
		"<0.0.0-0 || 1.2.3":               "1.2.3",
		"<0.0.0-0 || <0.0.0-0":            "<0.0.0-0",
		"1.2.3 <0.0.0-0 >=1.0.0":          "<0.0.0-0",
		">=1.0.0 *":                       ">=1.0.0",
		">=1.0.0\t  <2":                   ">=1.0.0 <2.0.0-0",
		"1.x || >=2.5.0 || 5.0.0 - 7.2.3": ">=1.0.0 <2.0.0-0||>=2.5.0||>=5.0.0 <=7.2.3",
	}
	for in, want := range cases {
		r, err := ParseRange(in)
		if err != nil {
			t.Errorf("ParseRange(%q) error = %v", in, err)
			continue
		}
		if got := r.String(); got != want {
			t.Errorf("ParseRange(%q).String() = %q, want %q", in, got, want)
		}
	}
}

func TestParseRangeRejectsNonSemverSpecifiers(t *testing.T) {
	for _, in := range []string{
		"latest", "next", "beta", "workspace:*", "workspace:^1.2.3", "catalog:", "catalog:react18",
		"npm:react@^18.0.0", "file:../lib", "link:../lib", "portal:../lib",
		"git+https://github.com/user/repo.git#v1.2.3", "github:user/repo", "user/repo#semver:^1.0.0",
		"https://example.com/pkg-1.2.3.tgz", "1.2.3.4", "01.2.3", "^01.2", ">=a", "=1.2.3 - 2",
		// A wildcard before a number is not expanded (node-semver 7.8).
		"*.2.3", "1.X.3",
		// Every comparator must be valid even after a null set.
		"<* -",
	} {
		_, err := ParseRange(in)
		if err == nil {
			t.Errorf("ParseRange(%q) succeeded, want an error", in)
			continue
		}
		if !errors.Is(err, ErrInvalidRange) {
			t.Errorf("ParseRange(%q) error %v does not wrap ErrInvalidRange", in, err)
		}
	}
}

func TestSatisfies(t *testing.T) {
	cases := []struct {
		rng, version string
		want         bool
	}{
		{"^1.2.3", "1.2.3", true},
		{"^1.2.3", "1.9.9", true},
		{"^1.2.3", "2.0.0", false},
		{"^1.2.3", "2.0.0-0", false},
		{"^0.2.3", "0.3.0", false},
		{"^0.0.3", "0.0.4", false},
		{"~1.2.3", "1.2.9", true},
		{"~1.2.3", "1.3.0", false},
		{"1.x", "1.99.0", true},
		{"*", "0.0.0", true},
		{"", "99.0.0", true},
		// Prerelease versions satisfy only a set that names the same tuple
		// with a prerelease.
		{"*", "1.0.0-beta", false},
		{"^1.2.3", "1.3.0-beta", false},
		{">1.2.3-alpha.3", "1.2.3-alpha.7", true},
		{">1.2.3-alpha.3", "3.4.5-alpha.9", false},
		{">1.2.3-alpha.3", "3.4.5", true},
		{"^1.2.3-beta.2", "1.2.3-beta.4", true},
		{"^1.2.3-beta.2", "1.2.4-beta.2", false},
		{"^1.2.3-beta.2", "1.2.3-beta.1", false},
		{"1.2.3-alpha.7 - 2", "1.2.3-alpha.8", true},
		{"1.2.3-alpha.7 - 2", "2.9.9", true},
		{"1.2.3-alpha.7 - 2", "3.0.0", false},
		{"* || 1.2.3-beta", "1.2.3-beta", false}, // the lone * set absorbs the union
		{"1.2.3-beta || *", "1.2.3-beta", false},
		{">=1.0.0 || 1.2.3-beta", "1.2.3-beta", true},
		{"<0.0.0-0", "0.0.0-0", false},
		{"<=1.2", "1.2.99", true},
		{"<=1.2", "1.3.0-0", false},
		{">1", "1.9.9", false},
		{">1", "2.0.0", true},
		{"1.2.3+build", "1.2.3+other", true},
	}
	for _, c := range cases {
		got := MustParseRange(c.rng).Satisfies(MustParse(c.version))
		if got != c.want {
			t.Errorf("%q satisfies %q = %v, want %v", c.version, c.rng, got, c.want)
		}
	}
}

func TestMaxSatisfying(t *testing.T) {
	versions := []Version{
		MustParse("1.2.3"), MustParse("1.2.4"), MustParse("1.3.0-beta.1"), MustParse("1.3.0"),
		MustParse("2.0.0-rc.1"), MustParse("2.0.0"), MustParse("0.9.0"),
	}
	cases := []struct {
		rng, want string
		ok        bool
	}{
		{"^1.2.3", "1.3.0", true},
		{"~1.2.3", "1.2.4", true},
		{"*", "2.0.0", true},
		{">=2.0.0-rc.0", "2.0.0", true},
		{"2.0.0-rc.1", "2.0.0-rc.1", true},
		{"^3", "", false},
	}
	for _, c := range cases {
		got, ok := MaxSatisfying(versions, MustParseRange(c.rng))
		if ok != c.ok || (ok && got.String() != c.want) {
			t.Errorf("MaxSatisfying(%q) = %v, %v; want %q, %v", c.rng, got, ok, c.want, c.ok)
		}
	}
	// Equal precedence: the first listed wins.
	got, _ := MaxSatisfying([]Version{MustParse("1.0.0+a"), MustParse("1.0.0+b")}, MustParseRange("1"))
	if !slices.Equal(got.Build, []string{"a"}) {
		t.Errorf("tie kept build %v, want [a]", got.Build)
	}
}

func TestRangeStyle(t *testing.T) {
	cases := []struct {
		in, prefix string
		ok         bool
	}{
		{"^1.2.3", "^", true},
		{"~1.2.3", "~", true},
		{"~>1.2.3", "~>", true},
		{"1.2.3", "", true},
		{"=1.2.3", "=", true},
		{">=1.2.3", ">=", true},
		{"^1.2.3-beta.1", "^", true},
		{"^1.2.3+build", "^", true},
		{"1.x", "", false},
		{"^1.2", "", false},
		{"1", "", false},
		{">=1 <2", "", false},
		{">=1.2.3 <2.0.0", "", false},
		{"^1.2.3 || ^2.0.0", "", false},
		{"<2.0.0", "", false},
		{"<=2.0.0", "", false},
		{">1.2.3", "", false},
		{"^ 1.2.3", "", false},
		{"v1.2.3", "", false},
		{"^01.2.3", "", false},
		{"*", "", false},
		{"latest", "", false},
		{"workspace:*", "", false},
		{"workspace:^1.2.3", "", false},
		{"catalog:", "", false},
		{"npm:alias@^1.2.3", "", false},
		{"file:../x", "", false},
		{"git+https://github.com/a/b.git#v1.2.3", "", false},
		{"https://example.com/a-1.2.3.tgz", "", false},
	}
	for _, c := range cases {
		prefix, ok := RangeStyle(c.in)
		if ok != c.ok || prefix != c.prefix {
			t.Errorf("RangeStyle(%q) = %q, %v; want %q, %v", c.in, prefix, ok, c.prefix, c.ok)
		}
	}
}

// Cases from node-semver's test/ranges/min-version.js.
func TestMinVersion(t *testing.T) {
	for _, tt := range []struct{ rng, want string }{
		{"*", "0.0.0"}, {"* || >=2", "0.0.0"}, {">2 || *", "0.0.0"},
		{"1.0.0", "1.0.0"}, {"1.0", "1.0.0"}, {"1.0.x", "1.0.0"}, {"1", "1.0.0"}, {"1.x", "1.0.0"}, {"=1.0.0", "1.0.0"},
		{"~1.1.1", "1.1.1"}, {"~1.1.1-beta", "1.1.1-beta"}, {"~1.1.1 || >=2", "1.1.1"},
		{"^1.1.1", "1.1.1"}, {"^1.1.1-beta", "1.1.1-beta"}, {"^1.1.1 || >=2", "1.1.1"}, {"^2.16.2 ^2.16", "2.16.2"},
		{"1.1.1 - 1.8.0", "1.1.1"}, {"1.1 - 1.8.0", "1.1.0"},
		{"<2", "0.0.0"}, {"<0.0.0-beta", "0.0.0-0"}, {"<0.0.1-beta", "0.0.0"}, {"<2 || >4", "0.0.0"},
		{"<0.0.0-beta >0.0.0-alpha", "0.0.0-alpha.0"}, {">0.0.0-alpha <0.0.0-beta", "0.0.0-alpha.0"},
		{">=1.1.1 <2 || >=2.2.2 <2", "1.1.1"}, {"<2 >=1.1.1 || <2 >=2.2.2", "1.1.1"},
		{">1.0.0", "1.0.1"}, {">1.0.0-0", "1.0.0-0.0"}, {">1.0.0-beta", "1.0.0-beta.0"},
		{">2 || >1.0.0", "1.0.1"}, {">2 || >1.0.0-0", "1.0.0-0.0"}, {">2 || >1.0.0-beta", "1.0.0-beta.0"},
		{"^18.18.0 || ^20.9.0 || >=21.1.0", "18.18.0"}, {">= 14.17", "14.17.0"},
		{">4 <3", ""},
	} {
		r, err := ParseRange(tt.rng)
		if err != nil {
			t.Fatalf("%q: %v", tt.rng, err)
		}
		got, ok := r.MinVersion()
		if (ok != (tt.want != "")) || (ok && got.String() != tt.want) {
			t.Errorf("MinVersion(%q) = %s, %v, want %q", tt.rng, got, ok, tt.want)
		}
	}
}
