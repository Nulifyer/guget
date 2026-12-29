package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
)

const ecosystemScenarios = "internal/ecosystem/testdata/scenarios"

func TestDetectReportsManifestNames(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root, _ := filepath.Abs(filepath.Join(ecosystemScenarios, "npm-workspaces"))
	code, stdout, stderr := runHermetic(t, "detect", "--project", root, "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("code %d: %s", code, stderr)
	}
	var doc detectDocument
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatal(err)
	}
	// Every supported ecosystem's manifests, whether or not the workspace
	// has its projects.
	for _, name := range []string{"package.json", "pnpm-workspace.yaml", "go.mod", "go.work", "Cargo.toml", "pyproject.toml", "pom.xml", "settings.gradle.kts", "libman.json"} {
		if !slices.Contains(doc.ManifestNames, name) {
			t.Errorf("manifestNames %v lack %s", doc.ManifestNames, name)
		}
	}
	for _, pattern := range []string{"*.csproj", "*.fsproj", "*.vbproj", "requirements*.txt"} {
		if !slices.Contains(doc.ManifestPatterns, pattern) {
			t.Errorf("manifestPatterns %v lack %s", doc.ManifestPatterns, pattern)
		}
	}
	for _, name := range doc.ManifestNames {
		if strings.ContainsAny(name, "*?[") {
			t.Errorf("manifestNames has the pattern %s", name)
		}
	}
	if !sort.StringsAreSorted(doc.ManifestNames) || !sort.StringsAreSorted(doc.ManifestPatterns) {
		t.Errorf("unsorted: %v %v", doc.ManifestNames, doc.ManifestPatterns)
	}
	if len(doc.Ecosystems) != 1 || !slices.Equal(doc.Ecosystems[0].Manifests, []string{"package.json", "pnpm-workspace.yaml"}) {
		t.Errorf("ecosystems = %+v", doc.Ecosystems)
	}
}

func TestDetectFindsEveryEcosystemWithoutTools(t *testing.T) {
	// No package manager, node, or dotnet may run: detect reads files only.
	t.Setenv("PATH", "")
	t.Setenv("HOME", t.TempDir())
	root, _ := filepath.Abs(ecosystemScenarios)
	code, stdout, stderr := runHermetic(t, "detect", "--project", root, "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("code %d: %s", code, stderr)
	}
	var doc detectDocument
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatal(err)
	}
	summary := map[string]string{}
	for _, e := range doc.Ecosystems {
		summary[e.Ecosystem] = fmt.Sprintf("%s/%d", strings.Join(e.Tools, ","), e.Projects)
	}
	want := map[string]string{"nuget": "dotnet/3", "npm": "bun,npm,pnpm,yarn/12", "libman": "libman/2"}
	for id, w := range want {
		if summary[id] != w {
			t.Errorf("%s = %q, want %q", id, summary[id], w)
		}
	}
	var projects []string
	for _, p := range doc.Projects {
		projects = append(projects, p.Ecosystem+" "+p.Tool+" "+p.ProjectPath)
	}
	sort.Strings(projects)
	for _, wantProject := range []string{
		"nuget dotnet aspnet-react/Api/Api.csproj",
		"npm npm aspnet-react/ClientApp/package.json",
		"libman libman aspnet-react/Web/libman.json",
		// Members under packages/, which the walk skips, come from the
		// workspace globs.
		"npm bun bun-workspaces/packages/ui/package.json",
		"npm pnpm pnpm-workspace/packages/app/package.json",
		"npm npm npm-workspaces/packages/core/package.json",
		"npm yarn yarn-classic/package.json",
	} {
		if !containsFold(projects, wantProject) {
			t.Errorf("missing %q in %v", wantProject, projects)
		}
	}
}

func TestListShowsReactAndClientLibrariesBesideDotnet(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var bulkBody string
	registry := serveHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/-/npm/v1/security/advisories/bulk":
			body, _ := io.ReadAll(r.Body)
			bulkBody = string(body)
			io.WriteString(w, `{"axios":[{"title":"Server-Side Request Forgery in axios","url":"https://github.com/advisories/GHSA-jr5f-v2jv-69x6","severity":"high","vulnerable_versions":"<0.30.0"}]}`)
		case r.URL.Path == "/react":
			io.WriteString(w, `{"dist-tags":{"latest":"19.3.1"},"versions":{"18.2.0":{},"18.3.1":{},"19.3.1":{}}}`)
		case r.URL.Path == "/axios":
			io.WriteString(w, `{"dist-tags":{"latest":"1.22.0"},"versions":{"0.21.1":{},"1.22.0":{}}}`)
		default:
			io.WriteString(w, `{"dist-tags":{"latest":"0.0.0"},"versions":{}}`)
		}
	}))
	defer registry.Close()
	t.Setenv("npm_config_registry", registry.URL)
	root, _ := filepath.Abs(filepath.Join(ecosystemScenarios, "aspnet-react"))

	code, stdout, stderr := runHermetic(t, "list", "--project", root, "--ecosystem", "npm,libman", "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("code %d: %s", code, stderr)
	}
	var doc listDocument
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, row := range doc.Packages {
		kind := ""
		if row.Kind != nil {
			kind = *row.Kind
		}
		seen[row.Ecosystem+" "+filepath.Base(row.ProjectPath)+" "+row.Package+" "+kind] = true
		if row.Ecosystem == "nuget" {
			t.Errorf("--ecosystem npm,libman listed a NuGet row: %+v", row)
		}
	}
	for _, want := range []string{
		"npm package.json react dependencies",
		"libman libman.json jquery library",
		"libman libman.json jquery vendored",
	} {
		if !seen[want] {
			t.Errorf("missing row %q in %v", want, seen)
		}
	}

	code, stdout, stderr = runHermetic(t, "list", "--project", root, "--ecosystem", "npm", "--vulnerable", "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("code %d: %s", code, stderr)
	}
	doc = listDocument{}
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Packages) != 1 || doc.Packages[0].Package != "axios" || doc.Packages[0].LatestStable == nil || *doc.Packages[0].LatestStable != "1.22.0" {
		t.Fatalf("vulnerable rows = %+v", doc.Packages)
	}
	row := doc.Packages[0]
	if len(row.Advisories) != 1 || row.Advisories[0].Title == nil || *row.Advisories[0].Title != "Server-Side Request Forgery in axios" || row.Advisories[0].Severity != "high" {
		t.Errorf("advisories = %+v", row.Advisories)
	}
	if !strings.Contains(bulkBody, `"axios":["0.21.1"]`) {
		t.Errorf("advisory request did not send resolved versions: %s", bulkBody)
	}

	// show finds a package.json declaration.
	code, stdout, stderr = runHermetic(t, "show", "react", "--project", root, "--ecosystem", "npm", "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("show: code %d: %s", code, stderr)
	}
	doc = listDocument{}
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Packages) != 1 || doc.Packages[0].Ecosystem != "npm" || doc.Packages[0].Package != "react" {
		t.Fatalf("show rows = %+v", doc.Packages)
	}
}

