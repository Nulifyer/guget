package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// npmManager answers as an npm registry that publishes is-odd 1.0.0 and
// 3.0.1 (3.0.0 deprecated), left-pad 1.0.0 through 1.3.0, and mistagged
// 6.0.2 with a newer version its latest tag passes over.
func npmManager(a ecosystem.Adapter) ecosystem.Adapter {
	if a.ID() != ecosystem.NPM {
		return a
	}
	return &fakeManager{
		Adapter: a,
		search: map[string][]ecosystem.SearchResult{
			"odd": {{Name: "is-odd", Latest: "3.0.1", Description: "Is it odd?", Source: "https://registry.npmjs.org/"}, {Name: "odd", Latest: "0.1.0", Source: "https://registry.npmjs.org/"}},
		},
		packages: map[string]ecosystem.PackageInfo{
			"is-odd": {Name: "is-odd", Source: "https://registry.npmjs.org/", Versions: []ecosystem.PublishedVersion{
				{Version: "3.0.1"}, {Version: "3.0.0", Deprecated: "use 3.0.1"}, {Version: "1.0.0"},
			}},
			"left-pad": {Name: "left-pad", Versions: []ecosystem.PublishedVersion{{Version: "1.3.0"}, {Version: "1.0.0"}}},
			"shared":   {Name: "shared", Versions: []ecosystem.PublishedVersion{{Version: "1.2.0"}, {Version: "1.0.0"}}},
			"mistagged": {Name: "mistagged", Recommended: "6.0.2", Versions: []ecosystem.PublishedVersion{
				{Version: "6.65.7"}, {Version: "6.0.2"}, {Version: "6.0.1"},
			}},
		},
		registries: []ecosystem.Registry{
			{URL: "https://registry.npmjs.org/", Scope: "all", Public: true},
			{Name: "@corp", URL: "https://token:secret@npm.corp.example/", Scope: "@corp/*", Authenticated: true, ConfiguredIn: ".npmrc"},
		},
	}
}

func TestAddWritesAnotherEcosystemsManifest(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	useFakeManagers(t, npmManager)
	root := mixedWorkspace(t)
	manifest := filepath.Join(root, "web", "package.json")
	before, _ := os.ReadFile(manifest)

	code, stdout, stderr := runHermetic(t, "add", "is-odd", "--project", root, "--file", "web/package.json", "--version", "3.0.1", "--dry-run", "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("dry run: code %d: %s", code, stderr)
	}
	plan := decodePlan(t, stdout)
	if len(plan.Changes) != 1 || plan.Changes[0].Operation != "add reference" || plan.Changes[0].Path != manifest || plan.Changes[0].Version != "3.0.1" {
		t.Fatalf("changes = %+v", plan.Changes)
	}
	if len(plan.LockfilesBehind) != 1 || !plan.LockfilesBehind[0].Edited || plan.LockfilesBehind[0].Restore != "guget restore --file web/package.json" {
		t.Fatalf("lockfilesBehind = %+v", plan.LockfilesBehind)
	}
	if after, _ := os.ReadFile(manifest); string(after) != string(before) {
		t.Fatal("dry run wrote the manifest")
	}

	for _, c := range []struct {
		args []string
		code ExitCode
		want string
	}{
		{[]string{"--version", "2.0.0"}, ExitRefused, "is-odd 2.0.0 is not published in the registries web uses; the newest is 3.0.1"},
		{[]string{"--version", "not a version"}, ExitUsage, "not a npm version"},
		{[]string{"--version", "3.0.1", "--kind", "peerDeps"}, ExitUsage, `no "peerDeps" section; choose dependencies, devDependencies`},
		{[]string{"--version", "3.0.1", "--file", "Api/Api.csproj"}, ExitUsage, "more than one ecosystem (nuget, npm)"},
	} {
		args := append([]string{"add", "is-odd", "--project", root, "--file", "web/package.json", "--dry-run"}, c.args...)
		if code, _, stderr := runHermetic(t, args...); code != c.code || !strings.Contains(stderr, c.want) {
			t.Errorf("%v: code %d, want %d with %q: %s", c.args, code, c.code, c.want, stderr)
		}
	}

	code, _, stderr = runHermetic(t, "add", "is-odd", "--project", root, "--file", "web/package.json", "--version", "3.0.0", "--kind", "Dependencies")
	if code != ExitSuccess {
		t.Fatalf("apply: code %d: %s", code, stderr)
	}
	if !strings.Contains(stderr, "is deprecated: use 3.0.1") || !strings.Contains(stderr, "--restore") || !strings.Contains(stderr, "add: changed") {
		t.Errorf("stderr lacks the deprecation, lockfile hint, or change: %s", stderr)
	}
	data, _ := os.ReadFile(manifest)
	if !strings.Contains(string(data), `"dependencies": {`+"\n"+`    "is-odd": "^3.0.0",`) {
		t.Errorf("package.json:\n%s", data)
	}
}

