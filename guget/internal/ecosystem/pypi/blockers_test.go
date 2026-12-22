package pypi

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

// assessed loads every manifest of files and assesses the first one, with
// public as PyPI and private as corp.test.
func assessed(t *testing.T, ctx context.Context, public, private http.Handler, files map[string]string, manifests ...string) (*Adapter, ecosystem.Project, []ecosystem.Assessment) {
	t.Helper()
	osvSrv := httptest.NewServer(&fakeOSV{})
	t.Cleanup(osvSrv.Close)
	dir := writeTree(t, files)
	a := New(Options{HTTP: twoIndexes(t, public, private), OSV: osv.New(osv.Options{HTTP: osvSrv.Client(), API: osvSrv.URL}),
		Env: noEnv, Home: filepath.Join(dir, "home"), SystemConfigDir: filepath.Join(dir, "etc"), GOOS: "linux"})
	if len(manifests) == 0 {
		manifests = []string{"pyproject.toml"}
	}
	for i, m := range manifests {
		manifests[i] = filepath.Join(dir, filepath.FromSlash(m))
	}
	projects, warnings := a.Load(dir, manifests)
	if warnings = unexpected(warnings); len(warnings) > 0 {
		t.Fatal(warnings)
	}
	at := slices.IndexFunc(projects, func(p ecosystem.Project) bool { return p.Manifest == manifests[0] })
	if at < 0 {
		t.Fatalf("no project at %s", manifests[0])
	}
	return a, projects[at], ecosystem.AssessAll(ctx, a, projects)[at]
}

// blocked is what keeps name from moving to version, one line each.
func blocked(t *testing.T, a *Adapter, p ecosystem.Project, name, version string) string {
	t.Helper()
	var out []string
	for _, b := range a.Blockers(p, depIndex(t, p, name), ecosystem.PublishedVersion{Version: version}) {
		other := b.Name
		if b.Dep >= 0 {
			other = p.Dependencies[b.Dep].Name
		}
		if b.Limit != "" {
			out = append(out, other+" "+b.Requested+" allows "+b.Limit)
		} else {
			out = append(out, other+" "+b.Requested+" first to "+b.Minimum)
		}
	}
	return strings.Join(out, "; ")
}

func lockOf(packages ...string) string {
	out := "version = 1\nrequires-python = \">=3.10\"\n"
	for _, p := range packages {
		out += "\n[[package]]\n" + p + "\n"
	}
	return out
}

func locked(name, version string, requires ...string) string {
	out := "name = \"" + name + "\"\nversion = \"" + version + "\"\nsource = { registry = \"https://pypi.org/simple\" }"
	if len(requires) > 0 {
		out += "\ndependencies = ["
		for _, r := range requires {
			out += "{ name = \"" + r + "\" }, "
		}
		out += "]"
	}
	return out
}

func rootPackage(requires ...string) string {
	return strings.Replace(locked("app", "0.1.0", requires...), `registry = "https://pypi.org/simple"`, `virtual = "."`, 1)
}

func uvProject(deps, rest string) string {
	return "[project]\nname = \"app\"\nversion = \"0.1.0\"\nrequires-python = \">=3.10\"\ndependencies = [" + deps + "]\n" + rest
}

func flaskIndex() map[string][]release {
	return map[string][]release{
		"flask": {
			{version: "2.2.5", requires: []string{"click>=8.0"}},
			{version: "2.3.0", requires: []string{"click>=8.0"}},
			{version: "2.3.3", requires: []string{"click>=8.1.3"}},
			{version: "3.0.3", requires: []string{"click>=8.1.3"}},
		},
		"click": {{version: "8.0.4"}, {version: "8.1.7"}},
	}
}

