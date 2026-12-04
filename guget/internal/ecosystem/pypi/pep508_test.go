package pypi

import (
	"reflect"
	"testing"
)

func TestParseRequirement(t *testing.T) {
	cases := []struct {
		in     string
		name   string
		extras []string
		spec   string
		url    string
		marker string
	}{
		{in: "requests", name: "requests"},
		{in: "requests>=2.31,<3", name: "requests", spec: ">=2.31,<3"},
		{in: "  requests [socks, security] >= 2.31 ; python_version < '3.8'", name: "requests", extras: []string{"socks", "security"}, spec: ">= 2.31", marker: "python_version < '3.8'"},
		{in: "Django (>=4.2,<5)", name: "Django", spec: ">=4.2,<5"},
		{in: "zope.interface==6.0;sys_platform=='win32'", name: "zope.interface", spec: "==6.0", marker: "sys_platform=='win32'"},
		{in: "pip @ https://github.com/pypa/pip/archive/22.0.2.zip ; python_version >= '3.8'", name: "pip", url: "https://github.com/pypa/pip/archive/22.0.2.zip", marker: "python_version >= '3.8'"},
		{in: "foo[bar]@git+https://example.com/foo.git", name: "foo", extras: []string{"bar"}, url: "git+https://example.com/foo.git"},
		{in: "typing_extensions~=4.8", name: "typing_extensions", spec: "~=4.8"},
	}
	for _, tc := range cases {
		r, err := parseRequirement(tc.in)
		if err != nil {
			t.Errorf("parseRequirement(%q): %v", tc.in, err)
			continue
		}
		if r.name != tc.name || r.spec != tc.spec || r.url != tc.url || r.marker != tc.marker || !reflect.DeepEqual(r.extras, tc.extras) {
			t.Errorf("parseRequirement(%q) = %+v", tc.in, r)
		}
		if tc.in[r.specStart:r.specEnd] != tc.spec {
			t.Errorf("parseRequirement(%q) spec range %d:%d = %q", tc.in, r.specStart, r.specEnd, tc.in[r.specStart:r.specEnd])
		}
	}
	for _, bad := range []string{"", ">=1.0", "foo[bar", "foo (>=1", "foo >=", "foo @", "foo bar"} {
		if _, err := parseRequirement(bad); err == nil {
			t.Errorf("parseRequirement(%q) succeeded", bad)
		}
	}
}

func TestNormalize(t *testing.T) {
	for in, want := range map[string]string{"Django": "django", "zope.interface": "zope-interface", "typing__Extensions": "typing-extensions", "a-_.b": "a-b"} {
		if got := normalize(in); got != want {
			t.Errorf("normalize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestIsRequirementsName(t *testing.T) {
	for name, want := range map[string]bool{
		"requirements.txt": true, "requirements-dev.txt": true, "requirements_test.txt": true,
		"dev-requirements.txt": true, "requirements.in": true, "MANIFEST.in": false,
		"constraints.txt": false, "README.txt": false, "requirements.yml": false,
	} {
		if got := isRequirementsName(name); got != want {
			t.Errorf("isRequirementsName(%q) = %v", name, got)
		}
	}
}
