package main

import (
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// add, update, and remove change manifests only and run no package
// manager; the JSON says which lockfile each edit leaves behind. --restore
// runs the full restore, and a dry run runs nothing. npm is the recording
// fake on PATH: nothing real runs.

// lockfileEdits are an add, an update past the declared range, and a
// removal in mixedWorkspace's web project, each one manifest edit.
var lockfileEdits = []struct {
	verb    string
	args    []string
	pkg     string
	version string
}{
	{"add", []string{"add", "is-odd", "--file", "web/package.json", "--version", "3.0.1"}, "is-odd", "3.0.1"},
	// shared's "~1.0.0" is a hold: going past it takes --include-pinned.
	{"update", []string{"update", "shared", "--file", "web/package.json", "--version", "1.2.0", "--include-pinned"}, "shared", "1.2.0"},
	{"remove", []string{"remove", "left-pad", "--file", "web/package.json"}, "left-pad", ""},
}

// lockfileEditWorkspace is mixedWorkspace with npm recording on PATH.
func lockfileEditWorkspace(t *testing.T) (root, calls string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	useFakeManagers(t, npmManager)
	root = mixedWorkspace(t)
	calls = filepath.Join(t.TempDir(), "calls")
	installFakeTool(t, "npm", "record")
	t.Setenv("GUGET_FAKE_TOOL_LOG", calls)
	return root, calls
}

func TestCLIEditsRunNoToolAndLeaveTheLockfileBehind(t *testing.T) {
	for _, c := range lockfileEdits {
		t.Run(c.verb, func(t *testing.T) {
			root, calls := lockfileEditWorkspace(t)
			manifest := filepath.Join(root, "web", "package.json")
			lockfile := filepath.Join(root, "web", "package-lock.json")
			before := readFile(t, lockfile)
			code, stdout, stderr := runHermetic(t, append(c.args, "--project", root, "--format", "json")...)
			if code != ExitSuccess {
				t.Fatalf("code %d: %s", code, stderr)
			}
			if runs := runsIn(t, calls); len(runs) > 0 {
				t.Fatalf("npm ran %q", runs)
			}
			doc := decodePlan(t, stdout)
			if len(doc.Changes) != 1 || doc.Status != "changed" || !slices.Equal(doc.Changed, []string{manifest}) || doc.Restore != "not-requested" {
				t.Errorf("changes %+v, status %q, changed %q, restore %q", doc.Changes, doc.Status, doc.Changed, doc.Restore)
			}
			want := lockfileBehindRow{Ecosystem: "npm", Project: "web", ProjectPath: manifest, Lockfile: lockfile, Edited: true, PendingMoves: []pendingMoveRow{}, Restore: "guget restore --file web/package.json"}
			if len(doc.LockfilesBehind) != 1 || !reflect.DeepEqual(doc.LockfilesBehind[0], want) {
				t.Errorf("lockfilesBehind = %+v, want %+v", doc.LockfilesBehind, want)
			}
			if readFile(t, lockfile) != before {
				t.Error("package-lock.json changed")
			}
			if !strings.Contains(stderr, "runs no package manager; to bring web/package-lock.json up to date, pass --restore, or run guget restore --file web/package.json later") {
				t.Errorf("stderr does not say the lockfile is behind:\n%s", stderr)
			}
		})
	}
}

func TestCLIEditDryRunListsTheLockfileBehindAndRunsNothing(t *testing.T) {
	for _, c := range lockfileEdits {
		t.Run(c.verb, func(t *testing.T) {
			root, calls := lockfileEditWorkspace(t)
			manifest := filepath.Join(root, "web", "package.json")
			before := readFile(t, manifest)
			code, stdout, stderr := runHermetic(t, append(c.args, "--project", root, "--dry-run", "--format", "json")...)
			if code != ExitSuccess {
				t.Fatalf("code %d: %s", code, stderr)
			}
			if runs := runsIn(t, calls); len(runs) > 0 {
				t.Fatalf("a dry run ran %q", runs)
			}
			doc := decodePlan(t, stdout)
			if len(doc.Changes) != 1 || len(doc.LockfilesBehind) != 1 || !doc.LockfilesBehind[0].Edited {
				t.Errorf("changes %+v, lockfilesBehind %+v", doc.Changes, doc.LockfilesBehind)
			}
			if len(doc.Changed) != 0 || readFile(t, manifest) != before {
				t.Errorf("a dry run changed %q", doc.Changed)
			}
		})
	}
}

func TestCLIEditWithRestoreInstallsOnce(t *testing.T) {
	for _, c := range lockfileEdits {
		t.Run(c.verb, func(t *testing.T) {
			root, calls := lockfileEditWorkspace(t)
			code, stdout, stderr := runHermetic(t, append(c.args, "--project", root, "--restore", "--format", "json")...)
			if code != ExitSuccess {
				t.Fatalf("code %d: %s", code, stderr)
			}
			if runs := runsIn(t, calls); strings.Join(runs, "\n") != "web: npm install --no-audit --no-fund" {
				t.Fatalf("npm ran %q", runs)
			}
			doc := decodePlan(t, stdout)
			if doc.Restore != "succeeded" || len(doc.Changes) != 1 || len(doc.LockfilesBehind) != 0 {
				t.Errorf("restore %q, changes %+v, lockfilesBehind %+v", doc.Restore, doc.Changes, doc.LockfilesBehind)
			}
			if strings.Contains(stderr, "runs no package manager") {
				t.Errorf("--restore still gets the warning:\n%s", stderr)
			}
		})
	}
}

// A .NET project's packages.lock.json is behind after an edit too:
// lockfilesBehind lists it, for the project's own file and for a shared
// Directory.Packages.props, and a project without one is left out.
func TestCLINuGetEditLeavesTheLockFileBehind(t *testing.T) {
	for _, c := range []struct{ name, props, project string }{
		{"project file", "", `<PackageReference Include="A" Version="1.0.0"/>`},
		{"central props", `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup><PackageVersion Include="A" Version="1.0.0"/></ItemGroup></Project>`, `<PackageReference Include="A"/>`},
	} {
		t.Run(c.name, func(t *testing.T) {
			isolateNuGetUser(t)
			feed := newGoldenFeed(t, []goldenFeedPackage{registrationPackage("A")}, false)
			root := t.TempDir()
			project := func(lock string) string {
				return `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework>` + lock + `</PropertyGroup><ItemGroup>` + c.project + `</ItemGroup></Project>`
			}
			mustWriteFile(t, filepath.Join(root, "Locked", "Locked.csproj"), project(`<RestorePackagesWithLockFile>true</RestorePackagesWithLockFile>`))
			mustWriteFile(t, filepath.Join(root, "Locked", "packages.lock.json"), `{"version":1,"dependencies":{"net8.0":{"A":{"type":"Direct","requested":"[1.0.0, )","resolved":"1.0.0"}}}}`)
			mustWriteFile(t, filepath.Join(root, "Free", "Free.csproj"), project(""))
			if c.props != "" {
				mustWriteFile(t, filepath.Join(root, "Directory.Packages.props"), c.props)
			}
			mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+feed.indexURL()+`"/></packageSources></configuration>`)
			_, stdout, stderr := runHermetic(t, "update", "A", "--all", "--version", "1.5.0", "--project", root, "--format", "json")
			doc := decodePlan(t, stdout)
			if doc.Status != "changed" || len(doc.LockfilesBehind) != 1 {
				t.Fatalf("status %q, lockfilesBehind %+v: %s", doc.Status, doc.LockfilesBehind, stderr)
			}
			row := doc.LockfilesBehind[0]
			if row.Ecosystem != "nuget" || row.Lockfile != filepath.Join(root, "Locked", "packages.lock.json") || !row.Edited || row.Restore != "guget restore --file Locked/Locked.csproj" {
				t.Errorf("lockfilesBehind = %+v", row)
			}
			if !strings.Contains(stderr, "to bring Locked/packages.lock.json up to date, pass --restore") {
				t.Errorf("stderr: %s", stderr)
			}
		})
	}
}