// A newer version that requires more of another declared package than the
// project lets it have is blocked by that one.
func TestBlockersOfARequirement(t *testing.T) {
	lock := lockOf(rootPackage("flask", "click"), locked("flask", "2.2.5", "click"), locked("click", "8.0.4"))
	index := func(flask303 ...string) map[string][]release {
		out := flaskIndex()
		out["flask"][3].requires = flask303
		return out
	}
	tests := []struct {
		name, deps, rest string
		index            map[string][]release
		to, want         string
	}{
		{"held range", `"flask>=2.2", "click>=8.0,<8.1"`, "", nil, "3.0.3", "click >=8.0,<8.1 allows flask <2.3.3"},
		{"held range, a version it allows", `"flask>=2.2", "click>=8.0,<8.1"`, "", nil, "2.3.0", ""},
		{"a requirement another move clears", `"flask>=2.2", "click==8.0.4"`, "", nil, "3.0.3", "click ==8.0.4 first to >=8.1.3"},
		{"a requirement wide enough", `"flask>=2.2", "click>=8.0"`, "", nil, "3.0.3", ""},
		{"a group's declaration", `"flask>=2.2"`, "[dependency-groups]\ndev = [\"click>=8.0,<8.1\"]\n", nil, "3.0.3", "click >=8.0,<8.1 allows flask <2.3.3"},
		{"a build requirement", `"flask>=2.2"`, "[build-system]\nrequires = [\"click>=8.0,<8.1\"]\n", nil, "3.0.3", ""},
		{"overridden", `"flask>=2.2", "click>=8.0,<8.1"`, "[tool.uv]\noverride-dependencies = [\"click==8.0.4\"]\n", nil, "3.0.3", ""},
		{"metadata of its own", `"flask>=2.2", "click>=8.0,<8.1"`, "[[tool.uv.dependency-metadata]]\nname = \"flask\"\n", nil, "3.0.3", ""},
		{"conflicting extras", `"flask>=2.2", "click>=8.0,<8.1"`, "[tool.uv]\nconflicts = [[{ extra = \"a\" }, { extra = \"b\" }]]\n", nil, "3.0.3", ""},
		{"required on one platform", `"flask>=2.2", "click>=8.0,<8.1"`, "", index(`click>=8.1.3; sys_platform == "win32"`), "3.0.3", ""},
		{"required by an extra", `"flask>=2.2", "click>=8.0,<8.1"`, "", index(`click>=8.1.3; extra == "cli"`), "3.0.3", ""},
		{"required on Pythons it has left", `"flask>=2.2", "click>=8.0,<8.1"`, "", index(`click>=8.1.3; python_version < "3.10"`), "3.0.3", ""},
		{"required on every Python it has", `"flask>=2.2", "click>=8.0,<8.1"`, "", index(`click>=8.1.3; python_version >= "3.8"`), "3.0.3", "click >=8.0,<8.1 allows flask <2.3.3"},
		{"declared on one platform", `"flask>=2.2", "click>=8.0,<8.1; sys_platform == 'win32'"`, "", nil, "3.0.3", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.index == nil {
				tt.index = flaskIndex()
			}
			a, p, _ := assessed(t, context.Background(), newWheelIndex(t, tt.index), http.NotFoundHandler(),
				map[string]string{"pyproject.toml": uvProject(tt.deps, tt.rest), "uv.lock": lock})
			if got := blocked(t, a, p, "flask", tt.to); got != tt.want {
				t.Errorf("flask to %s: %q, want %q", tt.to, got, tt.want)
			}
			limits := len(a.Limits(p, depIndex(t, p, "flask"), ecosystem.PublishedVersion{Version: tt.to}))
			if want := strings.Count(tt.want, " allows "); limits != want {
				t.Errorf("%d limits, want %d", limits, want)
			}
		})
	}
}

