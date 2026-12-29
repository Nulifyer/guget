package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/model"
)

// resetEcosystemsAfter undoes the ecosystems setting a dispatch applied
// from the environment, for the tests that run after.
func resetEcosystemsAfter(t *testing.T) {
	t.Cleanup(func() { setEnabledEcosystems(allEcosystems) })
}

func TestEcosystemFlagAcceptsCommaListsAndRepeats(t *testing.T) {
	spec := lookupCLIVerb("list")
	args, err := parseVerbArgs(spec, []string{"--ecosystem", "npm,Go", "--ecosystem=cargo"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(args.values["ecosystem"], " "); got != "npm go cargo" {
		t.Errorf("ecosystems = %q", got)
	}
	if _, err := parseVerbArgs(spec, []string{"--ecosystem", "npm,rubygems"}); err == nil || !strings.Contains(err.Error(), `"rubygems"`) {
		t.Errorf("unknown ecosystem: err = %v", err)
	}
	// Other flags keep their case.
	args, err = parseVerbArgs(lookupCLIVerb("update"), []string{"Pkg", "--file", "Src/App.csproj", "--version", "1.0.0-Beta"})
	if err != nil || args.values["file"][0] != "Src/App.csproj" || args.values["version"][0] != "1.0.0-Beta" {
		t.Errorf("args = %+v, %v", args, err)
	}
}

// mixedWorkspace has a .NET project and a package.json that both declare
// a package named shared, and an npm-only package left-pad.
func mixedWorkspace(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "Api", "Api.csproj"), `<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>
  <ItemGroup><PackageReference Include="shared" Version="1.0.0" /></ItemGroup>
</Project>`)
	mustWriteFile(t, filepath.Join(root, "web", "package.json"), `{
  "name": "web",
  "dependencies": {
    "left-pad": "^1.0.0",
    "shared": "~1.0.0"
  }
}
`)
	mustWriteFile(t, filepath.Join(root, "web", "package-lock.json"), `{
  "name": "web",
  "lockfileVersion": 3,
  "requires": true,
  "packages": {
    "": {"name": "web", "dependencies": {"left-pad": "^1.0.0", "shared": "~1.0.0"}},
    "node_modules/left-pad": {"version": "1.0.0"},
    "node_modules/shared": {"version": "1.0.0"}
  }
}
`)
	return root
}

func TestUpdateChoosesTheEcosystemThatDeclaresThePackage(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	npmRegistryWith(t, peerDocs{"shared": {{"1.0.0", ""}, {"1.2.0", ""}}, "left-pad": {{"1.0.0", ""}, {"2.0.0", ""}}})
	root := mixedWorkspace(t)
	manifest := filepath.Join(root, "web", "package.json")

	code, _, stderr := runHermetic(t, "update", "shared", "--project", root, "--all", "--version", "1.2.0", "--dry-run")
	if code != ExitRefused || !strings.Contains(stderr, "more than one ecosystem here (nuget, npm)") || !strings.Contains(stderr, "--ecosystem") {
		t.Fatalf("ambiguous update: code %d: %s", code, stderr)
	}

	// shared's "~1.0.0" is a hold, which --all keeps without
	// --include-pinned.
	code, stdout, stderr := runHermetic(t, "update", "shared", "--project", root, "--all", "--ecosystem", "npm", "--version", "1.2.0", "--include-pinned", "--dry-run", "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("npm dry run: code %d: %s", code, stderr)
	}
	var plan planDocument
	if err := json.Unmarshal([]byte(stdout), &plan); err != nil {
		t.Fatal(err)
	}
	// The edit changes package.json only; package-lock.json is behind
	// until a restore.
	if len(plan.Changes) != 1 || plan.Changes[0].Path != manifest || plan.Changes[0].Version != "1.2.0" || plan.Changes[0].Package != "shared" {
		t.Fatalf("changes = %+v", plan.Changes)
	}
	if len(plan.LockfilesBehind) != 1 || !plan.LockfilesBehind[0].Edited || plan.LockfilesBehind[0].Lockfile != filepath.Join(root, "web", "package-lock.json") {
		t.Fatalf("lockfilesBehind = %+v", plan.LockfilesBehind)
	}

	// left-pad is npm's alone, so no --ecosystem is needed; --file takes
	// the manifest, and the range keeps its style. (A version past the
	// range: one inside it may be npm update's own move, which asks the
	// registry.)
	code, _, stderr = runHermetic(t, "update", "left-pad", "--project", root, "--file", "web/package.json", "--version", "2.0.0")
	if code != ExitSuccess {
		t.Fatalf("apply: code %d: %s", code, stderr)
	}
	data, _ := os.ReadFile(manifest)
	if !strings.Contains(string(data), `"left-pad": "^2.0.0"`) {
		t.Errorf("package.json:\n%s", data)
	}
	if !strings.Contains(stderr, "--restore") {
		t.Errorf("no lockfile hint: %s", stderr)
	}

	// A version in another ecosystem's syntax is checked by that ecosystem.
	code, _, stderr = runHermetic(t, "update", "left-pad", "--project", root, "--all", "--version", "not.a.version", "--dry-run")
	if code != ExitUsage || !strings.Contains(stderr, "not a npm version") {
		t.Errorf("bad version: code %d: %s", code, stderr)
	}
}

