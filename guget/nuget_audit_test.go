package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
)

// auditServer serves NuGet V3 feeds for audit tests. A feed at /NAME/ has a
// service index; registration leaves when packages are added; and a
// VulnerabilityInfo resource with a base and an update page when pages are
// set. It records every request path.
type auditServer struct {
	server *httptest.Server
	mu     sync.Mutex
	// registration leaves: feed → lower-case id → version → advisory URLs
	leaves map[string]map[string]map[string][]string
	// vulnerability pages: feed → page name → JSON body
	pages   map[string]map[string]string
	failing map[string]bool // feed → vulnerability pages answer 500
	paths   []string
}

func newAuditServer(t *testing.T) *auditServer {
	t.Helper()
	s := &auditServer{leaves: map[string]map[string]map[string][]string{}, pages: map[string]map[string]string{}, failing: map[string]bool{}}
	s.server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.server.Close)
	return s
}

func (s *auditServer) url(feed string) string { return s.server.URL + "/" + feed + "/index.json" }

func (s *auditServer) addLeaf(feed, id, version string, advisories ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.leaves[feed] == nil {
		s.leaves[feed] = map[string]map[string][]string{}
	}
	if s.leaves[feed][strings.ToLower(id)] == nil {
		s.leaves[feed][strings.ToLower(id)] = map[string][]string{}
	}
	s.leaves[feed][strings.ToLower(id)][version] = advisories
}

func (s *auditServer) setPages(feed string, pages map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pages[feed] = pages
}

func (s *auditServer) requested() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.paths)
}