// A locked package caps what it depends on, until a newer version of it
// allows more.
func TestBlockersOfALockedPackage(t *testing.T) {
	index := func(theme ...release) map[string][]release {
		return map[string][]release{"docutils": {{version: "0.21.2"}, {version: "0.22"}}, "theme": theme}
	}
	old := release{version: "3.0.2", requires: []string{"docutils>=0.18,<0.22"}}
	tests := []struct {
		name, deps string
		index      map[string][]release
		want       string
	}{
		{"its newest version", `"docutils>=0.20", "theme>=3"`, index(old), "theme 3.0.2 allows docutils >=0.18,<0.22"},
		{"not declared", `"docutils>=0.20"`, index(old), "theme 3.0.2 allows docutils >=0.18,<0.22"},
		{"a newer one it may move to", `"docutils>=0.20", "theme>=3"`, index(old, release{version: "3.1.0", requires: []string{"docutils>=0.18,<0.23"}}), ""},
		{"a newer one its pin leaves out", `"docutils>=0.20", "theme==3.0.2"`, index(old, release{version: "3.1.0", requires: []string{"docutils>=0.18,<0.23"}}), "theme ==3.0.2 first to >=3.1.0"},
		{"a version between the two may allow it", `"docutils>=0.20"`, map[string][]release{
			"docutils": {{version: "0.21.2"}, {version: "0.22"}, {version: "0.23"}},
			"theme":    {old, {version: "3.1.0", requires: []string{"docutils==0.22"}}, {version: "3.2.0", requires: []string{"docutils==0.23"}}},
		}, ""},
		{"on one platform", `"docutils>=0.20"`, index(release{version: "3.0.2", requires: []string{`docutils<0.22; sys_platform == "win32"`}}), ""},
		{"no metadata", `"docutils>=0.20"`, index(release{version: "3.0.2", requires: old.requires, noMetadata: true}), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, p, _ := assessed(t, context.Background(), newWheelIndex(t, tt.index), http.NotFoundHandler(), map[string]string{
				"pyproject.toml": uvProject(tt.deps, ""),
				"uv.lock":        lockOf(rootPackage("docutils", "theme"), locked("docutils", "0.21.2"), locked("theme", "3.0.2", "docutils")),
			})
			if got := blocked(t, a, p, "docutils", "0.22"); got != tt.want {
				t.Errorf("docutils to 0.22: %q, want %q", got, tt.want)
			}
		})
	}
}

// A build requirement is resolved outside the lockfile, so what is locked
// does not cap it.
func TestNoBlockersOfABuildRequirement(t *testing.T) {
	a, p, _ := assessed(t, context.Background(), newWheelIndex(t, map[string][]release{
		"setuptools": {{version: "80.0"}, {version: "82.0"}}, "torch": {{version: "2.0", requires: []string{"setuptools<82"}}},
	}), http.NotFoundHandler(), map[string]string{
		"pyproject.toml": uvProject(`"torch>=2"`, "[build-system]\nrequires = [\"setuptools>=80.0\"]\n"),
		"uv.lock":        lockOf(rootPackage("torch"), locked("setuptools", "80.0"), locked("torch", "2.0", "setuptools")),
	})
	if got := blocked(t, a, p, "setuptools", "82.0"); got != "" {
		t.Errorf("setuptools to 82.0: %q", got)
	}
}

// poetry.lock and pdm.lock resolve as a whole too; a requirements.txt does
// not, so pip has no limits.
func TestBlockersByTool(t *testing.T) {
	const packages = "[[package]]\nname = \"flask\"\nversion = \"2.2.5\"\n\n[package.dependencies]\nclick = \">=8.0\"\n\n[[package]]\nname = \"click\"\nversion = \"8.0.4\"\n"
	limit := "click >=8.0,<8.1 allows flask <2.3.3"
	tests := map[string]struct {
		files map[string]string
		want  string
	}{
		"poetry": {map[string]string{
			"pyproject.toml": "[tool.poetry]\nname = \"p\"\n[tool.poetry.dependencies]\npython = \">=3.10\"\nflask = \">=2.2\"\nclick = \">=8.0,<8.1\"\n",
			"poetry.lock":    "# This file is automatically @generated by Poetry 2.1.1 and should not be changed by hand.\n\n" + packages,
		}, limit},
		"pdm": {map[string]string{
			"pyproject.toml": uvProject(`"flask>=2.2", "click>=8.0,<8.1"`, "[tool.pdm]\n"),
			"pdm.lock":       "[metadata]\ngroups = [\"default\"]\n\n[[package]]\nname = \"flask\"\nversion = \"2.2.5\"\ndependencies = [\"click>=8.0\"]\n\n[[package]]\nname = \"click\"\nversion = \"8.0.4\"\n",
		}, limit},
		"pip": {map[string]string{"requirements.txt": "flask==2.2.5\nclick>=8.0,<8.1\n"}, ""},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			manifest := "pyproject.toml"
			if name == "pip" {
				manifest = "requirements.txt"
			}
			a, p, _ := assessed(t, context.Background(), newWheelIndex(t, flaskIndex()), http.NotFoundHandler(), tt.files, manifest)
			if got := blocked(t, a, p, "flask", "3.0.3"); got != tt.want {
				t.Errorf("flask to 3.0.3: %q, want %q", got, tt.want)
			}
		})
	}
}

