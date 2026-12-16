package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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

func (f *twoFileRemover) RemoveDependency(ctx context.Context, project ecosystem.Project, dep int) ([]edit.Change, error) {
	changes, err := f.fakeManager.RemoveDependency(ctx, project, dep)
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
