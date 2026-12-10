package main

import (
	"encoding/json"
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