func (s *auditServer) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.paths = append(s.paths, r.URL.Path)
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	feed := parts[0]
	leaves, pages, failing := s.leaves[feed], s.pages[feed], s.failing[feed]
	s.mu.Unlock()
	base := s.server.URL + "/" + feed + "/"
	switch {
	case len(parts) == 2 && parts[1] == "index.json":
		var resources []map[string]string
		if leaves != nil {
			resources = append(resources, map[string]string{"@id": base + "registration/", "@type": "RegistrationsBaseUrl/3.6.0"})
		}
		if pages != nil {
			resources = append(resources, map[string]string{"@id": base + "vulnerabilities/index.json", "@type": "VulnerabilityInfo/6.7.0"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"version": "3.0.0", "resources": resources})
	case len(parts) == 3 && parts[1] == "vulnerabilities" && parts[2] == "index.json" && pages != nil:
		var index []map[string]string
		for _, name := range []string{"base", "update"} {
			if _, ok := pages[name]; ok {
				index = append(index, map[string]string{"@name": name, "@id": base + "vulnerabilities/" + name + ".json", "@updated": "2026-12-01T00:00:00Z"})
			}
		}
		_ = json.NewEncoder(w).Encode(index)
	case len(parts) == 3 && parts[1] == "vulnerabilities" && pages != nil:
		if failing {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		body, ok := pages[strings.TrimSuffix(parts[2], ".json")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(body))
	case len(parts) == 4 && parts[1] == "registration" && leaves[parts[2]] != nil:
		var items []map[string]any
		for version, advisories := range leaves[parts[2]] {
			entry := map[string]any{"id": parts[2], "version": version}
			var vulnerabilities []map[string]any
			for _, advisory := range advisories {
				vulnerabilities = append(vulnerabilities, map[string]any{"advisoryUrl": advisory, "severity": "3"})
			}
			entry["vulnerabilities"] = vulnerabilities
			items = append(items, map[string]any{"catalogEntry": entry})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{{"items": items}}})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

const (
	advisoryA = "https://github.com/advisories/GHSA-aaaa"
	advisoryB = "https://github.com/advisories/GHSA-bbbb"
	advisoryC = "https://github.com/advisories/GHSA-cccc"
)

// contosoAdvisories is a vulnerability page listing Contoso.Lib: A (high,
// also in the registration leaf), B (moderate), and C (low), all affecting
// 1.0.0 and none 2.0.0.
var contosoAdvisories = `{"Contoso.Lib":[` +
	`{"url":"` + advisoryA + `","severity":2,"versions":"[1.0.0, 1.0.0]"},` +
	`{"url":"` + advisoryB + `","severity":1,"versions":"(, 2.0.0)"},` +
	`{"url":"` + advisoryC + `","severity":0,"versions":"[1.0.0]"}]}`

func auditProjectXML(properties, items string) string {
	return `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework>` + properties + `</PropertyGroup>` +
		`<ItemGroup><PackageReference Include="Contoso.Lib" Version="1.0.0" />` + items + `</ItemGroup></Project>`
}

type auditListRow struct {
	Project    string `json:"project"`
	Package    string `json:"package"`
	Vulnerable *bool  `json:"vulnerable"`
	Advisories []struct {
		Severity string `json:"severity"`
		URL      string `json:"url"`
	} `json:"advisories"`
}

// auditDotnet evaluates and restores each project as referencing Contoso.Lib
// 1.0.0, so list output is complete unless vulnerability data is missing.
func auditDotnet(projects ...string) *fakeDotnet {
	runner := &fakeDotnet{msbuild: map[string]string{}, graph: map[string]string{}}
	for _, project := range projects {
		runner.msbuild[project] = fmt.Sprintf(`{"Properties":{"TargetFramework":"net8.0"},"Items":{"PackageReference":[{"Identity":"Contoso.Lib","Version":"1.0.0","DefiningProjectFullPath":%q}]}}`, project)
		runner.graph[project] = `{"version":1,"projects":[{"path":"x","frameworks":[{"framework":"net8.0","topLevelPackages":[{"id":"Contoso.Lib","requestedVersion":"1.0.0","resolvedVersion":"1.0.0"}]}]}]}`
	}
	return runner
}

func runAuditList(t *testing.T, runner *fakeDotnet, root string, args ...string) (ExitCode, []auditListRow, []string, string) {
	t.Helper()
	code, stdout, stderr := runCLIWith(t, &cliRuntime{runner: runner}, append([]string{"list", "--project", root, "--format", "json"}, args...)...)
	var doc struct {
		Packages []auditListRow `json:"packages"`
		Warnings []string       `json:"warnings"`
	}
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatalf("list output is not JSON (code %d): %v\n%s\n%s", code, err, stdout, stderr)
	}
	return code, doc.Packages, doc.Warnings, stderr
}

func advisoryURLs(row auditListRow) string {
	var urls []string
	for _, advisory := range row.Advisories {
		urls = append(urls, strings.TrimPrefix(advisory.URL, "https://github.com/advisories/")+"="+advisory.Severity)
	}
	return strings.Join(urls, ",")
}

// NuGet audit applies each project's NuGetAuditSuppress, NuGetAuditLevel,
// and NuGetAudit to the vulnerability data of the audit sources, which
// replaces the package sources' own VulnerabilityInfo, and guget adds what
// registration leaves report.
func TestListVulnerabilitiesFollowNuGetAudit(t *testing.T) {
	isolateNuGetUser(t)
	server := newAuditServer(t)
	server.addLeaf("feed", "Contoso.Lib", "1.0.0", advisoryA)
	server.addLeaf("feed", "Contoso.Lib", "2.0.0")
	// The feed's own vulnerability data must be ignored: audit sources are set.
	server.setPages("feed", map[string]string{"base": `{"contoso.lib":[{"url":"https://feed.example/ignored","severity":3,"versions":"(, )"}]}`})
	server.setPages("audit", map[string]string{"base": contosoAdvisories, "update": `[]`})
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "nuget.config"), `<configuration><packageSources><clear/><add key="feed" value="`+server.url("feed")+`"/></packageSources>`+
		`<auditSources><clear/><add key="audit" value="`+server.url("audit")+`"/></auditSources></configuration>`)
	runner := auditDotnet(
		writeCLIProject(t, root, "App", auditProjectXML("", `<NuGetAuditSuppress Include="`+advisoryB+`" />`)),
		writeCLIProject(t, root, "Strict", auditProjectXML("<NuGetAuditLevel>high</NuGetAuditLevel>", "")),
		writeCLIProject(t, root, "Off", auditProjectXML("<NuGetAudit>false</NuGetAudit>", "")))

	code, rows, warnings, stderr := runAuditList(t, runner, root, "--metadata")
	if code != ExitSuccess {
		t.Fatalf("code = %d, warnings = %v, stderr = %s", code, warnings, stderr)
	}
	got := map[string]string{}
	for _, row := range rows {
		if row.Vulnerable == nil {
			t.Fatalf("row %s has no vulnerability field: %+v", row.Project, row)
		}
		got[strings.TrimSuffix(row.Project, ".csproj")] = fmt.Sprintf("%v %s", *row.Vulnerable, advisoryURLs(row))
	}
	want := map[string]string{
		"App":    "true GHSA-aaaa=critical,GHSA-cccc=low", // B suppressed; A once, from the leaf
		"Strict": "true GHSA-aaaa=critical",               // level high drops B and C
		"Off":    "false ",
	}
	for project, line := range want {
		if got[project] != line {
			t.Errorf("%s: %q, want %q", project, got[project], line)
		}
	}

	for _, path := range server.requested() {
		if strings.HasPrefix(path, "/feed/vulnerabilities") {
			t.Errorf("package source vulnerability data was read although audit sources are set: %s", path)
		}
		if strings.HasPrefix(path, "/audit/") && strings.Contains(strings.ToLower(path), "contoso") {
			t.Errorf("vulnerability download named a package: %s", path)
		}
	}

	code, rows, _, _ = runAuditList(t, runner, root, "--vulnerable")
	var listed []string
	for _, row := range rows {
		listed = append(listed, strings.TrimSuffix(row.Project, ".csproj"))
	}
	slices.Sort(listed)
	if code != ExitSuccess || strings.Join(listed, ",") != "App,Strict" {
		t.Fatalf("--vulnerable: code %d, rows %v; want App and Strict, not the project that turns audit off", code, listed)
	}
}

