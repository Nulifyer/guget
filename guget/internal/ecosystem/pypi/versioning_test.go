package pypi

import (
	"path/filepath"
	"testing"
)

func TestVersioningMatches(t *testing.T) {
	for _, tc := range []struct {
		spec, version string
		match, ok     bool
	}{
		{">=2.31,<3", "2.32.3", true, true},
		{">=2.31,<3", "3.0", false, true},
		{"~=2.31", "2.99", true, true},
		{"~=2.31.0", "2.32.0", false, true},
		{"==1.2.*", "1.2.9", true, true},
		{"==1.2.3", "1.2.3", true, true},
		{"==1.2.3", "1.2.3+local", true, true},
		{"!=1.2.3", "1.2.3", false, true},
		{"", "4.0", true, true},
		// Prereleases and dev releases only when the spec names one.
		{">=2.0", "3.0rc1", false, true},
		{">=2.0", "3.0.dev1", false, true},
		{"", "4.0b1", false, true},
		{">=3.0rc1", "3.0rc2", true, true},
		{">=3.0rc1", "3.1b1", true, true},
		{"!=3.0rc1", "3.0rc2", false, true},
		// <V leaves out V's own prereleases; >V leaves out V's post releases.
		{">=1.0rc1,<2", "2.0rc1", false, true},
		{">1.0", "1.0.post1", false, true},
		// Poetry constraints.
		{"^1.2", "1.9", true, true},
		{"^1.2", "2.0", false, true},
		{"^0.2.3", "0.3.0", false, true},
		{"~1.2", "1.2.9", true, true},
		{"~1.2", "1.3", false, true},
		{"1.2.3", "1.2.3", true, true},
		{"^1 || ^2", "2.5", true, true},
		// Not specifiers, or not versions.
		{">=", "1.0", false, false},
		{">=1.0", "not a version", false, false},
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
		{"2.31.0", false, 2, 31, 0, true},
		{"2.31", false, 2, 31, 0, true},
		{"1!2.0", false, 2, 0, 0, true},
		{"3.0rc1", true, 3, 0, 0, true},
		{"3.0.dev2", true, 3, 0, 0, true},
		{"1.0.post1", false, 1, 0, 0, true},
		{"2024.2.2.1", false, 2024, 2, 2, true},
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

// TestLoadMarksExactPins checks Pinned: only ===X, PEP 440's arbitrary
// equality, is a pin someone wrote on purpose. ==X and Poetry's bare X are
// what pip freeze and the tools' exports write for every package, and move
// with u like any other requirement.
func TestLoadMarksExactPins(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"requirements.txt": "requests==2.31.0\nurllib3===2.0.7\nidna>=3.4\nflask==3.*\ncertifi\n",
		"pyproject.toml": `[tool.poetry]
name = "app"
version = "0.1.0"

[tool.poetry.dependencies]
python = "^3.11"
httpx = "0.27.0"
rich = "^13.7"
`,
	})
	a := testAdapter(nil)
	projects, _ := a.Load(dir, []string{filepath.Join(dir, "requirements.txt"), filepath.Join(dir, "pyproject.toml")})
	got := map[string]bool{}
	for _, p := range projects {
		for _, d := range p.Dependencies {
			got[d.Name] = d.Pinned
		}
	}
	want := map[string]bool{"requests": false, "urllib3": true, "idna": false, "flask": false, "certifi": false, "httpx": false, "rich": false}
	for name, pinned := range want {
		if p, ok := got[name]; !ok || p != pinned {
			t.Errorf("%s: Pinned = %v (declared %v), want %v", name, p, ok, pinned)
		}
	}
}
