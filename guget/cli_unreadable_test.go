package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTestFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A manifest Guget cannot read fails a listing of nothing else with exit 2,
// and makes a listing of other projects partial, naming the file once.
func TestListReportsUnreadableManifest(t *testing.T) {
	root := t.TempDir()
	bad := filepath.Join(root, "badnpm", "package.json")
	writeTestFile(t, bad, `{"name": "x", "dependencies": {`)

	code, _, stderr := runCLIForTest(t, "list", "--project", root, "--format", "json")
	if code != ExitWorkspace || strings.Count(stderr, "package.json") != 1 || !strings.Contains(stderr, "cannot read") {
		t.Fatalf("only an unreadable manifest: code=%d stderr=%s", code, stderr)
	}

	writeTestFile(t, filepath.Join(root, "goodnpm", "package.json"), `{"name": "y", "dependencies": {"left-pad": "1.0.0"}}`)
	code, stdout, stderr := runCLIForTest(t, "list", "--project", root, "--format", "json")
	if code != ExitPartial || strings.Count(stderr, "package.json") != 1 {
		t.Fatalf("one of two manifests unreadable: code=%d stderr=%s", code, stderr)
	}
	var doc struct {
		Status   string            `json:"status"`
		Packages []json.RawMessage `json:"packages"`
		Warnings []string          `json:"warnings"`
	}
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Status != "partial" || len(doc.Packages) != 1 || len(doc.Warnings) != 1 || !strings.Contains(doc.Warnings[0], "badnpm") {
		t.Fatalf("doc = %s", stdout)
	}
}

// A command whose package or project can only be in a manifest Guget cannot
// read exits 2 with the parse error, as list does, and not as if the
// workspace did not have it.
func TestCommandsFailOnTheManifestTheyCannotRead(t *testing.T) {
	broken := []struct{ manifest, text string }{
		{"package.json", `{"name": "x", dependencies: {"semver": "^6.0.0"}}`},
		{"Cargo.toml", "[package]\nname = \"x\n"},
		{"pom.xml", "<project><dependencies></project>"},
	}
	for _, tc := range broken {
		for _, args := range [][]string{
			{"update", "semver"}, {"remove", "semver"}, {"add", "zod"}, {"restore"},
			{"update", "semver", "--file", tc.manifest}, {"remove", "semver", "--file", tc.manifest},
			{"add", "zod", "--file", tc.manifest}, {"restore", "--file", tc.manifest}, {"restore", "--file", "."},
			{"update"}, {"update", "--dry-run"}, {"update", "--file", tc.manifest},
		} {
			t.Run(tc.manifest+" "+strings.Join(args, " "), func(t *testing.T) {
				isolateEcosystemHome(t)
				root := t.TempDir()
				path := filepath.Join(root, tc.manifest)
				writeTestFile(t, path, tc.text)
				code, stdout, stderr := runHermetic(t, append(args, "--project", root, "--format", "json")...)
				failure, _ := failureOf(t, stdout)
				if code != ExitWorkspace || !strings.HasPrefix(failure, "cannot read "+path+": ") || strings.Count(stderr, "cannot read") != 1 || !strings.Contains(stderr, failure) {
					t.Fatalf("code=%d error=%q stderr=%s", code, failure, stderr)
				}
			})
		}
	}
}

// failureOf is the error and the warnings of a JSON document.
func failureOf(t *testing.T, stdout string) (failure string, warnings []string) {
	t.Helper()
	var doc struct {
		Error    string   `json:"error"`
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatalf("%v\n%s", err, stdout)
	}
	return doc.Error, doc.Warnings
}