// Without audit sources, restore uses the package sources' VulnerabilityInfo,
// whatever package source mapping says, since the download names no package.
func TestListVulnerabilitiesFromPackageSourcesWithoutAuditSources(t *testing.T) {
	isolateNuGetUser(t)
	server := newAuditServer(t)
	server.addLeaf("private", "Contoso.Lib", "1.0.0")
	server.addLeaf("public", "Other.Lib", "1.0.0")
	server.setPages("public", map[string]string{"base": contosoAdvisories})
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "nuget.config"), `<configuration><packageSources><clear/>`+
		`<add key="private" value="`+server.url("private")+`"/><add key="public" value="`+server.url("public")+`"/></packageSources>`+
		`<packageSourceMapping><packageSource key="private"><package pattern="Contoso.*"/></packageSource><packageSource key="public"><package pattern="*"/></packageSource></packageSourceMapping></configuration>`)
	runner := auditDotnet(writeCLIProject(t, root, "App", auditProjectXML("", "")))

	code, rows, warnings, stderr := runAuditList(t, runner, root, "--vulnerable")
	if code != ExitSuccess || len(rows) != 1 || advisoryURLs(rows[0]) != "GHSA-aaaa=high,GHSA-bbbb=moderate,GHSA-cccc=low" {
		t.Fatalf("code %d rows %+v warnings %v stderr %s", code, rows, warnings, stderr)
	}
	for _, path := range server.requested() {
		if strings.HasPrefix(path, "/public/") && strings.Contains(strings.ToLower(path), "contoso") {
			t.Errorf("a package mapped to the private source reached the public source: %s", path)
		}
	}
}

func TestListWarnsAboutMissingOrFailedVulnerabilityData(t *testing.T) {
	isolateNuGetUser(t)
	server := newAuditServer(t)
	server.addLeaf("feed", "Contoso.Lib", "1.0.0")
	server.addLeaf("empty", "Unused.Lib", "1.0.0") // a feed without VulnerabilityInfo
	server.setPages("broken", map[string]string{"base": contosoAdvisories})
	server.failing["broken"] = true
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "nuget.config"), `<configuration><packageSources><clear/><add key="feed" value="`+server.url("feed")+`"/></packageSources>`+
		`<auditSources><clear/><add key="empty" value="`+server.url("empty")+`"/><add key="broken" value="`+server.url("broken")+`"/></auditSources></configuration>`)
	runner := auditDotnet(writeCLIProject(t, root, "App", auditProjectXML("", "")))

	code, _, warnings, _ := runAuditList(t, runner, root, "--metadata")
	joined := strings.Join(warnings, "\n")
	if code != ExitPartial || !strings.Contains(joined, "audit source empty provides no vulnerability data") ||
		!strings.Contains(joined, "vulnerability data from source broken unavailable") {
		t.Fatalf("code %d, warnings:\n%s\nwant exit 7 with both sources named", code, joined)
	}

	// An audit source without vulnerability data is a warning (NU1905), not
	// an incomplete result.
	mustWriteFile(t, filepath.Join(root, "nuget.config"), `<configuration><packageSources><clear/><add key="feed" value="`+server.url("feed")+`"/></packageSources>`+
		`<auditSources><clear/><add key="empty" value="`+server.url("empty")+`"/></auditSources></configuration>`)
	code, _, warnings, _ = runAuditList(t, runner, root, "--metadata")
	if code != ExitSuccess || !strings.Contains(strings.Join(warnings, "\n"), "audit source empty provides no vulnerability data") {
		t.Fatalf("code %d, warnings %v; want success with a warning", code, warnings)
	}
}