// The members of a uv workspace share one lockfile, so one member's
// requirement limits another's update.
func TestBlockersOfAWorkspaceMember(t *testing.T) {
	a, p, _ := assessed(t, context.Background(), newWheelIndex(t, flaskIndex()), http.NotFoundHandler(), map[string]string{
		"pyproject.toml":     uvProject(`"flask>=2.2"`, "[tool.uv.workspace]\nmembers = [\"lib\"]\n"),
		"lib/pyproject.toml": "[project]\nname = \"lib\"\nversion = \"0.1.0\"\nrequires-python = \">=3.10\"\ndependencies = [\"click>=8.0,<8.1\"]\n",
		"uv.lock":            lockOf(rootPackage("flask"), strings.Replace(strings.Replace(rootPackage("click"), "app", "lib", 1), `"."`, `"lib"`, 1), locked("flask", "2.2.5", "click"), locked("click", "8.0.4")),
	}, "pyproject.toml", "lib/pyproject.toml")
	if got, want := blocked(t, a, p, "flask", "3.0.3"), "click >=8.0,<8.1 allows flask <2.3.3"; got != want {
		t.Errorf("flask to 3.0.3: %q, want %q", got, want)
	}
}

// A package that only another member of the workspace uses limits this one
// too: they share the lockfile.
func TestBlockersOfAnotherMembersPackage(t *testing.T) {
	index := newWheelIndex(t, map[string][]release{
		"httpx": {{version: "0.28.1"}, {version: "0.29.0"}}, "client": {{version: "4.0", requires: []string{"httpx<0.29"}}},
	})
	a, p, _ := assessed(t, context.Background(), index, http.NotFoundHandler(), map[string]string{
		"pyproject.toml":     uvProject(`"httpx>=0.27"`, "[tool.uv.workspace]\nmembers = [\"lib\"]\n"),
		"lib/pyproject.toml": "[project]\nname = \"lib\"\nversion = \"0.1.0\"\nrequires-python = \">=3.10\"\ndependencies = [\"client>=4\"]\n",
		"uv.lock": lockOf(rootPackage("httpx"), strings.Replace(strings.Replace(rootPackage("client"), "app", "lib", 1), `"."`, `"lib"`, 1),
			locked("httpx", "0.28.1"), locked("client", "4.0", "httpx")),
	}, "pyproject.toml", "lib/pyproject.toml")
	if got, want := blocked(t, a, p, "httpx", "0.29.0"), "client 4.0 allows httpx <0.29"; got != want {
		t.Errorf("httpx to 0.29.0: %q, want %q", got, want)
	}
}

// A package declared twice moves no further than the narrower range.
func TestBlockersOfASecondDeclaration(t *testing.T) {
	for declared, want := range map[string]string{
		"click>=8.0":       "click >=8.0,<8.1 allows click >=8.0,<8.1",
		"click>=8.0,<9":    "click >=8.0,<8.1 allows click >=8.0,<8.1",
		"click>=8.0,<=8.1": "", // past its own range the two move together
	} {
		a, p, _ := assessed(t, context.Background(), newWheelIndex(t, flaskIndex()), http.NotFoundHandler(), map[string]string{
			"pyproject.toml": uvProject(`"`+declared+`"`, "[dependency-groups]\ndev = [\"click>=8.0,<8.1\"]\n"),
			"uv.lock":        lockOf(rootPackage("click"), locked("click", "8.0.4")),
		})
		if got := blocked(t, a, p, "click", "8.1.7"); got != want {
			t.Errorf("%s to 8.1.7: %q, want %q", declared, got, want)
		}
	}
}

