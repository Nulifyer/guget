package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	"github.com/nulifyer/guget/internal/logging"
)

const minimalProject = `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`

func parseTestProjects(t *testing.T, paths ...string) []*msbuild.ParsedProject {
	t.Helper()
	var projects []*msbuild.ParsedProject
	for _, path := range paths {
		project, err := msbuild.ParseCsproj(path)
		if err != nil {
			t.Fatal(err)
		}
		projects = append(projects, project)
	}
	return projects
}

func sourceSummary(sources []nugetconfig.Source) []string {
	var summary []string
	for _, source := range sources {
		summary = append(summary, source.Name+"="+source.URL)
	}
	return summary
}

func TestResolveWorkspaceSourcesAppliesProjectRestoreSources(t *testing.T) {
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "nuget.config"), `<configuration><packageSources><clear/>
		<add key="company" value="https://company.test/index.json"/><add key="nuget.org" value="https://api.nuget.org/v3/index.json"/></packageSources>
		<packageSourceCredentials><company><add key="Username" value="ci"/><add key="ClearTextPassword" value="company-token"/></company></packageSourceCredentials></configuration>`)
	mustWriteFile(t, filepath.Join(root, "Directory.Build.props"), `<Project><PropertyGroup><RestoreSources>https://company.test/index.json</RestoreSources></PropertyGroup></Project>`)
	project := filepath.Join(root, "src", "App.csproj")
	mustWriteFile(t, project, `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup>
		<TargetFramework>net8.0</TargetFramework>
		<LocalFeed>../feed</LocalFeed>
		<RestoreSources>$(RestoreSources);$(LocalFeed)</RestoreSources>
		<RestoreAdditionalProjectSources>$(SdkDefinedFeedRoot)unresolved</RestoreAdditionalProjectSources>
	</PropertyGroup></Project>`)

	resolved, err := resolveWorkspaceSources(parseTestProjects(t, project))
	if err != nil {
		t.Fatal(err)
	}
	feed := filepath.Join(root, "feed")
	want := []nugetconfig.Source{
		{Name: "company", URL: "https://company.test/index.json", Username: "ci", Password: "company-token", ConfiguredIn: filepath.Join(root, "nuget.config")},
		{Name: feed, URL: feed},
	}
	if !reflect.DeepEqual(resolved.Sources, want) {
		t.Fatalf("sources = %+v, want %+v", resolved.Sources, want)
	}
}

func TestResolveWorkspaceSourcesExpandsEnvironmentCredentials(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GUGET_TEST_FEED_USER", "ci-user")
	t.Setenv("GUGET_TEST_FEED_TOKEN", "config-token-value")
	t.Setenv("NuGetPackageSourceCredentials_env", "Username=env-user;Password=env-token-value")
	mustWriteFile(t, filepath.Join(root, "nuget.config"), `<configuration><packageSources><clear/>
		<add key="config" value="https://config.test/index.json"/><add key="env" value="https://env.test/index.json"/></packageSources>
		<packageSourceCredentials><config><add key="Username" value="%GUGET_TEST_FEED_USER%"/><add key="ClearTextPassword" value="%GUGET_TEST_FEED_TOKEN%"/></config></packageSourceCredentials></configuration>`)
	project := filepath.Join(root, "App.csproj")
	mustWriteFile(t, project, minimalProject)

	resolved, err := resolveWorkspaceSources(parseTestProjects(t, project))
	if err != nil {
		t.Fatal(err)
	}
	want := []nugetconfig.Source{
		{Name: "config", URL: "https://config.test/index.json", Username: "ci-user", Password: "config-token-value", ConfiguredIn: filepath.Join(root, "nuget.config")},
		{Name: "env", URL: "https://env.test/index.json", Username: "env-user", Password: "env-token-value", ConfiguredIn: filepath.Join(root, "nuget.config")},
	}
	if !reflect.DeepEqual(resolved.Sources, want) {
		t.Fatalf("sources = %+v, want %+v", resolved.Sources, want)
	}
	if message := logging.RedactMessage("config-token-value env-token-value"); strings.Contains(message, "token-value") {
		t.Fatalf("resolved passwords must be redacted from logs, got %q", message)
	}
}