// publishedManager is a real PackageManager whose registry publishes one
// version, 0.6.9, of every package.
type publishedManager struct{ ecosystem.PackageManager }

func (publishedManager) Package(_ context.Context, _ ecosystem.Project, name string) (ecosystem.PackageInfo, error) {
	return ecosystem.PackageInfo{Name: name, Versions: []ecosystem.PublishedVersion{{Version: "0.6.9"}}}, nil
}

func (m publishedManager) NewSection(p ecosystem.Project, kind string) (string, error) {
	if creator, ok := m.PackageManager.(ecosystem.SectionCreator); ok {
		return creator.NewSection(p, kind)
	}
	return "", errors.New("no new sections")
}

// add creates a Python extra or group the manifest lacks and says so; a
// project that takes no package says why.
func TestAddCreatesASection(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	useFakeManagers(t, func(a ecosystem.Adapter) ecosystem.Adapter {
		if pm, ok := a.(ecosystem.PackageManager); ok {
			return publishedManager{pm}
		}
		return a
	})
	root := t.TempDir()
	const pyproject = "[project]\nname = \"demo\"\nversion = \"1.0\"\ndependencies = [] # none\n"
	mustWriteFile(t, filepath.Join(root, "py", "pyproject.toml"), pyproject)
	mustWriteFile(t, filepath.Join(root, "req", "requirements.txt"), "-r dev.txt\nflask==3.0.0\n")
	mustWriteFile(t, filepath.Join(root, "req", "dev.txt"), "pytest==8.0.0\n")
	mustWriteFile(t, filepath.Join(root, "rs", "Cargo.toml"), "[workspace]\nmembers = [\"a\"]\n")
	mustWriteFile(t, filepath.Join(root, "rs", "a", "Cargo.toml"), "[package]\nname = \"a\"\nversion = \"0.1.0\"\n")

	for _, tt := range []struct {
		pkg, file, kind string
		code            ExitCode
		want            string
	}{
		{"ruff", "py/pyproject.toml", "optional:style", ExitSuccess, "optional:style"},
		{"ruff", "py/pyproject.toml", "lint", ExitSuccess, "lint"},
		{"ruff", "py/pyproject.toml", "dependancies", ExitUsage, "choose dependencies, dev, lint, optional:style"},
		{"ruff", "req/dev.txt", "", ExitUsage, "--file req/requirements.txt"},
		{"ruff", "req/none.txt", "", ExitUsage, "not a discovered project"},
		{"serde", "rs/Cargo.toml", "", ExitRefused, "virtual workspace"},
	} {
		args := []string{"add", tt.pkg, "--project", root, "--file", tt.file}
		if tt.kind != "" {
			args = append(args, "--kind", tt.kind)
		}
		code, _, stderr := runHermetic(t, args...)
		if code != tt.code || !strings.Contains(stderr, tt.want) {
			t.Errorf("%s %s: code %d, want %d with %q: %s", tt.file, tt.kind, code, tt.code, tt.want, stderr)
		}
	}
	data, _ := os.ReadFile(filepath.Join(root, "py", "pyproject.toml"))
	if got := string(data); !strings.HasPrefix(got, pyproject) || !strings.Contains(got, "style = [\n    \"ruff>=0.6.9\",\n]") || !strings.Contains(got, "[dependency-groups]\nlint = [") {
		t.Errorf("pyproject.toml:\n%s", got)
	}
}

func TestAddReportsAFailedRegistry(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	useFakeManagers(t, func(a ecosystem.Adapter) ecosystem.Adapter {
		if a.ID() != ecosystem.NPM {
			return a
		}
		return &fakeManager{Adapter: a, packageErr: errors.New("registry.npmjs.org: 503")}
	})
	root := mixedWorkspace(t)
	code, _, stderr := runHermetic(t, "add", "is-odd", "--project", root, "--file", "web/package.json", "--version", "1.0.0")
	if code != ExitSource || !strings.Contains(stderr, "no registry supplied metadata for is-odd: registry.npmjs.org: 503") {
		t.Errorf("code %d: %s", code, stderr)
	}
}

