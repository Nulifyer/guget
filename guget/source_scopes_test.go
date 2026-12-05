package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
)

const contosoProject = `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="Contoso.Lib" Version="1.0.0" /></ItemGroup></Project>`

// scopedWorkspace is two projects with their own NuGet configuration. The
// private feed has Contoso.Lib 1.0.0 and 1.1.0, the public feed 99.0.0 (and
// 1.1.0 when publicHasShared). secure/ uses private (with mapping: private
// and public, mapping Contoso.* to private); other/ uses only public. Secure
// references Contoso.Lib 1.0.0, and Other does when otherReferences.
func scopedWorkspace(t *testing.T, mapping, otherReferences, publicHasShared bool) (root, secure, other string, feeds *testFeeds) {
	t.Helper()
	isolateNuGetUser(t)
	feeds = newTestFeeds(t)
	feeds.add("private", "Contoso.Lib", testLeaf{Version: "1.0.0"}, testLeaf{Version: "1.1.0"})
	feeds.add("public", "Contoso.Lib", testLeaf{Version: "99.0.0"})
	if publicHasShared {
		feeds.add("public", "Contoso.Lib", testLeaf{Version: "1.1.0"})
	}
	feeds.add("public", "Shared.Lib", testLeaf{Version: "1.0.0"}, testLeaf{Version: "2.0.0"})
	root = t.TempDir()
	if mapping {
		mustWriteFile(t, filepath.Join(root, "secure", "nuget.config"), feeds.config([]string{"private", "public"}, map[string][]string{"private": {"Contoso.*"}, "public": {"*"}}))
	} else {
		mustWriteFile(t, filepath.Join(root, "secure", "nuget.config"), feeds.config([]string{"private"}, nil))
	}
	mustWriteFile(t, filepath.Join(root, "other", "nuget.config"), feeds.config([]string{"public"}, nil))
	secure = writeCLIProject(t, filepath.Join(root, "secure"), "Secure", contosoProject)
	otherProject := `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`
	if otherReferences {
		otherProject = contosoProject
	}
	other = writeCLIProject(t, filepath.Join(root, "other"), "Other", otherProject)
	return root, secure, other, feeds
}

func forEachSourceScoping(t *testing.T, test func(t *testing.T, mapping bool)) {
	for _, mapping := range []bool{true, false} {
		name := "without mapping"
		if mapping {
			name = "with mapping"
		}
		t.Run(name, func(t *testing.T) { test(t, mapping) })
	}
}

func TestResolveWorkspaceSourcesScopesProjectsByTheirOwnConfiguration(t *testing.T) {
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "nuget.config"), `<configuration><packageSources><clear/><add key="shared" value="https://shared.test/index.json"/></packageSources></configuration>`)
	mustWriteFile(t, filepath.Join(root, "tools", "nuget.config"), `<configuration><packageSources><add key="tools" value="https://tools.test/index.json"/></packageSources>
		<packageSourceMapping><packageSource key="tools"><package pattern="Tools.*"/></packageSource><packageSource key="shared"><package pattern="*"/></packageSource></packageSourceMapping></configuration>`)
	app := filepath.Join(root, "app", "App.csproj")
	tool := filepath.Join(root, "tools", "Tool", "Tool.csproj")
	mustWriteFile(t, app, minimalProject)
	mustWriteFile(t, tool, minimalProject)

	resolved, err := resolveWorkspaceSources(parseTestProjects(t, app, tool))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(sourceSummary(resolved.Sources), " "), "shared=https://shared.test/index.json tools=https://tools.test/index.json"; got != want {
		t.Fatalf("sources = %v, want %v", got, want)
	}
	mapping := resolved.Mapping
	shared, tools := resolved.Sources[0], resolved.Sources[1]
	// Each project uses only its own sources and mapping: the app project
	// cannot use the tools feed at all, and the tools project gets Tools.*
	// packages only from the tools feed, as its mapping's most specific
	// pattern decides.
	for _, check := range []struct {
		project string
		source  nugetconfig.Source
		id      string
		allowed bool
	}{
		{app, shared, "Tools.Cli", true},
		{app, tools, "Tools.Cli", false},
		{app, shared, "Other.Package", true},
		{tool, shared, "Tools.Cli", false},
		{tool, tools, "Tools.Cli", true},
		{tool, tools, "Other.Package", false},
		{tool, shared, "Other.Package", true},
	} {
		if got := mapping.AllowsFor(check.project, check.source.Name, check.source.URL, check.id); got != check.allowed {
			t.Errorf("AllowsFor(%s, %s, %s) = %v, want %v", filepath.Base(check.project), check.source.Name, check.id, got, check.allowed)
		}
	}
	// The workspace view (sources listing, All Projects search) is the union.
	if !mapping.Allows(shared.Name, shared.URL, "Tools.Cli") || mapping.Allows(tools.Name, tools.URL, "Other.Package") {
		t.Fatal("workspace view is not the union of project scopes")
	}
	if got := mapping.Patterns(tools); strings.Join(got, ",") != "tools.*" {
		t.Fatalf("Patterns(tools) = %v", got)
	}
}