func TestResolveWorkspaceSourcesRejectsInvalidConfigurationSafely(t *testing.T) {
	for index, content := range []string{
		"",
		`<configuration><packageSources><clear/><add key="private" value="https://private.example/index.json"/>`,
		`<configuration/><configuration/>`,
		`<configuration/>credential-secret`,
		`<credential-secret/>`,
		`<configuration><packageSourceCredentials><private><add key="ClearTextPassword" value="credential-secret"/></private></packageSourceCredentials></configuration>`,
	} {
		t.Run(fmt.Sprint(index), func(t *testing.T) {
			root := t.TempDir()
			// NuGet.Config is the name reported on every file system.
			config := filepath.Join(root, "NuGet.Config")
			mustWriteFile(t, config, content)
			project := filepath.Join(root, "App.csproj")
			mustWriteFile(t, project, minimalProject)
			resolved, err := resolveWorkspaceSources(parseTestProjects(t, project))
			if err == nil {
				t.Fatal("invalid configuration accepted")
			}
			if !strings.Contains(err.Error(), config) || strings.Contains(err.Error(), "credential-secret") || strings.Contains(err.Error(), "private.example") {
				t.Fatalf("unsafe or unhelpful diagnostic: %v", err)
			}
			// The consumed revision lets the scanner retry a save in progress
			// instead of reporting it as a broken configuration.
			if resolved.InputRevisions[config] != sha256.Sum256([]byte(content)) {
				t.Fatal("consumed revision of the invalid configuration was not reported")
			}
		})
	}
}

func TestScanWorkspaceSourcesMalformedSaveThenRepair(t *testing.T) {
	root := t.TempDir()
	config := filepath.Join(root, "NuGet.Config")
	valid := `<configuration><packageSources><clear/><add key="local" value="./packages"/></packageSources></configuration>`
	mustWriteFile(t, config, valid)
	mustWriteFile(t, filepath.Join(root, "App.csproj"), minimalProject)
	first, err := scanWorkspace(root)
	if err != nil || len(first.Sources) != 1 || first.Sources[0].URL != filepath.Join(root, "packages") {
		t.Fatalf("initial scan: %+v, %v", first, err)
	}
	if digest, ok := revisionFor(first.InputRevisions, config); !ok || digest != sha256.Sum256([]byte(valid)) {
		t.Fatal("consumed configuration revision missing")
	}
	mustWriteFile(t, config, `<configuration><packageSources>`)
	if _, err := scanWorkspace(root); err == nil || !strings.Contains(err.Error(), "incomplete source configuration") {
		t.Fatalf("truncated save produced a usable workspace: %v", err)
	}
	mustWriteFile(t, config, valid)
	repaired, err := scanWorkspace(root)
	if err != nil || !reflect.DeepEqual(repaired.Sources, first.Sources) {
		t.Fatalf("repaired scan: %+v, %v", repaired, err)
	}
}

// revisionFor finds the consumed revision of the file at path. On a
// case-insensitive filesystem the key is the first configuration name NuGet
// probes, which can differ in case from the name the test wrote.
func revisionFor(revisions map[string][sha256.Size]byte, path string) ([sha256.Size]byte, bool) {
	want, err := os.Stat(path)
	if err != nil {
		return [sha256.Size]byte{}, false
	}
	for key, digest := range revisions {
		if info, err := os.Stat(key); err == nil && os.SameFile(info, want) {
			return digest, true
		}
	}
	return [sha256.Size]byte{}, false
}

func TestResolveWorkspaceSourcesHonorsExplicitlyEmptySources(t *testing.T) {
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), "\xef\xbb\xbf"+`<?xml version="1.0" encoding="utf-8"?><configuration><packageSources><clear/></packageSources></configuration><!-- saved by editor -->`)
	project := filepath.Join(root, "App.csproj")
	mustWriteFile(t, project, minimalProject)
	resolved, err := resolveWorkspaceSources(parseTestProjects(t, project))
	if err != nil || len(resolved.Sources) != 0 {
		t.Fatalf("explicitly cleared sources must stay empty: %+v, %v", resolved.Sources, err)
	}
}

func TestResolveWorkspaceSourcesReportsNonRegularConfigurationOnce(t *testing.T) {
	root := t.TempDir()
	upper := filepath.Join(root, "NuGet.Config")
	if err := os.Mkdir(upper, 0o755); err != nil {
		t.Fatal(err)
	}
	lower := filepath.Join(root, "nuget.config")
	upperInfo, _ := os.Stat(upper)
	if lowerInfo, err := os.Stat(lower); err != nil || !os.SameFile(upperInfo, lowerInfo) {
		if err := os.Symlink(upper, lower); err != nil {
			t.Skipf("configuration alias unavailable: %v", err)
		}
	}
	project := filepath.Join(root, "App.csproj")
	mustWriteFile(t, project, minimalProject)
	_, err := resolveWorkspaceSources(parseTestProjects(t, project))
	if err == nil || strings.Count(err.Error(), "not a regular file") != 1 {
		t.Fatalf("aliased non-regular configuration should be diagnosed once: %v", err)
	}
}
