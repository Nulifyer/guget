package cargo

import (
	"strings"
	"testing"
)

func TestReqMatches(t *testing.T) {
	tests := []struct {
		req  string
		yes  []string
		no   []string
		fail bool
	}{
		{req: "1.2.3", yes: []string{"1.2.3", "1.2.4", "1.9.0"}, no: []string{"1.2.2", "2.0.0", "1.3.0-alpha"}},
		{req: "^1.2.3", yes: []string{"1.2.3", "1.99.99"}, no: []string{"2.0.0", "1.2.2"}},
		{req: "^1.2", yes: []string{"1.2.0", "1.5.0"}, no: []string{"1.1.9", "2.0.0"}},
		{req: "^1", yes: []string{"1.0.0", "1.9.9"}, no: []string{"0.9.0", "2.0.0"}},
		{req: "1", yes: []string{"1.0.0", "1.9.9"}, no: []string{"2.0.0"}},
		{req: "^0.2.3", yes: []string{"0.2.3", "0.2.9"}, no: []string{"0.3.0", "0.2.2"}},
		{req: "0.2", yes: []string{"0.2.0", "0.2.9"}, no: []string{"0.3.0", "0.1.0"}},
		{req: "^0.0.3", yes: []string{"0.0.3"}, no: []string{"0.0.4", "0.0.2"}},
		{req: "^0.0", yes: []string{"0.0.0", "0.0.9"}, no: []string{"0.1.0"}},
		{req: "^0", yes: []string{"0.0.1", "0.9.0"}, no: []string{"1.0.0"}},
		{req: "~1.2.3", yes: []string{"1.2.3", "1.2.9"}, no: []string{"1.3.0", "1.2.2"}},
		{req: "~1.2", yes: []string{"1.2.0", "1.2.9"}, no: []string{"1.3.0"}},
		{req: "~1", yes: []string{"1.0.0", "1.9.0"}, no: []string{"2.0.0"}},
		{req: "=1.2.3", yes: []string{"1.2.3"}, no: []string{"1.2.4"}},
		{req: "=1.2", yes: []string{"1.2.0", "1.2.7"}, no: []string{"1.3.0"}},
		{req: ">1.2.3", yes: []string{"1.2.4", "2.0.0"}, no: []string{"1.2.3"}},
		{req: ">1.2", yes: []string{"1.3.0"}, no: []string{"1.2.9"}},
		{req: ">=1.2", yes: []string{"1.2.0", "3.0.0"}, no: []string{"1.1.9"}},
		{req: "<1.2.3", yes: []string{"1.2.2", "0.1.0"}, no: []string{"1.2.3"}},
		{req: "<1.2", yes: []string{"1.1.9"}, no: []string{"1.2.0"}},
		{req: "<=1.2", yes: []string{"1.2.9"}, no: []string{"1.3.0"}},
		{req: ">=1.2, <1.5", yes: []string{"1.2.0", "1.4.9"}, no: []string{"1.5.0", "1.1.0"}},
		{req: ">= 1.2 , < 2", yes: []string{"1.9.9"}, no: []string{"2.0.0"}},
		{req: "*", yes: []string{"0.0.1", "9.9.9"}, no: []string{"1.0.0-alpha"}},
		{req: "1.*", yes: []string{"1.0.0", "1.9.0"}, no: []string{"2.0.0"}},
		{req: "1.2.*", yes: []string{"1.2.0", "1.2.9"}, no: []string{"1.3.0"}},
		{req: "1.2.x", yes: []string{"1.2.5"}, no: []string{"1.3.0"}},
		// Prereleases match only when the requirement names one of the same
		// major.minor.patch.
		{req: "^1.2.3-alpha.1", yes: []string{"1.2.3-alpha.1", "1.2.3-alpha.2", "1.2.3-beta", "1.2.3", "1.3.0"}, no: []string{"1.2.3-alpha.0", "1.2.4-alpha.1"}},
		{req: ">=1.0.0-rc.1, <2", yes: []string{"1.0.0-rc.2", "1.5.0"}, no: []string{"1.5.0-beta", "2.0.0-rc.1"}},
		{req: "=1.2.3-rc.1", yes: []string{"1.2.3-rc.1"}, no: []string{"1.2.3-rc.2", "1.2.3"}},
		{req: "1.0.0+build", yes: []string{"1.0.0", "1.1.0"}},
		{req: "", fail: true},
		{req: "1.2 3", fail: true},
		{req: "abc", fail: true},
		{req: "01.2", fail: true},
		{req: "1.2.3.4", fail: true},
		{req: "1.*.3", fail: true},
		{req: "^*", fail: true},
		{req: "1.2-alpha", fail: true},
	}
	for _, tt := range tests {
		r, err := parseReq(tt.req)
		if tt.fail {
			if err == nil {
				t.Errorf("parseReq(%q) succeeded, want error", tt.req)
			}
			continue
		}
		if err != nil {
			t.Errorf("parseReq(%q): %v", tt.req, err)
			continue
		}
		for _, s := range tt.yes {
			if !r.matches(mustVersion(t, s)) {
				t.Errorf("%q should match %s", tt.req, s)
			}
		}
		for _, s := range tt.no {
			if r.matches(mustVersion(t, s)) {
				t.Errorf("%q should not match %s", tt.req, s)
			}
		}
	}
}