func TestListOutdatedAssessesEachProjectFromItsOwnSources(t *testing.T) {
	forEachSourceScoping(t, func(t *testing.T, mapping bool) {
		root, secure, other, _ := scopedWorkspace(t, mapping, true, false)
		code, stdout, stderr := runHermetic(t, "list", "--project", root, "--outdated", "--format", "json")
		if code != ExitSuccess && code != ExitPartial {
			t.Fatalf("code=%d stderr=%s", code, stderr)
		}
		targets := map[string]string{}
		for _, row := range decodeList(t, stdout).Packages {
			if row.UpdateTarget != nil {
				targets[row.ProjectPath] = *row.UpdateTarget
			}
		}
		if targets[secure] != "1.1.0" || targets[other] != "99.0.0" {
			t.Fatalf("update targets = %v; want Secure 1.1.0 from its private feed and Other 99.0.0 from public\n%s", targets, stderr)
		}
	})
}

func TestUpdateLatestUsesOnlyTheProjectsOwnSources(t *testing.T) {
	forEachSourceScoping(t, func(t *testing.T, mapping bool) {
		root, secure, other, _ := scopedWorkspace(t, mapping, true, false)
		code, stdout, stderr := runHermetic(t, "update", "Contoso.Lib", "--file", secure, "--dry-run", "--project", root, "--format", "json")
		if code != ExitSuccess {
			t.Fatalf("code=%d stderr=%s", code, stderr)
		}
		var plan planDocument
		if err := json.Unmarshal([]byte(stdout), &plan); err != nil {
			t.Fatal(err)
		}
		if len(plan.Changes) != 1 || plan.Changes[0].Version != "1.1.0" {
			t.Fatalf("secure plan = %+v; want 1.1.0, never the public 99.0.0", plan.Changes)
		}

		code, stdout, stderr = runHermetic(t, "update", "Contoso.Lib", "--all", "--dry-run", "--project", root, "--format", "json")
		if code != ExitSuccess {
			t.Fatalf("code=%d stderr=%s", code, stderr)
		}
		plan = planDocument{}
		if err := json.Unmarshal([]byte(stdout), &plan); err != nil {
			t.Fatal(err)
		}
		versions := map[string]string{}
		for _, change := range plan.Changes {
			versions[filepath.Base(change.Path)] = change.Version
		}
		if versions[filepath.Base(secure)] != "1.1.0" || versions[filepath.Base(other)] != "99.0.0" {
			t.Fatalf("--all plan = %v", versions)
		}
	})
}