// Beside projects a command can work on, the manifest Guget cannot read is a
// warning. The command exits 7 only when it was asked about that manifest too,
// which may have the package. A package no other project has may be in it.
func TestCommandsWorkBesideAManifestTheyCannotRead(t *testing.T) {
	workspace := func(t *testing.T) string {
		isolateEcosystemHome(t)
		serveTwoVersions(t, "alpha", "zod")
		root := t.TempDir()
		writeTestFile(t, filepath.Join(root, "bad", "package.json"), `{"name": "bad", dependencies: {}}`)
		writeTestFile(t, filepath.Join(root, "good", "package.json"), `{"name": "good", "dependencies": {"alpha": "^1.0.0"}}`)
		return root
	}
	for _, tc := range []struct {
		args string
		code ExitCode
		says string // in the error
	}{
		{"update", ExitPartial, ""},
		{"update alpha", ExitPartial, ""},
		{"update alpha --dry-run", ExitPartial, ""},
		{"update alpha --file good/package.json", ExitSuccess, ""},
		{"update alpha --file good", ExitSuccess, ""},
		{"update --file good/package.json", ExitSuccess, ""},
		{"update --file good/package.json --restore", ExitSuccess, ""},
		{"remove alpha", ExitPartial, ""},
		{"remove alpha --file good/package.json", ExitSuccess, ""},
		{"add zod", ExitSuccess, ""},
		{"add zod --file good/package.json", ExitSuccess, ""},
		{"restore", ExitPartial, ""},
		{"restore --file good/package.json", ExitSuccess, ""},
		// A name npm cannot have is not in the package.json.
		{"remove com.example:kept", ExitSuccess, ""},
		// The folder named has the unreadable file too.
		{"remove alpha --file both", ExitPartial, ""},
		{"update --file both", ExitPartial, ""},
		{"restore --file both", ExitPartial, ""},
		{"update alpha --restore", ExitPartial, ""},
		{"update --restore", ExitPartial, ""},
		{"update semver", ExitWorkspace, "cannot read"},
		{"remove semver", ExitWorkspace, "cannot read"},
		{"remove semver --kind dependencies", ExitWorkspace, "cannot read"},
		{"remove alpha --kind devDependencies", ExitRefused, "it is in dependencies"},
		{"remove alpha --file bad", ExitWorkspace, "cannot read"},
		// A file Guget reads, or a name npm cannot have, is not in it.
		{"remove semver --file good/package.json", ExitRefused, "not declared in good/package.json"},
		{"remove com.example:semver", ExitRefused, "not declared by any project"},
		{"add com.example:semver", ExitRefused, "no maven project here takes"},
	} {
		t.Run(tc.args, func(t *testing.T) {
			root := workspace(t)
			if strings.Contains(tc.args, "com.example:kept") {
				writeTestFile(t, filepath.Join(root, "java", "pom.xml"), "<project><modelVersion>4.0.0</modelVersion><groupId>g</groupId><artifactId>app</artifactId><version>1</version><dependencies><dependency><groupId>com.example</groupId><artifactId>kept</artifactId><version>1.0</version></dependency></dependencies></project>")
			}
			if strings.Contains(tc.args, "--file both") {
				writeTestFile(t, filepath.Join(root, "both", "package.json"), `{"name": "both", "dependencies": {"alpha": "^1.0.0"}}`)
				writeTestFile(t, filepath.Join(root, "both", "Cargo.toml"), "[package\n")
				if err := os.RemoveAll(filepath.Join(root, "bad")); err != nil {
					t.Fatal(err)
				}
			}
			code, stdout, stderr := runHermetic(t, append(strings.Fields(tc.args), "--project", root, "--format", "json")...)
			failure, warnings := failureOf(t, stdout)
			if code != tc.code || !strings.Contains(failure, tc.says) || tc.says == "" && failure != "" {
				t.Fatalf("code=%d error=%q warnings=%q stderr=%s", code, failure, warnings, stderr)
			}
			if tc.says == "" && (len(unreadableWarnings(warnings)) != 1 || strings.Count(stderr, "cannot read") != 1) {
				t.Fatalf("warnings=%q stderr=%s", warnings, stderr)
			}
			if doc := decodePlan(t, stdout); strings.Contains(tc.args, "--restore") && doc.Restore != "succeeded" {
				t.Fatalf("restore %q: %s", doc.Restore, stderr)
			}
		})
	}

	// The manifest of the folder itself is where add writes.
	root := workspace(t)
	writeTestFile(t, filepath.Join(root, "package.json"), `{"name": "root", dependencies: {}}`)
	code, stdout, stderr := runHermetic(t, "add", "zod", "--project", root, "--format", "json")
	if failure, _ := failureOf(t, stdout); code != ExitWorkspace || !strings.Contains(failure, filepath.Join(root, "package.json")) {
		t.Fatalf("add beside a manifest it cannot read: code=%d stdout=%s stderr=%s", code, stdout, stderr)
	}
}

// A lockfile Guget cannot read does not hide what the manifest declares.
func TestUnreadableLockfileKeepsNotDeclared(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "package.json"), `{"name": "y", "dependencies": {"left-pad": "1.0.0"}}`)
	writeTestFile(t, filepath.Join(root, "package-lock.json"), `{bad`)
	code, _, stderr := runHermetic(t, "remove", "semver", "--project", root)
	if code != ExitRefused || !strings.Contains(stderr, "semver is not declared") {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
}

