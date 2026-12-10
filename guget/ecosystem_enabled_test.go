package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
)

func TestParseEcosystems(t *testing.T) {
	for in, want := range map[string]string{
		"all":                                  "all",
		"ALL":                                  "all",
		"nuget":                                "nuget",
		"npm, NuGet":                           "nuget,npm",
		"cargo go cargo":                       "go,cargo",
		"nuget,npm,libman,go,cargo,pypi,maven": "all",
		"npm,all":                              "all",
	} {
		if got, err := parseEcosystems(in); err != nil || got != want {
			t.Errorf("parseEcosystems(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", " , ", "rubygems", "nuget,php"} {
		if _, err := parseEcosystems(in); err == nil {
			t.Errorf("parseEcosystems(%q) accepted", in)
		}
	}
}

// withEcosystems turns ecosystems on for one test.
func withEcosystems(t *testing.T, value string) {
	t.Helper()
	setEnabledEcosystems(value)
	t.Cleanup(func() { setEnabledEcosystems(allEcosystems) })
}

func TestEcosystemsSettingGatesTheWalkAndAdapters(t *testing.T) {
	withEcosystems(t, "nuget")
	if isEcosystemFile("package.json") || isEcosystemFile("Cargo.toml") {
		t.Error("a NuGet-only guget collects other manifests")
	}
	if got := newEcosystemAdapters(); len(got) != 0 {
		t.Errorf("adapters = %d, want none", len(got))
	}
	if names := ecosystemManifests(); len(names) != 1 || names["nuget"] == nil {
		t.Errorf("manifests = %v", names)
	}

	withEcosystems(t, "npm,cargo")
	var ids []ecosystem.ID
	for _, a := range newEcosystemAdapters() {
		ids = append(ids, a.ID())
	}
	if !slices.Equal(ids, []ecosystem.ID{ecosystem.NPM, ecosystem.Cargo}) {
		t.Errorf("adapters = %v", ids)
	}
	if !isEcosystemFile("package.json") || isEcosystemFile("go.mod") {
		t.Error("walk ignores the setting")
	}
	if _, ok := ecosystemManifests()["nuget"]; ok {
		t.Error("detect lists NuGet manifests while NuGet is off")
	}
}

func TestDetectHonoursTheEcosystemsSetting(t *testing.T) {
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "web", "package.json"), `{"name":"web","dependencies":{"left-pad":"^1.0.0"}}`)
	mustWriteFile(t, filepath.Join(root, "api", "api.csproj"), `<Project Sdk="Microsoft.NET.Sdk"><ItemGroup><PackageReference Include="A" Version="1.0.0" /></ItemGroup></Project>`)
	config := filepath.Join(t.TempDir(), "config.toml")
	mustWriteFile(t, config, "ecosystems = \"npm\"\n")
	t.Setenv("GUGET_CONFIG", config)
	t.Cleanup(func() { setEnabledEcosystems(allEcosystems) })

	var out bytes.Buffer
	r := &cliRuntime{stdin: bytes.NewReader(nil), stdout: &out, stderr: &bytes.Buffer{}}
	if code := r.dispatch(context.Background(), []string{"detect", "--project", root, "--format", "json"}); code != ExitSuccess {
		t.Fatalf("detect exit %d: %s", code, out.String())
	}
	var doc struct {
		Ecosystems []struct {
			Ecosystem string `json:"ecosystem"`
		} `json:"ecosystems"`
		ManifestPatterns []string `json:"manifestPatterns"`
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Ecosystems) != 1 || doc.Ecosystems[0].Ecosystem != "npm" {
		t.Errorf("ecosystems = %+v", doc.Ecosystems)
	}
	if slices.Contains(doc.ManifestPatterns, "*.csproj") {
		t.Errorf("manifest patterns %v name NuGet's", doc.ManifestPatterns)
	}
}

func TestNuGetOffRefusesNuGetCommands(t *testing.T) {
	withEcosystems(t, "npm")
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "api.csproj"), `<Project Sdk="Microsoft.NET.Sdk" />`)
	tree, err := walkWorkspace(root, workspaceScanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = scanWorkspaceOnce(root, tree, func(string) (*msbuild.ParsedProject, error) {
		t.Fatal("parsed a .NET project with NuGet off")
		return nil, nil
	}, nil, nil, workspaceScanOptions{})
	if err == nil || err.Error() != nugetDisabledMessage() {
		t.Errorf("err = %v", err)
	}
	// The TUI opens the workspace for the ecosystems that are on.
	mustWriteFile(t, filepath.Join(root, "package.json"), `{"name":"x"}`)
	tree, _ = walkWorkspace(root, workspaceScanOptions{AllowEcosystemOnly: true})
	snapshot, _, err := scanWorkspaceOnce(root, tree, nil, nil, nil, workspaceScanOptions{AllowEcosystemOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.ParsedProjects) != 0 || len(snapshot.UnreadProjectFiles) != 1 {
		t.Errorf("parsed %d, unread %v", len(snapshot.ParsedProjects), snapshot.UnreadProjectFiles)
	}
}

func TestStableUpdateTargetMovesUPastTheRange(t *testing.T) {
	dep := ecosystem.Dependency{Name: "react", Spec: "^18.2.0", EffectiveSpec: "^18.2.0", Resolved: "18.2.0", Source: "r", Edit: ecosystem.EditSupport{Supported: true}}
	for _, tc := range []struct {
		policy         UpdateTarget
		update, stable string
	}{
		{UpdateTargetCompatibleStable, "18.3.1", "19.0.0"},
		{UpdateTargetCompatible, "18.3.1", "19.0.0"},
		{UpdateTargetStable, "19.0.0", ""},
	} {
		p := &ecoProject{adapter: versioningAdapter{v: npm.Versioning{}}, updateTarget: tc.policy,
			project:     ecosystem.Project{Ecosystem: ecosystem.NPM, Manifest: "package.json", Dependencies: []ecosystem.Dependency{dep}},
			assessments: []ecosystem.Assessment{{Versions: npmVersions("19.0.0", "18.3.1", "18.2.0")}}}
		e := newEcoPackageRow(p, 0).eco
		if e.Update != tc.update || e.Stable != tc.stable {
			t.Errorf("%s: update %q stable %q; want %q %q", tc.policy, e.Update, e.Stable, tc.update, tc.stable)
		}
		if got := e.UpdateTo(false); got != tc.update {
			t.Errorf("%s: u writes %q", tc.policy, got)
		}
		if got := e.UpdateTo(true); got != "19.0.0" {
			t.Errorf("%s: a writes %q", tc.policy, got)
		}
	}
}