// Members that share a lockfile guget leaves behind name it once.
func TestSharedLockfileIsNamedOnce(t *testing.T) {
	isolateEcosystemHome(t)
	resetEcosystemsAfter(t)
	serveTwoVersions(t, "alpha")
	root := writeWorkspace(t, map[string]string{
		"package.json":        `{"name": "root", "private": true, "packageManager": "pnpm@10.12.1"}`,
		"pnpm-workspace.yaml": "packages:\n  - a\n  - b\ncatalog:\n  alpha: ^1.0.0\n",
		"a/package.json":      `{"name": "a", "dependencies": {"alpha": "catalog:"}}`,
		"b/package.json":      `{"name": "b", "dependencies": {"alpha": "catalog:"}}`,
		"pnpm-lock.yaml":      "lockfileVersion: '6.0'\n",
	})
	code, stdout, stderr := runHermetic(t, "update", "alpha", "--all", "--version", "2.0.0", "--project", root, "--format", "json")
	doc := decodePlan(t, stdout)
	if code != ExitSuccess || len(doc.LockfilesBehind) != 2 {
		t.Fatalf("code %d, lockfilesBehind %+v: %s", code, doc.LockfilesBehind, stderr)
	}
	if !slices.ContainsFunc(doc.Warnings, func(w string) bool { return strings.Contains(w, "to bring pnpm-lock.yaml up to date") }) {
		t.Errorf("warnings %q", doc.Warnings)
	}
}
