package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
)

// testdata/nuget-cli-golden/msbuild holds MSBuild's own evaluation of the
// golden fixture's recorded projects (dotnet msbuild -getItem and
// -getProperty), with the workspace root written as <root> and the SDK's
// NuGet.targets as <sdk>/NuGet.targets. guget never runs it: this test
// holds static evaluation to the recording, and
// TestGoldenMSBuildRecordingsMatchDotnet (integration build) holds the
// recording to the installed SDK.

// recordedMSBuild is one recorded evaluation.
type recordedMSBuild struct {
	Properties map[string]string           `json:"Properties"`
	Items      map[string][]recordedMSItem `json:"Items"`
}

type recordedMSItem struct {
	Identity                string `json:"Identity"`
	Version                 string `json:"Version,omitempty"`
	VersionOverride         string `json:"VersionOverride,omitempty"`
	PrivateAssets           string `json:"PrivateAssets,omitempty"`
	DefiningProjectFullPath string `json:"DefiningProjectFullPath"`
	IsImplicitlyDefined     string `json:"IsImplicitlyDefined,omitempty"`
}

// Every package static evaluation reads in the golden fixture is the one
// MSBuild evaluates: the same packages, versions, and files that declare
// the reference and set the version, and the same downloads.
func TestGoldenFixtureMatchesRecordedMSBuild(t *testing.T) {
	isolateGitIgnores(t)
	root := filepath.Join(t.TempDir(), "golden-nuget")
	writeGoldenNuGetWorkspace(t, root, "http://127.0.0.1:9/v3/index.json")
	for _, rel := range goldenSortedKeys(recordedProjects) {
		name := recordedProjects[rel]
		t.Run(name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("testdata", "nuget-cli-golden", "msbuild", name+".json"))
			if err != nil {
				t.Fatal(err)
			}
			var recorded recordedMSBuild
			if err := json.Unmarshal(data, &recorded); err != nil {
				t.Fatal(err)
			}
			project, err := msbuild.ParseCsproj(filepath.Join(root, filepath.FromSlash(rel)))
			if err != nil {
				t.Fatal(err)
			}
			path := func(p string) string {
				if p == "" {
					return ""
				}
				return filepath.ToSlash(replaceRoot(p, root))
			}
			if got, want := project.TargetFrameworks.Len(), 1; got != want {
				t.Fatalf("frameworks %v; the recordings hold one evaluation per project", project.TargetFrameworks)
			}
			if fw := recorded.Properties["TargetFramework"]; !strings.EqualFold(project.Uses[0].Framework, fw) && project.Uses[0].Framework != "" {
				t.Errorf("framework %q, MSBuild %q", project.Uses[0].Framework, fw)
			}

			central := strings.EqualFold(recorded.Properties["ManagePackageVersionsCentrally"], "true")
			versions := map[string]recordedMSItem{}
			for _, item := range recorded.Items["PackageVersion"] {
				versions[strings.ToLower(item.Identity)] = item
			}
			globals := map[string]recordedMSItem{}
			for _, item := range recorded.Items["GlobalPackageReference"] {
				globals[strings.ToLower(item.Identity)] = item
			}
			// MSBuild's row: id version reference-owner version-owner.
			var want []string
			for _, item := range recorded.Items["PackageReference"] {
				if strings.EqualFold(item.IsImplicitlyDefined, "true") {
					continue
				}
				key := strings.ToLower(item.Identity)
				version, owner, referenceOwner := item.Version, item.DefiningProjectFullPath, item.DefiningProjectFullPath
				if global, ok := globals[key]; ok {
					// NuGet.targets turns a GlobalPackageReference into a
					// PackageReference and a PackageVersion.
					version, owner, referenceOwner = global.Version, global.DefiningProjectFullPath, global.DefiningProjectFullPath
				} else if item.VersionOverride != "" {
					version = item.VersionOverride
				} else if central {
					version, owner = versions[key].Version, versions[key].DefiningProjectFullPath
				}
				want = append(want, strings.Join([]string{item.Identity, version, referenceOwner, owner}, " "))
			}
			var got []string
			for _, use := range project.Uses {
				if use.Implicit {
					continue
				}
				got = append(got, strings.Join([]string{use.ID, use.Version, path(use.ReferenceOwner), path(use.VersionOwner)}, " "))
			}
			slices.Sort(want)
			slices.Sort(got)
			if strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Errorf("packages:\n%s\nMSBuild:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}

			want, got = nil, nil
			for _, item := range recorded.Items["PackageDownload"] {
				want = append(want, strings.Join([]string{item.Identity, item.Version, item.DefiningProjectFullPath}, " "))
			}
			for _, download := range project.Downloads {
				got = append(got, strings.Join([]string{download.Name, download.Requested, path(download.Owner)}, " "))
			}
			slices.Sort(want)
			slices.Sort(got)
			if strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Errorf("downloads:\n%s\nMSBuild:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}