func TestListWorksWithoutDotnetProjects(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root, _ := filepath.Abs(filepath.Join(ecosystemScenarios, "pnpm-workspace"))
	code, stdout, stderr := runHermetic(t, "list", "--project", root, "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("code %d: %s", code, stderr)
	}
	var doc listDocument
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Packages) != 9 {
		t.Fatalf("rows = %d, want 9: %+v", len(doc.Packages), doc.Packages)
	}
	for _, row := range doc.Packages {
		if row.Ecosystem != "npm" || !filepath.IsAbs(row.ProjectPath) || row.VersionOwner == nil || len(row.TargetFrameworks) != 0 {
			t.Errorf("row = %+v", row)
		}
	}
	// The table gains an ECOSYSTEM column, and no line ends in spaces.
	code, stdout, _ = runHermetic(t, "list", "--project", root, "--format", "table")
	if code != ExitSuccess || !strings.HasPrefix(stdout, "ECOSYSTEM") {
		t.Fatalf("table:\n%s", stdout)
	}
	for _, line := range strings.Split(stdout, "\n") {
		if strings.HasSuffix(line, " ") {
			t.Errorf("trailing space: %q", line)
		}
	}
}

// The --outdated, --vulnerable and --deprecated selections keep the rows
// the row model matches, and a registry failure is still reported for a
// row the selection leaves out.
func TestListSelectionsFollowTheRowModel(t *testing.T) {
	bubble(testListSelectionsFollowTheRowModel)(t)
}

func testListSelectionsFollowTheRowModel(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	registry := serveHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/-/npm/v1/security/advisories/bulk":
			io.WriteString(w, `{}`)
		case "/react":
			io.WriteString(w, `{"dist-tags":{"latest":"18.3.2"},"versions":{"18.3.1":{},"18.3.2":{}}}`)
		case "/vite":
			io.WriteString(w, `{"dist-tags":{"latest":"5.4.21"},"versions":{"5.4.21":{"deprecated":"use vite 6"}}}`)
		case "/react-dom":
			http.Error(w, "unavailable", http.StatusInternalServerError)
		default:
			io.WriteString(w, `{"dist-tags":{"latest":"0.0.0"},"versions":{}}`)
		}
	}))
	defer registry.Close()
	t.Setenv("npm_config_registry", registry.URL)
	root, _ := filepath.Abs(filepath.Join(ecosystemScenarios, "aspnet-react"))

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"list", "--outdated"}, "react"},
		{[]string{"outdated"}, "react"},
		{[]string{"list", "--deprecated"}, "vite"},
	} {
		args := append(tc.args, "--project", root, "--ecosystem", "npm", "--format", "json")
		code, stdout, stderr := runHermetic(t, args...)
		if code != ExitPartial {
			t.Fatalf("%v: code %d, want partial: %s", tc.args, code, stderr)
		}
		var doc listDocument
		if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
			t.Fatal(err)
		}
		if len(doc.Packages) != 1 || doc.Packages[0].Package != tc.want {
			t.Errorf("%v: rows = %+v", tc.args, doc.Packages)
		}
		if !slices.ContainsFunc(doc.Warnings, func(w string) bool {
			return strings.Contains(w, "metadata unavailable") && strings.Contains(w, "react-dom")
		}) {
			t.Errorf("%v: warnings = %q", tc.args, doc.Warnings)
		}
	}
	// A selection that keeps nothing is an empty list, not null.
	code, stdout, stderr := runHermetic(t, "list", "--vulnerable", "--project", root, "--ecosystem", "npm", "--format", "json")
	if code != ExitPartial || !strings.Contains(stdout, `"packages": []`) {
		t.Errorf("an empty selection: code %d\n%s%s", code, stdout, stderr)
	}
}