// A .NET project is changed beside a package.json Guget cannot read, which
// --ecosystem nuget does not look at.
func TestNuGetRemoveBesideAnUnreadableManifest(t *testing.T) {
	for _, tc := range []struct {
		args []string
		code ExitCode
	}{
		{nil, ExitPartial},
		{[]string{"--ecosystem", "nuget"}, ExitSuccess},
	} {
		root := t.TempDir()
		project := filepath.Join(root, "App", "App.csproj")
		writeTestFile(t, project, `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="Example" Version="1.0.0" /></ItemGroup></Project>`)
		writeTestFile(t, filepath.Join(root, "package.json"), `{"name": "x", dependencies: {}}`)
		code, _, stderr := runHermetic(t, append([]string{"remove", "Example", "--project", root}, tc.args...)...)
		if code != tc.code || strings.Contains(stderr, "cannot read") != (tc.code == ExitPartial) || strings.Contains(readFile(t, project), "Example") {
			t.Errorf("%v: code=%d stderr=%s", tc.args, code, stderr)
		}
	}
}

// Another project's lockfile is no concern of update --file either, and the
// project's own is.
func TestUpdateFileMindsItsOwnUnreadableLockfile(t *testing.T) {
	isolateEcosystemHome(t)
	serveTwoVersions(t, "alpha")
	root := t.TempDir()
	for _, name := range []string{"one", "two"} {
		writeTestFile(t, filepath.Join(root, name, "package.json"), `{"name": "`+name+`", "dependencies": {"alpha": "^1.0.0"}}`)
	}
	writeTestFile(t, filepath.Join(root, "two", "package-lock.json"), `{bad`)
	for file, want := range map[string]ExitCode{"one": ExitSuccess, "two": ExitPartial} {
		code, _, stderr := runHermetic(t, "update", "--file", file, "--dry-run", "--project", root)
		if code != want || !strings.Contains(stderr, "cannot read") {
			t.Errorf("--file %s: code=%d stderr=%s", file, code, stderr)
		}
	}
}

// graph and why exit as the other commands do about a manifest Guget cannot
// read: 2 with nothing else to read, and 7 beside others when it is in scope.
func TestGraphAndWhyMindTheManifestTheyCannotRead(t *testing.T) {
	for _, tc := range []struct {
		args string
		good bool // a project Guget reads is there too
		code ExitCode
	}{
		{"graph", false, ExitWorkspace},
		{"graph semver", false, ExitWorkspace},
		{"graph --file bad", false, ExitWorkspace},
		{"why semver", false, ExitWorkspace},
		{"graph", true, ExitPartial},
		{"graph --file good/package.json", true, ExitSuccess},
		{"graph --file bad", true, ExitWorkspace},
		{"why alpha", true, ExitPartial},
		{"why semver", true, ExitPartial},
		// A name npm cannot have is not in the package.json.
		{"why com.example:semver", true, ExitSuccess},
	} {
		t.Run(tc.args+map[bool]string{true: " beside another", false: " alone"}[tc.good], func(t *testing.T) {
			isolateEcosystemHome(t)
			root := t.TempDir()
			writeTestFile(t, filepath.Join(root, "bad", "package.json"), `{"name": "bad", dependencies: {}}`)
			if tc.good {
				writeTestFile(t, filepath.Join(root, "good", "package.json"), `{"name": "good", "dependencies": {"alpha": "^1.0.0"}}`)
				writeTestFile(t, filepath.Join(root, "good", "package-lock.json"), `{"name": "good", "lockfileVersion": 3, "packages": {"": {"name": "good", "dependencies": {"alpha": "^1.0.0"}}, "node_modules/alpha": {"version": "1.0.0"}}}`)
			}
			code, stdout, stderr := runHermetic(t, append(strings.Fields(tc.args), "--project", root, "--format", "json")...)
			failure, warnings := failureOf(t, stdout)
			if code != tc.code || strings.Contains(failure, "cannot read") != (tc.code == ExitWorkspace) || strings.Count(stderr, "cannot read") != 1 {
				t.Errorf("code=%d error=%q warnings=%q stderr=%s", code, failure, warnings, stderr)
			}
		})
	}
}