func TestAddShowsAnUnfinishedAdapterRefusal(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	useFakeManagers(t, func(a ecosystem.Adapter) ecosystem.Adapter { return adapterOnly{a} })
	root := mixedWorkspace(t)
	code, _, stderr := runHermetic(t, "add", "is-odd", "--project", root, "--file", "web/package.json", "--version", "1.0.0")
	if code != ExitRefused || !strings.Contains(stderr, "cannot search, add, or remove npm packages") {
		t.Errorf("code %d: %s", code, stderr)
	}
}

// adapterOnly hides an adapter's PackageManager methods.
type adapterOnly struct{ ecosystem.Adapter }

func TestRemoveDeletesAnotherEcosystemsDeclaration(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	useFakeManagers(t, npmManager)
	root := mixedWorkspace(t)
	manifest := filepath.Join(root, "web", "package.json")

	// shared is declared by NuGet and npm.
	code, _, stderr := runHermetic(t, "remove", "shared", "--project", root, "--all", "--dry-run")
	if code != ExitRefused || !strings.Contains(stderr, "more than one ecosystem here (nuget, npm)") {
		t.Errorf("ambiguous remove: code %d: %s", code, stderr)
	}
	code, stdout, stderr := runHermetic(t, "remove", "shared", "--project", root, "--all", "--ecosystem", "npm", "--dry-run", "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("npm dry run: code %d: %s", code, stderr)
	}
	if plan := decodePlan(t, stdout); len(plan.Changes) != 1 || plan.Changes[0].Operation != "remove reference" || plan.Changes[0].Path != manifest {
		t.Fatalf("changes = %+v", plan.Changes)
	}
	code, _, stderr = runHermetic(t, "remove", "nothing-here", "--project", root, "--file", "web/package.json")
	if code != ExitRefused {
		t.Errorf("undeclared: code %d: %s", code, stderr)
	}

	code, stdout, stderr = runHermetic(t, "remove", "left-pad", "--project", root, "--file", "web/package.json", "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("apply: code %d: %s", code, stderr)
	}
	// Only package.json changes; package-lock.json is behind until a
	// restore.
	if plan := decodePlan(t, stdout); plan.Status != "changed" || len(plan.Changed) != 1 || plan.Changed[0] != manifest ||
		len(plan.LockfilesBehind) != 1 || plan.LockfilesBehind[0].Lockfile != filepath.Join(root, "web", "package-lock.json") {
		t.Errorf("document = %+v", plan)
	}
	data, _ := os.ReadFile(manifest)
	if strings.Contains(string(data), "left-pad") || !strings.Contains(string(data), `"shared"`) {
		t.Errorf("package.json:\n%s", data)
	}
}

func TestRemoveRollsBackWhenAWriteFails(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	root := mixedWorkspace(t)
	other := filepath.Join(root, "other.txt")
	mustWriteFile(t, other, "before")
	useFakeManagers(t, func(a ecosystem.Adapter) ecosystem.Adapter {
		if a.ID() != ecosystem.NPM {
			return a
		}
		return &twoFileRemover{fakeManager: fakeManager{Adapter: a}, other: other}
	})
	code, stdout, stderr := runHermetic(t, "remove", "left-pad", "--project", root, "--file", "web/package.json", "--format", "json")
	if code != ExitWrite {
		t.Fatalf("code %d: %s", code, stderr)
	}
	plan := decodePlan(t, stdout)
	if plan.Status != "failed" || len(plan.Conflicting) != 1 || plan.Error == nil {
		t.Errorf("document = %+v", plan)
	}
	if data, _ := os.ReadFile(filepath.Join(root, "web", "package.json")); !strings.Contains(string(data), "left-pad") {
		t.Errorf("package.json not rolled back:\n%s", data)
	}
}

// twoFileRemover removes from the manifest and plans a second change whose
// file changes before it is written, so the transaction fails after the
// first write.
type twoFileRemover struct {
	fakeManager
	other string
}

func (f *twoFileRemover) RemoveDependency(ctx context.Context, pending []edit.Change, project ecosystem.Project, dep int) ([]edit.Change, error) {
	changes, err := f.fakeManager.RemoveDependency(ctx, pending, project, dep)
	if err != nil {
		return nil, err
	}
	second, err := edit.NewChange(f.other, []byte("stale"), []byte("after"))
	return append(changes, second), err
}