func TestNuGetOffRefusesNuGetOnlyVerbsNamingTheSetting(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GUGET_ECOSYSTEMS", "npm")
	resetEcosystemsAfter(t)
	root := mixedWorkspace(t)
	for _, args := range [][]string{
		{"sources", "--ecosystem", "nuget"},
		{"search", "json", "--ecosystem", "nuget"},
		{"add", "x", "--file", "Api/Api.csproj", "--version", "1.0.0"},
		{"remove", "shared", "--all", "--ecosystem", "nuget"},
		{"list", "--ecosystem", "nuget"},
	} {
		code, _, stderr := runHermetic(t, append(args, "--project", root)...)
		if code != ExitRefused || !strings.Contains(stderr, "NuGet is turned off by GUGET_ECOSYSTEMS=npm; unset it or add nuget to it") {
			t.Errorf("%v: code %d: %s", args, code, stderr)
		}
	}
	// list covers the ecosystems that are on.
	code, stdout, stderr := runHermetic(t, "list", "--project", root, "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("list: code %d: %s", code, stderr)
	}
	var doc listDocument
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Packages) != 2 || doc.Packages[0].Ecosystem != "npm" {
		t.Errorf("rows = %+v", doc.Packages)
	}
}

func TestInvalidEcosystemsSettingWarnsInWorkspaceCommands(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GUGET_ECOSYSTEMS", "nuget,rubygems")
	resetEcosystemsAfter(t)
	root := mixedWorkspace(t)
	code, stdout, stderr := runHermetic(t, "detect", "--project", root, "--format", "json")
	if code != ExitSuccess || !strings.Contains(stderr, "GUGET_ECOSYSTEMS") {
		t.Fatalf("code %d: %s", code, stderr)
	}
	var doc detectDocument
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Warnings) == 0 || !strings.Contains(doc.Warnings[0], "GUGET_ECOSYSTEMS") {
		t.Errorf("warnings = %q", doc.Warnings)
	}
}

func TestRestoreUpdatesLockfilesBesideDotnetRestore(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	root := mixedWorkspace(t)
	var ran []string
	fail := false
	runtime := func() *cliRuntime {
		return &cliRuntime{
			runCommand: func(_ context.Context, name string, args []string, _ io.Reader, _, _ io.Writer) error {
				ran = append(ran, name+" "+strings.Join(args, " "))
				return nil
			},
			refresh: func(_ context.Context, step lockfileRefresh, _ io.Writer) error {
				ran = append(ran, step.String())
				if fail {
					return errors.New("npm exited 1")
				}
				return nil
			},
		}
	}
	code, stdout, stderr := runCLIWith(t, runtime(), "restore", "--project", root, "--all", "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("code %d: %s", code, stderr)
	}
	var doc restoreDocument
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Projects) != 2 || doc.Projects[0].Ecosystem != "nuget" || doc.Projects[1].Ecosystem != "npm" ||
		doc.Projects[1].Command != "npm install --no-audit --no-fund" || doc.Projects[1].Project != "web" ||
		doc.Projects[1].Lockfile == nil || filepath.Base(*doc.Projects[1].Lockfile) != "package-lock.json" {
		t.Fatalf("rows = %+v", doc.Projects)
	}
	if len(ran) != 2 || !strings.HasPrefix(ran[0], "dotnet restore") {
		t.Errorf("ran = %q", ran)
	}

	// --file names one manifest; --ecosystem npm leaves .NET alone; a
	// failed lockfile update exits 6 like a failed restore.
	ran, fail = nil, true
	code, stdout, _ = runCLIWith(t, runtime(), "restore", "--project", root, "--file", "web/package.json", "--format", "json")
	if code != ExitRestore || len(ran) != 1 || !strings.Contains(stdout, `"status": "failed"`) {
		t.Errorf("failed refresh: code %d, ran %q\n%s", code, ran, stdout)
	}
	ran, fail = nil, false
	code, _, stderr = runCLIWith(t, runtime(), "restore", "--project", root, "--all", "--ecosystem", "npm")
	if code != ExitSuccess || len(ran) != 1 || strings.HasPrefix(ran[0], "dotnet") {
		t.Errorf("--ecosystem npm: code %d, ran %q: %s", code, ran, stderr)
	}
	// A manifest with no lockfile yet restores too: npm install creates
	// the lockfile, which the row does not name.
	os.Remove(filepath.Join(root, "web", "package-lock.json"))
	ran = nil
	code, stdout, stderr = runCLIWith(t, runtime(), "restore", "--project", root, "--file", "web/package.json", "--format", "json")
	doc = restoreDocument{}
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatal(err)
	}
	if code != ExitSuccess || len(ran) != 1 || ran[0] != "npm install --no-audit --no-fund" || len(doc.Projects) != 1 || doc.Projects[0].Lockfile != nil {
		t.Errorf("no lockfile: code %d, ran %q, rows %+v: %s", code, ran, doc.Projects, stderr)
	}
}