// When every version the walk reads clashes, the older ones it did not
// read count as limited too, but not the one the project is at.
func TestLimitsPastTheWalk(t *testing.T) {
	index := flaskIndex()
	index["flask"] = []release{{version: "2.0", requires: []string{"click>=8.0"}}}
	for i := 1; i <= maxLimitWalk+2; i++ {
		index["flask"] = append(index["flask"], release{version: fmt.Sprintf("3.%d", i), requires: []string{"click>=8.1.3"}})
	}
	a, p, _ := assessed(t, context.Background(), newWheelIndex(t, index), http.NotFoundHandler(), map[string]string{
		"pyproject.toml": uvProject(`"flask>=2.0", "click>=8.0,<8.1"`, ""),
		"uv.lock":        lockOf(rootPackage("flask", "click"), locked("flask", "2.0", "click"), locked("click", "8.0.4")),
	})
	for version, want := range map[string]bool{"3.18": true, "3.1": true, "2.0": false} {
		if got := blocked(t, a, p, "flask", version) != ""; got != want {
			t.Errorf("flask to %s: limited %v, want %v", version, got, want)
		}
	}
}

// update PACKAGE assesses that package alone; the rest of the project still
// limits it.
func TestBlockersOfOneAssessedPackage(t *testing.T) {
	a, p, _ := assessed(t, context.Background(), newWheelIndex(t, flaskIndex()), http.NotFoundHandler(), map[string]string{
		"pyproject.toml": uvProject(`"flask>=2.2", "click>=8.0,<8.1"`, ""),
		"uv.lock":        lockOf(rootPackage("flask", "click"), locked("flask", "2.2.5", "click"), locked("click", "8.0.4")),
	})
	alone := p
	alone.Dependencies = []ecosystem.Dependency{p.Dependencies[depIndex(t, p, "flask")]}
	ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{alone})
	limits := a.Limits(p, depIndex(t, p, "flask"), ecosystem.PublishedVersion{Version: "3.0.3"})
	if len(limits) != 1 || limits[0].Limit != "flask <2.3.3" {
		t.Errorf("limits = %+v", limits)
	}
}

// With a later step to run, Assess reads no requirements; Followups does,
// and names the rows it changed.
func TestFollowupsLearnLimits(t *testing.T) {
	index := newWheelIndex(t, flaskIndex())
	a, p, out := assessed(t, ecosystem.WithFollowups(context.Background()), index, http.NotFoundHandler(), map[string]string{
		"pyproject.toml": uvProject(`"flask>=2.2", "click>=8.0,<8.1"`, ""),
		"uv.lock":        lockOf(rootPackage("flask", "click"), locked("flask", "2.2.5", "click"), locked("click", "8.0.4")),
	})
	asked := func() bool {
		index.mu.Lock()
		defer index.mu.Unlock()
		return slices.ContainsFunc(slices.Collect(maps.Keys(index.hits)), func(path string) bool { return strings.HasSuffix(path, ".metadata") })
	}
	if asked() || blocked(t, a, p, "flask", "3.0.3") != "" {
		t.Error("Assess read requirements although Followups comes after it")
	}
	var rows []string
	a.Followups(context.Background(), []ecosystem.Project{p}, [][]ecosystem.Assessment{out}, func(_, dep int, d ecosystem.Detail) {
		if d.Limits {
			rows = append(rows, p.Dependencies[dep].Name)
		}
	})
	if !slices.Equal(rows, []string{"flask"}) || !asked() || blocked(t, a, p, "flask", "3.0.3") == "" {
		t.Errorf("rows = %v, blocked = %q", rows, blocked(t, a, p, "flask", "3.0.3"))
	}
}