func mustVersion(t *testing.T, s string) version {
	t.Helper()
	v, err := parseVersion(s)
	if err != nil {
		t.Fatalf("parseVersion(%q): %v", s, err)
	}
	return v
}

func TestCompareVersions(t *testing.T) {
	// SemVer 2.0's precedence example, in order.
	order := []string{"1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-alpha.beta", "1.0.0-beta", "1.0.0-beta.2",
		"1.0.0-beta.11", "1.0.0-rc.1", "1.0.0", "1.0.1", "1.1.0", "2.0.0", "10.0.0"}
	v := Versioning{}
	for i := range order {
		for j := range order {
			c, ok := v.Compare(order[i], order[j])
			want := 0
			if i < j {
				want = -1
			} else if i > j {
				want = 1
			}
			if !ok || c != want {
				t.Errorf("Compare(%s, %s) = %d, %v; want %d", order[i], order[j], c, ok, want)
			}
		}
	}
	if c, ok := v.Compare("1.2", "1.2.0"); !ok || c != 0 {
		t.Errorf("partial 1.2 vs 1.2.0 = %d, %v", c, ok)
	}
	if c, ok := v.Compare("1.0.0+build.5", "1.0.0"); !ok || c != 0 {
		t.Errorf("build metadata should not order: %d, %v", c, ok)
	}
	if _, ok := v.Compare("1.x", "1.0.0"); ok {
		t.Error("a wildcard is not a version")
	}
	if _, ok := v.Compare("banana", "1.0.0"); ok {
		t.Error("banana is not a version")
	}
}

func TestFloorAndRewrite(t *testing.T) {
	tests := []struct {
		spec, floor, rewritten string
		ok                     bool
		// editable is true for a spec guget rewrites, and for a held
		// range, which moves inside itself in Cargo.lock.
		editable, held bool
	}{
		{"1.2.3", "1.2.3", "2.0.0", true, true, false},
		{"^1.2.3", "1.2.3", "^2.0.0", true, true, false},
		{"^ 1.2", "1.2", "^ 2.0.0", true, true, false},
		{"~1.2", "1.2", "~2.0.0", true, true, true},
		{"~1.2.3", "1.2.3", "~2.0.0", true, true, true},
		{"=1.2.3", "1.2.3", "=2.0.0", true, true, false},
		{">=1.2", "1.2", ">=2.0.0", true, true, false},
		{"0.3", "0.3", "2.0.0", true, true, false},
		{">=2.0, <3", "2.0", "", false, true, true},
		{">1.2", "", "", false, false, false},
		{"<2", "", "", false, true, true},
		{"*", "", "", false, false, false},
		{"1.*", "", "2.*", true, true, true},
		{"1.2.x", "", "2.0.x", true, true, true},
		{"", "", "", false, false, false},
		{"nonsense", "", "", false, false, false},
	}
	v := Versioning{}
	for _, tt := range tests {
		if got := v.Floor(tt.spec); got != tt.floor {
			t.Errorf("Floor(%q) = %q, want %q", tt.spec, got, tt.floor)
		}
		got, ok := v.Rewrite(tt.spec, "2.0.0")
		if ok != tt.ok || got != tt.rewritten {
			t.Errorf("Rewrite(%q) = %q, %v; want %q, %v", tt.spec, got, ok, tt.rewritten, tt.ok)
		}
		if support := editSupport(tt.spec); support.Supported != tt.editable || (!tt.editable && support.Reason == "") {
			t.Errorf("editSupport(%q) = %+v", tt.spec, support)
		}
		if got := heldSpec(tt.spec); got != tt.held {
			t.Errorf("heldSpec(%q) = %v", tt.spec, got)
		}
	}
	if reason := editSupport(">1, >=0.5").Reason; reason != `">1, >=0.5" is a range guget cannot rewrite` {
		t.Errorf("range reason = %q", reason)
	}
	if reason := editSupport("*").Reason; !strings.Contains(reason, "wildcard") {
		t.Errorf("wildcard reason = %q", reason)
	}
}