func TestEcoListRowFollowsTheTUIVersions(t *testing.T) {
	dep := ecosystem.Dependency{Name: "react", Kind: "dependencies", Spec: "^18.2.0", EffectiveSpec: "^18.2.0", Resolved: "18.2.0",
		VersionOwner: "/w/package.json", Source: "https://registry.npmjs.org/", Edit: ecosystem.EditSupport{Supported: true}}
	vendored := ecosystem.Dependency{Name: "jquery-ui", Kind: "vendored", Role: ecosystem.RoleVendored, Resolved: "1.0.0", VersionOwner: "/w/wwwroot/lib/jquery-ui", Source: "https://registry.npmjs.org/"}
	for _, tc := range []struct {
		policy UpdateTarget
		update string
	}{
		{UpdateTargetCompatibleStable, "18.3.1"},
		{UpdateTargetStable, "19.0.0"},
	} {
		p := &ecoProject{adapter: versioningAdapter{v: npm.Versioning{}}, updateTarget: tc.policy,
			project: ecosystem.Project{Ecosystem: ecosystem.NPM, Name: "web", Manifest: "/w/package.json", Dependencies: []ecosystem.Dependency{dep, vendored}},
			assessments: []ecosystem.Assessment{
				{Versions: npmVersions("19.0.0", "18.3.1", "18.2.0"), Deprecated: "use 19", AdvisoryErr: "osv.dev: 503"},
				{Err: "no npm package jquery-ui"},
			}}
		row := ecoListRow(p, 0, true)
		if row.UpdateTarget == nil || *row.UpdateTarget != tc.update {
			t.Errorf("%s: updateTarget = %v", tc.policy, row.UpdateTarget)
		}
		if row.Project != "web" || row.Ecosystem != "npm" || *row.Kind != "dependencies" || row.Role != nil || *row.LatestStable != "19.0.0" {
			t.Errorf("row = %+v", row)
		}
		if row.Deprecated == nil || !*row.Deprecated || row.DeprecationReasons[0] != "use 19" {
			t.Errorf("deprecation = %v %v", row.Deprecated, row.DeprecationReasons)
		}
		if row.Vulnerable != nil || row.AdvisoryError == nil {
			t.Errorf("advisories unchecked: vulnerable %v, advisoryError %v", row.Vulnerable, row.AdvisoryError)
		}
		// A vendored folder that names no npm package is unchecked, not a
		// failure.
		if v := ecoListRow(p, 1, true); v.MetadataError != nil || v.UpdateTarget != nil {
			t.Errorf("vendored row = %+v", v)
		}
		warnings, partial := ecoAssessmentProblems([]*ecoProject{p}, []cliPackageRow{row, ecoListRow(p, 1, true)})
		if !partial || len(warnings) != 2 || !strings.Contains(warnings[0], "vulnerabilities not checked: osv.dev: 503 (react)") || !strings.Contains(warnings[1], "1 vendored client library not checked") {
			t.Errorf("warnings = %q, partial %v", warnings, partial)
		}
	}
}

// A declaration with nothing newer is reported unchanged, as NuGet's update
// reports one, rather than leaving an empty plan.
func TestPlanEcoUpdateRecordsUnchangedDeclarations(t *testing.T) {
	dep := ecosystem.Dependency{Name: "react", Kind: "dependencies", Spec: "^18.3.1", EffectiveSpec: "^18.3.1", Resolved: "18.3.1",
		VersionOwner: "/w/package.json", Source: "https://registry.npmjs.org/", Edit: ecosystem.EditSupport{Supported: true}}
	p := &ecoProject{adapter: versioningAdapter{v: npm.Versioning{}}, updateTarget: UpdateTargetCompatibleStable,
		project:     ecosystem.Project{Ecosystem: ecosystem.NPM, Name: "web", Manifest: "/w/package.json", Dependencies: []ecosystem.Dependency{dep}},
		assessments: []ecosystem.Assessment{{Versions: npmVersions("18.3.1", "18.2.0")}}}
	up := settleEcoPackage([]*ecoProject{p}, []ecoRef{{p, 0}}, model.SettleRequest{Needs: model.AddNeeded})
	if err := up.makeChanges(context.Background(), &filePlan{}); err != nil {
		t.Fatal(err)
	}
	if len(up.changes) != 0 || up.skipped != 1 || len(up.unchanged) != 1 || up.unchangedVersions[0] != "18.3.1" {
		t.Errorf("plan = %d changes, %d skipped, unchanged %v", len(up.changes), up.skipped, up.unchangedVersions)
	}
}