// The requirements of a private package are asked of its own index alone.
func TestLimitsKeepPrivateNamesPrivate(t *testing.T) {
	public := newWheelIndex(t, map[string][]release{"click": {{version: "8.0.4"}, {version: "8.1.7"}}})
	private := newWheelIndex(t, map[string][]release{"corp-cli": {{version: "1.0", requires: []string{"click<8.1"}}}})
	a, p, _ := assessed(t, context.Background(), public, private, map[string]string{
		"pyproject.toml": uvProject(`"click>=8.0", "corp-cli>=1; python_version >= '3.10'"`, "[[tool.uv.index]]\nname = \"corp\"\nurl = \"https://corp.test/simple\"\n"),
		"uv.lock": lockOf(rootPackage("click", "corp-cli"), locked("click", "8.0.4"),
			strings.Replace(locked("corp-cli", "1.0", "click"), "pypi.org", "corp.test", 1)),
	})
	if got, want := blocked(t, a, p, "click", "8.1.7"), "corp-cli 1.0 allows click <8.1"; got != want {
		t.Errorf("click to 8.1.7: %q, want %q", got, want)
	}
	for asked := range public.hits {
		if strings.Contains(strings.ReplaceAll(strings.ToLower(asked), "_", "-"), "corp-cli") {
			t.Errorf("PyPI was asked for %s", asked)
		}
	}
}

func TestMarkerHolds(t *testing.T) {
	tests := []struct {
		marker, python string
		want           truth
	}{
		{"", "", yes},
		{`python_version >= "3.8"`, "3.10", yes},
		{`python_version >= "3.10"`, "3.10.4", yes},
		{`python_version > "3.10"`, "3.10.4", maybe},
		{`python_version >= "3.12"`, "3.10", maybe},
		{`python_version < "3.10"`, "3.10", no},
		{`python_version < "3.11"`, "3.10", maybe},
		{`python_version <= "3.9"`, "3.10", no},
		{`python_version == "3.9"`, "3.10", no},
		{`python_version == "3.10"`, "3.10", maybe},
		{`python_version != "3.9"`, "3.10", yes},
		{`python_full_version >= "3.10.2"`, "3.10", maybe},
		{`python_full_version < "3.10.2"`, "3.10.4", no},
		{`"3.8" <= python_version`, "3.10", yes},
		{`"3.9" == python_version`, "3.10", no},
		{`python_full_version == "3.8.*"`, "3.12", no},
		{`python_full_version != "3.8.*"`, "3.12", yes},
		{`python_full_version == "3.8.*"`, "3.8.5", maybe},
		{`python_full_version == "3.8.*"`, "=3.8", yes},
		{`python_full_version == "3.8.*"`, "=3.8.5", yes},
		{`python_full_version != "3.8.*"`, "=3.8.5", no},
		{`python_full_version == "3.8.*"`, "=3.12", no},
		{`python_full_version == "3.8.1"`, "=3.8", maybe},
		{`python_version >= "3.8"`, "", maybe},
		{`sys_platform == "win32"`, "3.10", maybe},
		{`python_version < "3.10" and sys_platform == "win32"`, "3.10", no},
		{`python_version >= "3.8" and sys_platform == "win32"`, "3.10", maybe},
		{`python_version >= "3.8" or sys_platform == "win32"`, "3.10", yes},
		{`python_version < "3.10" or sys_platform == "win32"`, "3.10", maybe},
		{`(python_version < "3.10" or python_version >= "3.8") and python_version != "3.7"`, "3.10", yes},
		{`not a marker`, "3.10", maybe},
	}
	for _, tt := range tests {
		var python *Version
		at, exact := strings.CutPrefix(tt.python, "=")
		if v, err := ParseVersion(at); err == nil {
			python = &v
		}
		if got := (environment{python: python, exact: exact}).holds(tt.marker); got != tt.want {
			t.Errorf("holds(%q, %s) = %v, want %v", tt.marker, tt.python, got, tt.want)
		}
	}
}