// add without --version takes the update target of a new reference from the
// registries the manifest uses, in every ecosystem.
func TestAddWithoutVersionChoosesFromTheRegistry(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	useFakeManagers(t, npmManager)
	root := mixedWorkspace(t)
	code, stdout, stderr := runHermetic(t, "add", "is-odd", "--project", root, "--file", "web/package.json", "--dry-run", "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("code %d: %s", code, stderr)
	}
	plan := decodePlan(t, stdout)
	if len(plan.Changes) != 1 || plan.Changes[0].Version != "3.0.1" || plan.UpdateTarget == nil {
		t.Fatalf("plan = %+v", plan)
	}
	// As npm install does, it takes the latest tag's version.
	_, stdout, stderr = runHermetic(t, "add", "mistagged", "--project", root, "--file", "web/package.json", "--dry-run", "--format", "json")
	if plan := decodePlan(t, stdout); len(plan.Changes) != 1 || plan.Changes[0].Version != "6.0.2" {
		t.Fatalf("plan = %+v: %s", plan, stderr)
	}
	code, _, stderr = runHermetic(t, "add", "not-published", "--project", root, "--file", "web/package.json", "--dry-run")
	if code != ExitSource {
		t.Fatalf("unknown package: code %d: %s", code, stderr)
	}
}

// limitedManager is npmManager whose "limited" needs more of each project
// than it has: web takes 1.x, and old nothing.
type limitedManager struct{ *fakeManager }

func (f limitedManager) AssessAdd(_ context.Context, project ecosystem.Project, _, _ string, info ecosystem.PackageInfo) []ecosystem.PublishedVersion {
	fits := map[string][]string{"web": {"1.0.0", "1.5.0"}, "api": {"1.0.0", "2.0.0"}}[project.Name]
	out := slices.Clone(info.Versions)
	for i := range out {
		out[i].Compat = ecosystem.Incompatible
		if slices.Contains(fits, out[i].Version) {
			out[i].Compat = ecosystem.Compatible
		}
	}
	return out
}

// add without --version picks what update would: the newest version every
// target's platform can use, or a refusal that names the limits.
func TestAddWithoutVersionSuitsEveryTarget(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	useFakeManagers(t, func(a ecosystem.Adapter) ecosystem.Adapter {
		fake, ok := npmManager(a).(*fakeManager)
		if !ok {
			return a
		}
		fake.packages["limited"] = ecosystem.PackageInfo{Name: "limited", Versions: []ecosystem.PublishedVersion{{Version: "2.0.0"}, {Version: "1.5.0"}, {Version: "1.0.0"}}}
		return limitedManager{fake}
	})
	root := t.TempDir()
	for name, node := range map[string]string{"web": ">=18", "api": ">=20", "old": ">=10"} {
		mustWriteFile(t, filepath.Join(root, name, "package.json"), `{"name": "`+name+`", "engines": {"node": "`+node+`"}, "dependencies": {}}`)
	}
	for _, tt := range []struct {
		targets []string
		flag    string
		want    string // the version, or parts of the refusal
	}{
		{[]string{"web"}, "", "1.5.0"},
		{[]string{"api"}, "", "2.0.0"},
		{[]string{"web", "api"}, "", "1.0.0"},
		{[]string{"old"}, "", "old|node >=10|--version 2.0.0 adds it anyway"},
		{[]string{"web", "old"}, "", "every target|node >=18|node >=10|--version 2.0.0 adds it anyway"},
		{[]string{"old"}, "--update-target=stable", "2.0.0"},
	} {
		args := []string{"add", "limited", "--project", root, "--dry-run", "--format", "json"}
		for _, target := range tt.targets {
			args = append(args, "--file", target+"/package.json")
		}
		if tt.flag != "" {
			args = append(args, tt.flag)
		}
		code, stdout, stderr := runHermetic(t, args...)
		if !strings.Contains(tt.want, "|") {
			if code != ExitSuccess {
				t.Errorf("%v %s: code %d: %s", tt.targets, tt.flag, code, stderr)
			} else if plan := decodePlan(t, stdout); len(plan.Changes) != len(tt.targets) || plan.Changes[0].Version != tt.want {
				t.Errorf("%v %s: changes %+v, want %s", tt.targets, tt.flag, plan.Changes, tt.want)
			}
			// Only the stable policy writes one the platform cannot use.
			if warns := strings.Contains(filepath.ToSlash(stderr), "limited 2.0.0 does not support node >=10 (old/package.json)"); warns != (tt.flag != "") {
				t.Errorf("%v %s: warns %v: %s", tt.targets, tt.flag, warns, stderr)
			}
			continue
		}
		if code != ExitRefused {
			t.Errorf("%v: code %d, want a refusal", tt.targets, code)
		}
		for part := range strings.SplitSeq(tt.want, "|") {
			if !strings.Contains(stderr, part) {
				t.Errorf("%v: %q does not say %q", tt.targets, stderr, part)
			}
		}
	}
}