func TestCLIMetadataFetchesOncePerSourceSet(t *testing.T) {
	isolateNuGetUser(t)
	feeds := newTestFeeds(t)
	feeds.add("feed", "Example", testLeaf{Version: "1.0.0"}, testLeaf{Version: "2.0.0"})
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), feeds.config([]string{"feed"}, nil))
	project := `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="Example" Version="1.0.0" /></ItemGroup></Project>`
	writeCLIProject(t, root, "One", project)
	writeCLIProject(t, root, "Two", project)
	code, _, stderr := runHermetic(t, "list", "--project", root, "--metadata", "--format", "json")
	if code != ExitSuccess && code != ExitPartial {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	feeds.mu.Lock()
	defer feeds.mu.Unlock()
	if feeds.requests["feed"] != 1 {
		t.Fatalf("one source configuration made %d registration requests for one package, want 1", feeds.requests["feed"])
	}
}

func TestScopedMetadataSharesFetchesForTheSameSources(t *testing.T) {
	root, secure, other, feeds := scopedWorkspace(t, true, true, false)
	snapshot, err := scanWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	services := feeds.services(t, "private", "public")
	mapping := snapshot.SourceMapping
	scopes := mapping.ScopesForPaths(secure, other)
	if len(scopes) != 2 {
		t.Fatalf("scopes = %v", scopes)
	}
	// Secure maps Shared.Lib to public and Other has only public: one fetch.
	byScope := feed.FetchScopedPackageMetadata(context.Background(), services, mapping, "Shared.Lib", scopes)
	feeds.mu.Lock()
	requests := feeds.requests["public"] + feeds.requests["private"]
	feeds.mu.Unlock()
	if requests != 1 || byScope[scopes[0]].Info == nil || byScope[scopes[0]].Info != byScope[scopes[1]].Info {
		t.Fatalf("identical source sets made %d requests: %+v", requests, byScope)
	}
}

// ecoProjectFile is the loaded project whose manifest is path.
func ecoProjectFile(t *testing.T, m *App, path string) *ecoProject {
	t.Helper()
	for _, p := range m.eco.projects {
		if samePath(p.project.Manifest, path) {
			return p
		}
	}
	t.Fatalf("no project %s", path)
	return nil
}

// ecoAssessmentOf is the assessment of name in the project whose manifest
// is path.
func ecoAssessmentOf(t *testing.T, m *App, path, name string) ecosystem.Assessment {
	t.Helper()
	p := ecoProjectFile(t, m, path)
	for i, dep := range p.project.Dependencies {
		if dep.Name == name && i < len(p.assessments) {
			return p.assessments[i]
		}
	}
	t.Fatalf("%s has no assessment of %s", path, name)
	return ecosystem.Assessment{}
}

func publishedVersions(a ecosystem.Assessment) string {
	var versions []string
	for _, v := range a.Versions {
		versions = append(versions, v.Version)
	}
	return strings.Join(versions, " ")
}

// Each project is assessed from its own sources: a version only another
// project's sources publish is not offered to it.
func TestTUIAssessesEachProjectFromItsOwnSources(t *testing.T) {
	forEachSourceScoping(t, func(t *testing.T, mapping bool) {
		root, secure, other, _ := scopedWorkspace(t, mapping, true, true)
		m := loadTestApp(t, root, BuiltFlags{SortBy: "status:asc", NoUpdateCheck: true})
		a := ecoAssessmentOf(t, m, secure, "Contoso.Lib")
		if got := publishedVersions(a); strings.Contains(got, "99.0.0") || !strings.Contains(got, "1.1.0") {
			t.Fatalf("Secure's versions = %s; the public 99.0.0 is not Secure's", got)
		}
		if got := publishedVersions(ecoAssessmentOf(t, m, other, "Contoso.Lib")); got != "99.0.0 1.1.0" {
			t.Fatalf("Other's versions = %s, want its own source's 99.0.0 1.1.0", got)
		}
	})
}