func TestVulnerabilityDataIsDownloadedOncePerSource(t *testing.T) {
	server := newAuditServer(t)
	server.setPages("audit", map[string]string{"base": contosoAdvisories})
	source := nugetconfig.VulnerabilitySource{Source: nugetconfig.Source{Name: "audit", URL: server.url("audit")}, Audit: true}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			info := &feed.PackageInfo{ID: "Contoso.Lib", Versions: []feed.PackageVersion{{SemVer: nugetversion.ParseSemVer("1.0.0")}, {SemVer: nugetversion.ParseSemVer("2.0.0")}}}
			got := feed.WithKnownVulnerabilities(context.Background(), []nugetconfig.VulnerabilitySource{source}, feed.PackageMetadata{Info: info})
			if len(got.Info.Versions[0].Vulnerabilities) != 3 || len(got.Info.Versions[1].Vulnerabilities) != 0 || len(info.Versions[0].Vulnerabilities) != 0 {
				t.Errorf("versions = %+v; the input must stay unchanged", got.Info.Versions)
			}
		}()
	}
	wg.Wait()
	pages := 0
	for _, path := range server.requested() {
		if strings.HasSuffix(path, "/base.json") {
			pages++
		}
	}
	if pages != 1 {
		t.Fatalf("base page downloaded %d times; want once for every caller", pages)
	}
}

func TestProjectAuditSettings(t *testing.T) {
	for _, test := range []struct {
		properties string
		want       msbuild.ProjectAudit
	}{
		{"", msbuild.ProjectAudit{}},
		{"<NuGetAudit>disable</NuGetAudit>", msbuild.ProjectAudit{Disabled: true}},
		{"<NuGetAudit>enable</NuGetAudit><NuGetAuditLevel>Moderate</NuGetAuditLevel>", msbuild.ProjectAudit{MinSeverity: 1}},
		{"<NuGetAudit>maybe</NuGetAudit><NuGetAuditLevel>severe</NuGetAuditLevel>", msbuild.ProjectAudit{}}, // NU1014: NuGet keeps the defaults
		{"<NuGetAuditLevel> critical </NuGetAuditLevel>", msbuild.ProjectAudit{MinSeverity: 3}},
	} {
		dir := t.TempDir()
		path := writeCLIProject(t, dir, "App", auditProjectXML(test.properties, ""))
		evaluation, err := msbuild.Evaluate(path, msbuild.Options{})
		if err != nil {
			t.Fatal(err)
		}
		if got := msbuild.AuditSettings(path, evaluation); fmt.Sprint(got) != fmt.Sprint(test.want) {
			t.Errorf("%s: %+v, want %+v", test.properties, got, test.want)
		}
	}
	audit := msbuild.ProjectAudit{MinSeverity: 2, Suppressed: []string{advisoryA}}
	for _, test := range []struct {
		advisory feed.PackageVulnerability
		want     bool
	}{
		{feed.PackageVulnerability{AdvisoryURL: advisoryA, Severity: 3}, false},
		{feed.PackageVulnerability{AdvisoryURL: strings.ToUpper(advisoryA), Severity: 3}, true}, // suppressions match exactly
		{feed.PackageVulnerability{AdvisoryURL: advisoryB, Severity: 1}, false},
		{feed.PackageVulnerability{AdvisoryURL: advisoryB, Severity: 9}, true}, // unknown severity passes the level
	} {
		if got := audit.Reports(int(test.advisory.Severity), test.advisory.AdvisoryURL); got != test.want {
			t.Errorf("reports(%+v) = %v, want %v", test.advisory, got, test.want)
		}
	}
}