// Tables show paths under the workspace relative to it; TSV keeps them
// absolute for scripts.
func TestTablesShowWorkspaceRelativePaths(t *testing.T) {
	base := filepath.Join(t.TempDir(), "ws")
	outside := filepath.Join(filepath.Dir(base), "elsewhere", "Directory.Packages.props")
	rows := []nuget.PlanRow{
		{Operation: "update version", Package: "a", Version: "1.0.0", Path: filepath.Join(base, "web", "package.json")},
		{Operation: "update version", Package: "b", Version: "2.0.0", Path: outside},
	}
	result := cliResult{Document: &planDocument{}, Items: rows, Columns: planColumns, Base: base}
	table, err := renderCLIResult(cliFormat{kind: formatTable}, false, result)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(table), filepath.Join("web", "package.json")) || strings.Contains(string(table), base) || !strings.Contains(string(table), outside) {
		t.Errorf("table:\n%s", table)
	}
	tsv, err := renderCLIResult(cliFormat{kind: formatTSV}, false, result)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(tsv), filepath.Join(base, "web", "package.json")) {
		t.Errorf("tsv:\n%s", tsv)
	}
}

// ecoListRow is dependency i of p as list and show report it.
func ecoListRow(p *ecoProject, i int, assessed bool) cliPackageRow {
	r := model.NewRow([]model.Ref{{Project: p.modelProject(), Dep: i}}, "")
	return ecoListRowOf(&r, r.Refs[0], ecoProjectName(p), assessed).row
}

// guget restore, and guget install, which is the same command, run each
// ecosystem's own install: the JSON command field says which. update
// --restore runs the same restore after its edit.
func TestRestoreRunsEachEcosystemsInstall(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	root := mixedWorkspace(t)
	mustWriteFile(t, filepath.Join(root, "crate", "Cargo.toml"), "[package]\nname = \"crate\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\nserde = \"1.0\"\n")
	mustWriteFile(t, filepath.Join(root, "crate", "Cargo.lock"), "version = 4\n\n[[package]]\nname = \"serde\"\nversion = \"1.0.190\"\nsource = \"registry+https://github.com/rust-lang/crates.io-index\"\n")
	mustWriteFile(t, filepath.Join(root, "svc", "pyproject.toml"), "[project]\nname = \"svc\"\nversion = \"0.1.0\"\ndependencies = []\n\n[tool.uv]\npackage = false\n")
	mustWriteFile(t, filepath.Join(root, "svc", "uv.lock"), "version = 1\n")
	var ran []string
	runtime := func() *cliRuntime {
		return &cliRuntime{
			runCommand: func(context.Context, string, []string, io.Reader, io.Writer, io.Writer) error { return nil },
			refresh: func(_ context.Context, step lockfileRefresh, _ io.Writer) error {
				ran = append(ran, step.String())
				return nil
			},
		}
	}
	want := map[string]string{
		"npm":   "npm install --no-audit --no-fund",
		"cargo": "cargo update --workspace && cargo fetch",
		"pypi":  "uv sync",
	}
	for _, verb := range []string{"restore", "install"} {
		ran = nil
		code, stdout, stderr := runCLIWith(t, runtime(), verb, "--project", root, "--all", "--ecosystem", "npm,cargo,pypi", "--format", "json")
		if code != ExitSuccess {
			t.Fatalf("%s: code %d: %s", verb, code, stderr)
		}
		var doc restoreDocument
		if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, row := range doc.Projects {
			got[row.Ecosystem] = row.Command
			if row.Lockfile == nil {
				t.Errorf("%s: %s names no lockfile", verb, row.Project)
			}
		}
		if fmt.Sprint(got) != fmt.Sprint(want) || len(ran) != 3 {
			t.Errorf("%s ran %q; rows %v, want %v", verb, ran, got, want)
		}
	}

	// A version past the range is a manifest edit.
	npmRegistryWith(t, peerDocs{"left-pad": {{"1.0.0", ""}, {"2.0.0", ""}}})
	ran = nil
	code, stdout, stderr := runCLIWith(t, runtime(), "update", "left-pad", "--project", root, "--file", "web/package.json", "--version", "2.0.0", "--restore", "--format", "json")
	if code != ExitSuccess || decodePlan(t, stdout).Restore != "succeeded" || strings.Join(ran, "\n") != "npm install --no-audit --no-fund" {
		t.Errorf("update --restore: code %d, ran %q: %s", code, ran, stderr)
	}
}
