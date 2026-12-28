package pypi

import (
	"context"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

func TestIncludeOption(t *testing.T) {
	cases := []struct {
		line       string
		file       string
		constraint bool
		ok         bool
	}{
		{"-r base.txt", "base.txt", false, true},
		{"-rbase.txt", "base.txt", false, true},
		{"--requirement base.txt", "base.txt", false, true},
		{"--requirement=base.txt", "base.txt", false, true},
		{"-c pins.txt", "pins.txt", true, true},
		{"-cpins.txt", "pins.txt", true, true},
		{"--constraint=dir/pins.txt", "dir/pins.txt", true, true},
		{"--constraint dir/pins.txt", "dir/pins.txt", true, true},
		{"-r", "", false, false},
		{"--require-hashes", "", false, false},
		{"--config-settings x=y", "", false, false},
	}
	for _, tc := range cases {
		file, constraint, ok := includeOption(tc.line)
		if file != tc.file || constraint != tc.constraint || ok != tc.ok {
			t.Errorf("includeOption(%q) = %q, %v, %v", tc.line, file, constraint, ok)
		}
	}
}

// includeTree is a requirements file that includes others the ways pip
// allows: a nested relative -r, a cycle back to itself, a missing file, and
// a constraints file that includes another.
var includeTree = map[string]string{
	"requirements.txt":         "-i https://corp.test/simple\n-r dev/requirements-dev.txt\n-c constraints.txt\nrequests>=2\n",
	"dev/requirements-dev.txt": "-r ../base.txt\npytest\n--extra-index-url https://extra.test/simple\n-r missing.txt\n",
	"base.txt":                 "flask>=2\n--requirement=requirements.txt\n",
	"constraints.txt":          "requests<3\nflask==2.3.0\nnumpy<2\nrich<14 ; python_version < \"3.8\"\n-r more-constraints.txt\n",
	"more-constraints.txt":     "pytest<8\n",
}

func loadIncludes(t *testing.T) (*Adapter, ecosystem.Project, []string, string) {
	t.Helper()
	dir := writeTree(t, includeTree)
	a := New(Options{Env: noEnv, Home: filepath.Join(dir, "home"), SystemConfigDir: filepath.Join(dir, "etc"), GOOS: "linux"})
	projects, warnings := a.Load(dir, []string{filepath.Join(dir, "requirements.txt")})
	if len(projects) != 1 {
		t.Fatalf("%d projects", len(projects))
	}
	return a, projects[0], warnings, dir
}

func TestRequirementsIncludes(t *testing.T) {
	a, p, warnings, dir := loadIncludes(t)
	at := func(rel string) string { return filepath.Join(dir, filepath.FromSlash(rel)) }
	type row struct{ name, spec, effective, owner string }
	var got []row
	for _, d := range p.Dependencies {
		got = append(got, row{d.Name, d.Spec, d.EffectiveSpec, d.VersionOwner})
	}
	want := []row{
		{"flask", ">=2", ">=2,==2.3.0", at("base.txt")},
		{"pytest", "", "<8", at("dev/requirements-dev.txt")},
		{"requests", ">=2", ">=2,<3", at("requirements.txt")},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("dependencies:\n got %v\nwant %v", got, want)
	}
	for _, f := range []string{"requirements.txt", "dev/requirements-dev.txt", "base.txt", "constraints.txt", "more-constraints.txt", "dev/missing.txt"} {
		if !slices.Contains(p.Inputs, at(f)) {
			t.Errorf("Inputs lack %s: %v", f, p.Inputs)
		}
	}
	joined := strings.Join(warnings, "\n")
	for _, w := range []string{"already being read", "missing.txt"} {
		if !strings.Contains(joined, w) {
			t.Errorf("warnings lack %q: %v", w, warnings)
		}
	}
	if len(warnings) != 2 {
		t.Errorf("warnings = %v", warnings)
	}
	var urls []string
	for _, r := range a.Registries(p) {
		urls = append(urls, r.URL+" "+filepath.Base(r.ConfiguredIn))
	}
	if want := []string{"https://corp.test/simple/ requirements.txt", "https://extra.test/simple/ requirements-dev.txt"}; !reflect.DeepEqual(urls, want) {
		t.Errorf("registries = %v", urls)
	}
}

func TestRequirementsIncludesEdits(t *testing.T) {
	a, p, _, dir := loadIncludes(t)
	at := func(rel string) string { return filepath.Join(dir, filepath.FromSlash(rel)) }

	// flask is declared in base.txt; its version changes there.
	change, err := manifestChange(a.UpdateVersion(context.Background(), nil, p, 0, "2.3.0"))
	if err != nil || change.Path != at("base.txt") || string(change.After) != "flask>=2.3.0\n--requirement=requirements.txt\n" {
		t.Errorf("UpdateVersion flask: %v %s %q", err, change.Path, change.After)
	}
	// The constraints file rules out requests 3.
	if _, err := manifestChange(a.UpdateVersion(context.Background(), nil, p, 2, "3.0")); err == nil || !strings.Contains(err.Error(), "constraints file") {
		t.Errorf("UpdateVersion requests 3.0: %v", err)
	}
	if change, err := manifestChange(a.UpdateVersion(context.Background(), nil, p, 2, "2.32")); err != nil || change.Path != at("requirements.txt") {
		t.Errorf("UpdateVersion requests 2.32: %v %s", err, change.Path)
	}

	// pytest is removed from dev.txt, the file that declares it.
	changes, err := a.RemoveDependency(context.Background(), nil, p, 1)
	if err != nil || len(changes) != 1 || changes[0].Path != at("dev/requirements-dev.txt") ||
		string(changes[0].After) != "-r ../base.txt\n--extra-index-url https://extra.test/simple\n-r missing.txt\n" {
		t.Errorf("RemoveDependency pytest: %v %+v", err, changes)
	}

	// Adding what an included file lists is refused; a constraint alone is
	// not a dependency.
	if _, err := a.AddDependency(context.Background(), nil, p, "Flask", "2.3.0", ""); err == nil || !strings.Contains(err.Error(), "base.txt") {
		t.Errorf("AddDependency flask: %v", err)
	}
	if changes, err := a.AddDependency(context.Background(), nil, p, "numpy", "1.26.4", ""); err != nil || changes[0].Path != at("requirements.txt") {
		t.Errorf("AddDependency numpy: %v", err)
	}
}

func TestStandaloneRequirementsUnchanged(t *testing.T) {
	// An included file is still a project of its own, and owns its lines.
	dir := writeTree(t, includeTree)
	a := New(Options{Env: noEnv, Home: filepath.Join(dir, "home"), SystemConfigDir: filepath.Join(dir, "etc"), GOOS: "linux"})
	dev := filepath.Join(dir, "dev", "requirements-dev.txt")
	projects, _ := a.Load(dir, []string{filepath.Join(dir, "requirements.txt"), dev})
	if len(projects) != 2 {
		t.Fatalf("%d projects", len(projects))
	}
	p := findProject(t, projects, "requirements-dev.txt")
	var got []string
	for _, d := range p.Dependencies {
		got = append(got, d.Name+" "+d.EffectiveSpec+" "+filepath.Base(d.VersionOwner))
	}
	// base.txt includes requirements.txt, so pip reads everything from
	// here too, constraints included; requirements.txt's -r back to this
	// file is the cycle.
	want := []string{"flask >=2,==2.3.0 base.txt", "requests >=2,<3 requirements.txt", "pytest <8 requirements-dev.txt"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("dependencies %v", got)
	}

	// A file with no options reads as it always did.
	dir = writeTree(t, map[string]string{"requirements.txt": "rich>=13\n"})
	projects, warnings := a.Load(dir, []string{filepath.Join(dir, "requirements.txt")})
	if len(warnings) > 0 || len(projects) != 1 {
		t.Fatal(warnings)
	}
	d := projects[0].Dependencies
	if len(d) != 1 || d[0].EffectiveSpec != ">=13" || d[0].VersionOwner != projects[0].Manifest {
		t.Errorf("dependencies %+v", d)
	}
}

// TestPinnedRequirementUnderConstraints checks that a constraints file
// holds an exact version: pip refuses one the constraints rule out, so the
// edit does too, and a move inside them is allowed.
func TestPinnedRequirementUnderConstraints(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"requirements.txt": "-c constraints.txt\nflask==2.0.0\n",
		"constraints.txt":  "flask<2.3\n",
	})
	a := New(Options{Env: noEnv, Home: filepath.Join(dir, "home"), SystemConfigDir: filepath.Join(dir, "etc"), GOOS: "linux"})
	projects, _ := a.Load(dir, []string{filepath.Join(dir, "requirements.txt")})
	if len(projects) != 1 || len(projects[0].Dependencies) != 1 {
		t.Fatalf("projects = %+v", projects)
	}
	p := projects[0]
	if d := p.Dependencies[0]; d.Pinned || d.EffectiveSpec != "==2.0.0,<2.3" || d.Constraints != "<2.3" {
		t.Errorf("flask: pinned %v, effective %q, constraints %q", d.Pinned, d.EffectiveSpec, d.Constraints)
	}
	if change, err := manifestChange(a.UpdateVersion(context.Background(), nil, p, 0, "2.2.5")); err != nil || string(change.After) != "-c constraints.txt\nflask==2.2.5\n" {
		t.Errorf("UpdateVersion 2.2.5: %v %q", err, change.After)
	}
	if _, err := manifestChange(a.UpdateVersion(context.Background(), nil, p, 0, "3.0.0")); err == nil || !strings.Contains(err.Error(), "constraints file") {
		t.Errorf("UpdateVersion 3.0.0: %v", err)
	}
}
