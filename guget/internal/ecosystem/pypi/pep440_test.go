package pypi

import (
	"reflect"
	"sort"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

func TestParseVersionNormalizes(t *testing.T) {
	cases := map[string]string{
		"1.0":              "1.0",
		"v1.0":             "1.0",
		"1.0RC1":           "1.0rc1",
		"1.0c1":            "1.0rc1",
		"1.0-preview2":     "1.0rc2",
		"1.0alpha":         "1.0a0",
		"1.0.BETA.3":       "1.0b3",
		"1.0-1":            "1.0.post1",
		"1.0.rev2":         "1.0.post2",
		"1.0r":             "1.0.post0",
		"1.0-dev":          "1.0.dev0",
		"1!2.0":            "1!2.0",
		"1.0+Ubuntu-1_2":   "1.0+ubuntu.1.2",
		" 2.31.0 ":         "2.31.0",
		"1.0a1.post2.dev3": "1.0a1.post2.dev3",
	}
	for in, want := range cases {
		v, err := ParseVersion(in)
		if err != nil {
			t.Errorf("ParseVersion(%q): %v", in, err)
			continue
		}
		if got := v.String(); got != want {
			t.Errorf("ParseVersion(%q) = %q, want %q", in, got, want)
		}
	}
	for _, bad := range []string{"", "abc", "1.0.x", "1..0", "1.0+", "latest", "^1.0"} {
		if _, err := ParseVersion(bad); err == nil {
			t.Errorf("ParseVersion(%q) succeeded", bad)
		}
	}
}

func TestVersionOrdering(t *testing.T) {
	// PEP 440's example ordering, plus epochs and local versions.
	ordered := []string{
		"1.0.dev456", "1.0a1", "1.0a2.dev456", "1.0a12.dev456", "1.0a12",
		"1.0b1.dev456", "1.0b2", "1.0b2.post345.dev456", "1.0b2.post345",
		"1.0rc1.dev456", "1.0rc1", "1.0", "1.0+abc.5", "1.0+abc.7", "1.0+5",
		"1.0.post456.dev34", "1.0.post456", "1.0.15", "1.1.dev1", "2.0", "1!0.1",
	}
	var parsed []Version
	for _, s := range ordered {
		v, err := ParseVersion(s)
		if err != nil {
			t.Fatal(err)
		}
		parsed = append(parsed, v)
	}
	shuffled := append([]Version(nil), parsed...)
	sort.Slice(shuffled, func(i, j int) bool { return shuffled[i].raw > shuffled[j].raw })
	sort.SliceStable(shuffled, func(i, j int) bool { return CompareVersions(shuffled[i], shuffled[j]) < 0 })
	for i := range parsed {
		if shuffled[i].raw != parsed[i].raw {
			t.Fatalf("sorted order %d = %s, want %s", i, shuffled[i].raw, parsed[i].raw)
		}
	}
	for _, eq := range [][2]string{{"1.0", "1.0.0"}, {"1.0RC1", "1.0rc1"}, {"1.0-1", "1.0.post1"}, {"0!1.0", "1.0"}} {
		if c, ok := (Versioning{}).Compare(eq[0], eq[1]); !ok || c != 0 {
			t.Errorf("Compare(%s, %s) = %d, %v; want equal", eq[0], eq[1], c, ok)
		}
	}
	if _, ok := (Versioning{}).Compare("1.0", "nope"); ok {
		t.Error("Compare accepted a non-version")
	}
}

func TestSpecifierMatching(t *testing.T) {
	cases := []struct {
		spec    string
		version string
		want    bool
	}{
		{">=2.31,<3", "2.31.0", true},
		{">=2.31,<3", "3.0", false},
		{">=2.31,<3", "3.0rc1", false}, // < excludes pre-releases of its bound
		{"<3.0rc2", "3.0rc1", true},
		{"==1.2", "1.2.0", true},
		{"==1.2", "1.2+local", true},
		{"==1.2+local", "1.2", false},
		{"==1.2.*", "1.2.9", true},
		{"==1.2.*", "1.3", false},
		{"!=1.2.*", "1.3", true},
		{"!=1.3", "1.3.0", false},
		{"~=2.2", "2.9", true},
		{"~=2.2", "3.0", false},
		{"~=2.2.1", "2.3", false},
		{"~=2.2.1", "2.2.5", true},
		{">1.7", "1.7.post1", false},
		{">1.7.post1", "1.7.post2", true},
		{">1.7", "1.7+local", false},
		{">1.7", "1.8", true},
		{"<=2.0", "2.0+local", true},
		{"===1.0", "1.0", true},
		{"===1.0", "1.0.0", false},
		{"^1.2.3", "1.9", true},
		{"^1.2.3", "2.0", false},
		{"^0.2.3", "0.2.9", true},
		{"^0.2.3", "0.3.0", false},
		{"^0.0.3", "0.0.4", false},
		{"^0.0", "0.0.9", true},
		{"^0.0", "0.1", false},
		{"^0", "0.9", true},
		{"~1.2.3", "1.2.9", true},
		{"~1.2.3", "1.3", false},
		{"~1", "1.9", true},
		{"~1", "2.0", false},
		{"1.2.3", "1.2.3", true},
		{"1.2.3", "1.2.4", false},
		{"1.2.*", "1.2.4", true},
		{"*", "9.9", true},
		{"", "9.9", true},
		{">=1.2 <2.0", "1.5", true},
		{">=1.2 <2.0", "2.1", false},
		{"^1.0 || ^3.0", "3.4", true},
		{"^1.0 || ^3.0", "2.4", false},
		{">= 1.0, < 2.0", "1.5", true},
		// packaging 26 (pip 26.3), checked by the integration oracle: <V
		// is <V.dev0 when V is not a pre-release, >V.devN is
		// >=V.dev(N+1), and >V.postN is >=V.post(N+1).dev0.
		{"<1.0.post1", "1.0rc1", true},
		{"<1.0.post1", "1.0", true},
		{"<1.0.post1", "1.0.post1.dev2", false},
		{">1.0.dev0", "1.0.post1", true},
		{">1.0.dev0", "1.0+local", true},
		{">1.0.dev0", "1.0.dev1", true},
		{">1.0.post1", "1.0.post2.dev0", true},
		{">1.0.post1", "1.0.post1+local", false},
		{">1.0a1", "1.0a1.post1", false},
		{">1.0a1", "1.0a2", true},
	}
	for _, tc := range cases {
		c, err := parseConstraint(tc.spec)
		if err != nil {
			t.Errorf("parseConstraint(%q): %v", tc.spec, err)
			continue
		}
		v, err := ParseVersion(tc.version)
		if err != nil {
			t.Fatal(err)
		}
		if got := c.allows(v); got != tc.want {
			t.Errorf("%q allows %s = %v, want %v", tc.spec, tc.version, got, tc.want)
		}
	}
	for _, bad := range []string{">=", "~=1", ">=1.*", "^1 ||", ">=abc"} {
		if _, err := parseConstraint(bad); err == nil {
			t.Errorf("parseConstraint(%q) succeeded", bad)
		}
	}
}

func TestBestFollowsPrereleaseRules(t *testing.T) {
	versions := parseAll(t, "1.0", "1.1", "2.0a1", "2.0rc1", "1.2.dev1")
	cases := []struct{ spec, want string }{
		{">=1.0", "1.1"},           // pre-releases excluded by default
		{">=2.0a1", "2.0rc1"},      // the spec names a pre-release
		{">=1.9", "2.0rc1"},        // nothing final matches: pre-releases count
		{"!=2.0a1", "1.1"},         // != does not opt in
		{"<1.0", ""},               // nothing at all
		{"==1.2.dev1", "1.2.dev1"}, // exact pre-release pin
	}
	for _, tc := range cases {
		c, err := parseConstraint(tc.spec)
		if err != nil {
			t.Fatal(err)
		}
		v, ok := best(versions, c)
		got := ""
		if ok {
			got = v.raw
		}
		if got != tc.want {
			t.Errorf("best(%q) = %q, want %q", tc.spec, got, tc.want)
		}
	}
}

func TestFloorAndRewrite(t *testing.T) {
	cases := []struct {
		spec, floor, to, rewritten string
		ok                         bool
	}{
		{"==2.31.0", "2.31.0", "2.32.3", "==2.32.3", true},
		{">=2.31", "2.31", "2.32.3", ">=2.32.3", true},
		{">= 2.31 , <3", "2.31", "2.32", ">= 2.32 , <3", true},
		{">=2.31,<3", "2.31", "3.1", "", false},
		{">=2.31,<=3", "2.31", "3", ">=3,<=3", true},
		{">=2.0,!=2.5,<3", "2.0", "2.5", "", false},
		{">=2.0,!=2.5,<3", "2.0", "2.6", ">=2.6,!=2.5,<3", true},
		{"~=2.2", "2.2", "2.4", "~=2.4", true},
		{"~=2.2", "2.2", "3", "", false},
		{"^1.2", "1.2", "2.0.1", "^2.0.1", true},
		{"~1.2", "1.2", "1.4", "~1.4", true},
		{"1.2.3", "1.2.3", "1.4", "1.4", true},
		{"==1.2.*", "", "1.3", "==1.3.*", true},
		{"==1.2.*", "", "2.1.0", "==2.1.*", true},
		{"~=1.4", "1.4", "2.1.0", "~=2.1", true},
		{"~=1.4.2", "1.4.2", "2.1", "~=2.1.0", true},
		{"!=1.3", "", "1.4", "", false},
		{">1.3", "", "1.4", "", false},
		{"<2", "", "1.4", "", false},
		{"*", "", "1.4", "", false},
		{"^1 || ^2", "", "3", "", false},
		{"===1.0", "1.0", "1.1", "===1.1", true},
		{"===1.0", "1.0", "1.1+cpu", "===1.1+cpu", true},
		{"===foobar", "", "1.1", "", false},
		{"===1.0,<2", "", "1.1", "", false},
		{">=1,>=2", "", "3", "", false},
		{">=1.0", "1.0", "not-a-version", "", false},
		// PEP 440 allows a local version only after ==.
		{">=1.0", "1.0", "1.1+local", "", false},
		{"~=1.0", "1.0", "1.1+local", "", false},
		{"==1.0", "1.0", "1.1+local", "==1.1+local", true},
	}
	vs := Versioning{}
	for _, tc := range cases {
		if got := vs.Floor(tc.spec); got != tc.floor {
			t.Errorf("Floor(%q) = %q, want %q", tc.spec, got, tc.floor)
		}
		got, ok := vs.Rewrite(tc.spec, tc.to)
		if ok != tc.ok || got != tc.rewritten {
			t.Errorf("Rewrite(%q, %q) = %q, %v; want %q, %v", tc.spec, tc.to, got, ok, tc.rewritten, tc.ok)
		}
	}
}

// TestWantedFollowsTheTool checks the one choice pip and uv make
// differently (found by the integration oracle): when the only final
// release a spec allows is yanked, pip has already ruled out pre-releases
// and finds nothing, while uv and Poetry fall back to the pre-release.
func TestWantedFollowsTheTool(t *testing.T) {
	page := &projectPage{versions: parseAll(t, "2.31.0", "2.32.0", "2.32.1", "3.0.0b1"), yanked: map[string]string{"2.32.1": "broken"}}
	cases := []struct {
		spec          string
		pip, uvPoetry string
	}{
		{">=2.32.1", "", "3.0.0b1"},
		{">2.32.0", "", "3.0.0b1"},
		{">=2.31", "2.32.0", "2.32.0"},
		{"==2.32.1", "2.32.1", "2.32.1"},
		{">=3.0.0b1", "3.0.0b1", "3.0.0b1"},
	}
	for _, tc := range cases {
		c, err := parseConstraint(tc.spec)
		if err != nil {
			t.Fatal(err)
		}
		for _, pip := range []bool{true, false} {
			want := tc.uvPoetry
			if pip {
				want = tc.pip
			}
			got := ""
			if v, ok := wanted(page, c, pip); ok {
				got = v.raw
			}
			if got != want {
				t.Errorf("wanted(%q, pip=%v) = %q, want %q", tc.spec, pip, got, want)
			}
		}
	}
}

// TestYankedPin checks which yanked release stays listed for a
// dependency: only one an exact pin selects (PEP 592), and only when no
// release that is not yanked satisfies the pin.
func TestYankedPin(t *testing.T) {
	page := &projectPage{versions: parseAll(t, "2.31.0", "2.32.0", "2.32.1", "3.0.0b1"), yanked: map[string]string{"2.32.1": "broken"}}
	for spec, want := range map[string]string{
		"==2.32.1":  "2.32.1",
		"===2.32.1": "2.32.1",
		"==2.32.0":  "", // not yanked
		">=2.32.1":  "", // a range never selects a yanked release
		"==2.32.*":  "", // not an exact pin
		"":          "",
	} {
		for _, tool := range []string{"pip", "uv"} {
			dep := ecosystem.Dependency{Name: "requests", EffectiveSpec: spec}
			if got := yankedPin(dep, page, tool, projectRules{}); got != want {
				t.Errorf("yankedPin(%q, %s) = %q, want %q", spec, tool, got, want)
			}
		}
	}
}

func parseAll(t *testing.T, raw ...string) []Version {
	t.Helper()
	var out []Version
	for _, s := range raw {
		v, err := ParseVersion(s)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	return out
}

// The short way through ParseVersion gives what the full pattern does, and
// takes nothing else.
func TestPlainVersion(t *testing.T) {
	for _, s := range []string{"1", "1.2.3", "2026.10.22", "01.002", "0.0.0.0.1", "123456789"} {
		got, ok := plainVersion(s)
		if want, err := parseVersion(s); !ok || err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %+v (%v), want %+v (%v)", s, got, ok, want, err)
		}
	}
	for _, s := range []string{"", ".", "1.", ".1", "1..2", " 1.0", "v1", "1.0rc1", "1.0-1", "1!2", "1.0+x", "1234567890"} {
		if v, ok := plainVersion(s); ok {
			t.Errorf("%q: %+v", s, v)
		}
	}
}
