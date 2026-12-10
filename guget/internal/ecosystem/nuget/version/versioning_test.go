package version

import (
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

func TestVersioning(t *testing.T) {
	v := Versioning{}
	for _, tc := range []struct{ spec, floor string }{
		{"1.2.3", "1.2.3"}, {"1.0", "1.0"}, {"[1.2.3]", "1.2.3"}, {"[1.0.0-beta, 2.0)", "1.0.0-beta"},
		{"(1.0.0,)", "1.0.0"}, {"1.*", "1.0"}, {"*", "0.0.0"}, {"(,2.0)", ""}, {"abc", ""},
	} {
		if got := v.Floor(tc.spec); got != tc.floor {
			t.Errorf("Floor(%q) = %q, want %q", tc.spec, got, tc.floor)
		}
	}
	for _, tc := range []struct {
		spec, version string
		match, ok     bool
	}{
		{"1.0.0", "2.0.0", true, true}, {"[1.0.0]", "1.0.1", false, true}, {"[1.0,2.0)", "2.0.0", false, true},
		{"1.*", "1.9.0", true, true}, {"1.*", "2.0.0", false, true}, {"1.*", "1.5.0-beta", false, true},
		{"1.0.0-*", "1.0.0-rc.1", true, true}, {"git+https://x", "1.0.0", false, false}, {"1.0.0", "x", false, false},
	} {
		if m, ok := v.Matches(tc.spec, tc.version); m != tc.match || ok != tc.ok {
			t.Errorf("Matches(%q, %q) = %v, %v", tc.spec, tc.version, m, ok)
		}
	}
	for _, tc := range []struct {
		spec, version, want string
		ok                  bool
	}{
		{"1.0.0", "2.0.0", "2.0.0", true}, {"[1.0.0]", "2.0.0", "[2.0.0]", true},
		{"[1.0,2.0)", "1.5.0", "[1.5.0,2.0)", true}, {"(, 2.0]", "2.0", "[2.0, 2.0]", true}, {"[1.0,2.0)", "2.0.0", "", false}, {"1.*", "2.0.0", "2.*", true}, {"1.0.0-*", "2.0.0", "", false}, {"1.0.0", "x", "", false},
	} {
		if got, ok := v.Rewrite(tc.spec, tc.version); got != tc.want || ok != tc.ok {
			t.Errorf("Rewrite(%q, %q) = %q, %v", tc.spec, tc.version, got, ok)
		}
	}
	if c, ok := v.Compare("1.0", "1.0.0"); c != 0 || !ok {
		t.Error("1.0 and 1.0.0 are equal under NuGet")
	}
	if !v.Prerelease("1.0.0-beta") || v.Prerelease("1.0.0") || v.Prerelease("x") {
		t.Error("Prerelease")
	}
	if got := ecosystem.UpdateType(v, "1.2.3.4", "1.3.0"); got != ecosystem.ChangeMinor {
		t.Errorf("UpdateType = %s", got)
	}
}

func TestHeldAndItsRewrite(t *testing.T) {
	for spec, want := range map[string]bool{
		"1.2.*": true, "1.*": true, "1.2.3.*": true, "[1.0,2.0)": true, "(,2.0)": true, "[1.0, 2.0]": true,
		"1.2.*-*": true, "1.*-*": true, "1.2.3.*-*": true, "8.0.*-beta*": true,
		"1.2.3": false, "*": false, "*-*": false, "[1.0,)": false, "[1.2.3]": false, "1.2.3-*": false, "": false,
	} {
		if got := Held(spec); got != want {
			t.Errorf("Held(%q) = %v, want %v", spec, got, want)
		}
	}
	v := Versioning{}
	for _, tc := range []struct{ spec, to, want string }{
		{"1.2.*", "2.1.0", "2.1.*"}, {"1.*", "2.1.0", "2.*"}, {"1.2.3.*", "2.1.0", "2.1.0.*"}, {"1.2.*", "1.2.5", "1.2.*"},
		{"8.0.*-*", "11.0.1", "11.0.*-*"}, {"8.0.*-beta*", "9.0.0", "9.0.*-beta*"}, {"1.*-*", "2.0.0-rc.1", "2.*-*"},
	} {
		if got, ok := v.Rewrite(tc.spec, tc.to); !ok || got != tc.want {
			t.Errorf("Rewrite(%q, %s) = %q %v, want %q", tc.spec, tc.to, got, ok, tc.want)
		}
	}
	if got, ok := v.Rewrite("[1.0,2.0)", "3.0.0"); ok {
		t.Errorf("Rewrite of a bounded range = %q", got)
	}
}