func TestSearchAddRefusesASourceTheTargetProjectCannotUse(t *testing.T) {
	forEachSourceScoping(t, func(t *testing.T, mapping bool) {
		root, secure, other, feeds := scopedWorkspace(t, mapping, false, false)
		m := loadTestApp(t, root, BuiltFlags{SortBy: "status:asc", NoUpdateCheck: true})
		private := feeds.source("private")
		otherProject, secureProject := ecoProjectFile(t, m, other), ecoProjectFile(t, m, secure)
		if ecoAddSourceProblem([]*ecoProject{secureProject}, private.URL, private.Name, "Contoso.Lib", "1.1.0") != "" {
			t.Fatal("add to Secure from its own source refused")
		}
		if ecoAddSourceProblem([]*ecoProject{secureProject, otherProject}, private.URL, private.Name, "Contoso.Lib", "1.1.0") == "" {
			t.Fatal("add to Other from a source its configuration does not list allowed")
		}
		before, _ := os.ReadFile(other)
		m.eco.addSource, m.eco.addSourceName = private.URL, private.Name
		executeActionCmd(t, m, m.addEcoPackage("Contoso.Lib", "1.1.0", "", []*ecoProject{otherProject}))
		if !m.ctx.StatusIsErr || !strings.Contains(m.ctx.StatusLine, "Not added") || !strings.Contains(m.ctx.StatusLine, "private") || m.ctx.Saving {
			t.Fatalf("add to Other from private: status=%q saving=%v", m.ctx.StatusLine, m.ctx.Saving)
		}
		if after, _ := os.ReadFile(other); string(after) != string(before) {
			t.Fatal("refused add wrote the project")
		}
	})
}

// The search overlay sends the user's text to every source, except that a
// query the mapping gives to a private source alone, a private package's
// ID, never reaches nuget.org.
func TestSearchKeepsAPrivatelyMappedQueryFromNuGetOrg(t *testing.T) {
	isolateNuGetUser(t)
	var mu sync.Mutex
	heard := map[string][]string{}
	source := func(name string) string {
		var server *httptest.Server
		server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/index.json":
				_ = json.NewEncoder(w).Encode(map[string]any{"version": "3.0.0", "resources": []map[string]string{
					{"@id": server.URL + "/query", "@type": "SearchQueryService/3.5.0"},
					{"@id": server.URL + "/registration/", "@type": "RegistrationsBaseUrl/3.6.0"},
				}})
			case "/query":
				mu.Lock()
				heard[name] = append(heard[name], r.URL.Query().Get("q"))
				mu.Unlock()
				io.WriteString(w, `{"data":[]}`)
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(server.Close)
		return server.URL + "/index.json"
	}
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/>`+
		`<add key="nuget.org" value="`+source("nuget.org")+`"/><add key="corp" value="`+source("corp")+`"/></packageSources>`+
		`<packageSourceMapping><packageSource key="corp"><package pattern="Contoso.*"/></packageSource>`+
		`<packageSource key="nuget.org"><package pattern="*"/></packageSource></packageSourceMapping></configuration>`)
	writeCLIProject(t, root, "App", `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`)
	m := loadTestApp(t, root, BuiltFlags{SortBy: "status:asc", NoUpdateCheck: true})
	m.openSearch()
	m.search.ecoProjects, m.search.eco = m.eco.projects, ecosystem.NuGet
	for _, query := range []string{"Contoso.Secret", "Json"} {
		m.search.lastQuery = query
		m.HandleEvent(m.search.doSearchCmd(query)())
	}
	mu.Lock()
	defer mu.Unlock()
	if slices.Contains(heard["nuget.org"], "Contoso.Secret") {
		t.Errorf("nuget.org heard a private package's name: %q", heard["nuget.org"])
	}
	if !slices.Contains(heard["corp"], "Contoso.Secret") || !slices.Contains(heard["corp"], "Json") {
		t.Errorf("corp heard %q, want both queries", heard["corp"])
	}
	if !slices.Contains(heard["nuget.org"], "Json") {
		t.Errorf("nuget.org heard %q, want the public query", heard["nuget.org"])
	}
}
