package main

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// A package an MSBuild SDK package adds (MSTest.Sdk adds MSTest's) is in
// no file of the project, but restore records it. list shows it as a
// direct reference with the version restore resolved, read-only, with
// the reason.
func TestListShowsReferencesOnlyTheRestoreRecords(t *testing.T) {
	root := t.TempDir()
	project := writeCLIProject(t, root, "App", `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>`+
		`<ItemGroup><PackageReference Include="A" Version="1.0.0" /></ItemGroup></Project>`)
	writeAssetsFile(t, project, assetsTarget{framework: "net8.0",
		refs:      map[string]string{"A": "1.0.0", "Sdk.Added": "2.0.0"},
		libraries: map[string]map[string]string{"A/1.0.0": nil, "Sdk.Added/2.1.0": nil}})
	code, stdout, stderr := runHermetic(t, "list", "--project", root, "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	var document struct {
		Packages []struct {
			Package       string  `json:"package"`
			Requested     *string `json:"requestedExpression"`
			Resolved      *string `json:"resolvedVersion"`
			Framework     *string `json:"targetFramework"`
			Direct        bool    `json:"direct"`
			EditSupported bool    `json:"editSupported"`
			EditReason    *string `json:"editReason"`
		} `json:"packages"`
	}
	if err := json.Unmarshal([]byte(stdout), &document); err != nil {
		t.Fatalf("%v\n%s", err, stdout)
	}
	var got []string
	for _, row := range document.Packages {
		reason := ""
		if row.EditReason != nil {
			reason = *row.EditReason
		}
		got = append(got, strings.Join([]string{row.Package, *row.Framework, *row.Requested, *row.Resolved}, " "))
		if row.Package == "Sdk.Added" && (!row.Direct || row.EditSupported || !strings.Contains(reason, "MSBuild SDK")) {
			t.Errorf("Sdk.Added: direct %v editable %v reason %q", row.Direct, row.EditSupported, reason)
		}
	}
	if want := "A net8.0 1.0.0 1.0.0|Sdk.Added net8.0 2.0.0 2.1.0"; strings.Join(got, "|") != want {
		t.Fatalf("rows %q, want %q", strings.Join(got, "|"), want)
	}
}

// A version an MSBuild expression computes, which no evaluation of the files
// gives, is the one the last restore recorded: list and the TUI's row have
// an update target for it, and the row stays read-only. Before a restore
// there is none.
func TestAComputedVersionHasAnUpdateTargetOnceRestored(t *testing.T) {
	const expression = `$([System.String]::Concat('1.0', '.0'))`
	for _, tc := range []struct {
		restored []string // the version for each framework
		target   string
	}{{nil, ""}, {[]string{"1.0.0"}, "2.0.0"}, {[]string{"2.0.0"}, ""}, {[]string{"2.0.0", "1.0.0"}, "2.0.0"}} {
		body := `<ItemGroup><PackageReference Include="A" Version="` + expression + `"/></ItemGroup>`
		content := shapeProject(body)
		if len(tc.restored) == 2 {
			content = fmt.Sprintf(twoFrameworks, body)
		}
		root := linkedCLIRoot(t, map[string]string{"app.csproj": content}, []goldenFeedPackage{nugetPackage("A", "1.0.0", "2.0.0")})
		project := filepath.Join(root, "app.csproj")
		var targets []assetsTarget
		for i, version := range tc.restored {
			targets = append(targets, assetsTarget{framework: []string{"net8.0", "net10.0"}[i], refs: map[string]string{"A": version}, libraries: map[string]map[string]string{"A/" + version: nil}})
		}
		if len(targets) > 0 {
			writeAssetsFile(t, project, targets...)
		}
		code, stdout, stderr := runHermetic(t, "list", "--metadata", "--project", root, "--format", "json")
		rows := decodeList(t, stdout).Packages
		if code != ExitSuccess && len(targets) > 0 || len(rows) == 0 {
			t.Fatalf("exit %d:\n%s", code, stderr)
		}
		for i, row := range rows {
			want := tc.target
			if deref(row.ResolvedVersion) == want {
				want = "" // this framework is there
			}
			if deref(row.UpdateTarget) != want || row.EditSupported || deref(row.RequestedExpression) != expression {
				t.Errorf("restored at %q: row %d at %s has target %q, editable %v, requested %q; want %q", tc.restored, i, deref(row.ResolvedVersion), deref(row.UpdateTarget), row.EditSupported, deref(row.RequestedExpression), want)
			}
		}
		if len(tc.restored) == 2 {
			_, stdout, _ := runHermetic(t, "list", "--outdated", "--project", root, "--format", "json")
			if rows := decodeList(t, stdout).Packages; len(rows) != 1 || deref(rows[0].ResolvedVersion) != "1.0.0" {
				t.Errorf("list --outdated has %d rows, want only the framework at 1.0.0", len(rows))
			}
		}
		m := newGoldenApp(t, root, 160, 40).m
		m.selectPackageByName("A")
		if row := m.packages.rows[m.packages.cursor].eco; row.Update != tc.target || row.Dep.Edit.Supported {
			t.Errorf("restored at %q, the TUI's row offers %q (editable %v), want %q", tc.restored, row.Update, row.Dep.Edit.Supported, tc.target)
		}
		before := readFile(t, project)
		if code, _, stderr := runHermetic(t, "update", "A", "--project", root); code != ExitRefused || !strings.Contains(stderr, "is computed") || readFile(t, project) != before {
			t.Errorf("update A exits %d:\n%s", code, stderr)
		}
	}
}
