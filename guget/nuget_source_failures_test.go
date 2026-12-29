package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
)

// sourceFailureWorkspace is one restored net8.0 project that references
// Current 2.0.0 from feed and Acme.Widgets 1.0.0, which package source
// mapping sends to company: a source whose every request answers status.
// It returns the workspace's root.
func sourceFailureWorkspace(t *testing.T, status int, extra string) string {
	t.Helper()
	isolateNuGetUser(t)
	feeds := newTestFeeds(t)
	feeds.add("feed", "Current", testLeaf{Version: "1.0.0"}, testLeaf{Version: "2.0.0"})
	company := serveHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status == 0 {
			<-r.Context().Done()
			return
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(company.Close)
	root := t.TempDir()
	config := feeds.config([]string{"feed"}, nil)
	config = strings.Replace(config, `</packageSources>`, `<add key="company" value="`+company.URL+`/index.json" allowInsecureConnections="true"/></packageSources>`+
		`<packageSourceMapping><packageSource key="feed"><package pattern="*"/></packageSource><packageSource key="company"><package pattern="Acme.*"/></packageSource></packageSourceMapping>`, 1)
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), config)
	refs := map[string]string{"Current": "2.0.0", "Acme.Widgets": "1.0.0"}
	project := writeCLIProject(t, root, "App", `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup>`+
		`<PackageReference Include="Current" Version="2.0.0" /><PackageReference Include="Acme.Widgets" Version="1.0.0" />`+extra+`</ItemGroup></Project>`)
	writeAssetsFile(t, project, assetsTarget{framework: "net8.0", refs: refs, libraries: map[string]map[string]string{"Current/2.0.0": nil, "Acme.Widgets/1.0.0": nil}})
	noDotnet(t)
	return root
}

// A source that fails is named once for each thing it leaves unknown, with
// the packages; none of them is "not found"; the JSON rows carry the failure.
func TestCLIReportsAFailedSourceOnce(t *testing.T) {
	root := sourceFailureWorkspace(t, http.StatusUnauthorized, "")
	code, stdout, stderr := runCLIWith(t, &cliRuntime{}, "list", "--project", root, "--metadata", "--format", "json")
	if code != ExitPartial {
		t.Fatalf("code %d, want %d\n%s", code, ExitPartial, stderr)
	}
	for _, want := range []string{"metadata unavailable: source company wants credentials", "vulnerabilities not checked: source company wants credentials"} {
		if strings.Count(stderr, want) != 1 {
			t.Errorf("%q is not said once:\n%s", want, stderr)
		}
	}
	if strings.Contains(stderr, "not found") {
		t.Errorf("a source that failed is not a package it lacks:\n%s", stderr)
	}
	for _, row := range decodeList(t, stdout).Packages {
		switch row.Package {
		case "Acme.Widgets":
			if row.MetadataError == nil || !strings.Contains(*row.MetadataError, "company") {
				t.Errorf("Acme.Widgets metadataError %v", row.MetadataError)
			}
		case "Current":
			if row.MetadataError != nil || row.AdvisoryError == nil || !strings.Contains(*row.AdvisoryError, "company") {
				t.Errorf("Current metadataError %v, advisoryError %v", row.MetadataError, row.AdvisoryError)
			}
		}
	}
}

// A source that fails while another answers is in metadataError of the rows
// it was asked for, beside the versions the other one has. The warnings and
// the exit code say it once, as before.
func TestListRowsNameASourceThatFailedBesideOneThatAnswered(t *testing.T) {
	bubble(testListRowsNameASourceThatFailedBesideOneThatAnswered)(t)
}

func testListRowsNameASourceThatFailedBesideOneThatAnswered(t *testing.T) {
	root := sourceFailureWorkspace(t, http.StatusInternalServerError, "")
	config := filepath.Join(root, "NuGet.Config")
	text := strings.Replace(readFile(t, config), `<package pattern="Acme.*"/>`, `<package pattern="Acme.*"/><package pattern="*"/>`, 1)
	mustWriteFile(t, config, text)
	code, stdout, stderr := runCLIWith(t, &cliRuntime{}, "list", "--project", root, "--metadata", "--format", "json")
	if code != ExitPartial {
		t.Fatalf("code %d, want %d\n%s", code, ExitPartial, stderr)
	}
	const want = "source company answered with a server error (500)"
	seen := 0
	for _, row := range decodeList(t, stdout).Packages {
		if row.Package != "Current" {
			continue
		}
		seen++
		if deref(row.MetadataError) != want || deref(row.LatestStable) != "2.0.0" {
			t.Errorf("Current metadataError %q latestStable %q, want %q and 2.0.0", deref(row.MetadataError), deref(row.LatestStable), want)
		}
	}
	if seen != 1 {
		t.Errorf("%d rows of Current, want 1", seen)
	}
	if strings.Count(stderr, "metadata may be incomplete: ") != 1 || strings.Contains(stderr, "(Acme.Widgets, Current)") {
		t.Errorf("want Current's gap said once, apart from Acme.Widgets':\n%s", stderr)
	}
}

// show --versions exits 3 when no source supplies a version, as list and
// update do.
func TestShowVersionsExitsThreeWhenNoSourceAnswers(t *testing.T) {
	bubble(testShowVersionsExitsThreeWhenNoSourceAnswers)(t)
}

func testShowVersionsExitsThreeWhenNoSourceAnswers(t *testing.T) {
	root := sourceFailureWorkspace(t, http.StatusInternalServerError, "")
	code, _, stderr := runCLIWith(t, &cliRuntime{}, "show", "Acme.Widgets", "--versions", "--project", root)
	if code != ExitSource || !strings.Contains(stderr, "source company") {
		t.Fatalf("code %d, want %d\n%s", code, ExitSource, stderr)
	}
}

// A version in use that no source lists is a warning, as the TUI's "?".
func TestListWarnsAboutAVersionNoSourceLists(t *testing.T) {
	root := sourceFailureWorkspace(t, http.StatusNotFound, "")
	project := filepath.Join(root, "App", "App.csproj")
	mustWriteFile(t, project, `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="Current" Version="9.9.9" /></ItemGroup></Project>`)
	writeAssetsFile(t, project, assetsTarget{framework: "net8.0", refs: map[string]string{"Current": "9.9.9"}, libraries: map[string]map[string]string{"Current/9.9.9": nil}})
	_, _, stderr := runCLIWith(t, &cliRuntime{}, "list", "--project", root, "--outdated")
	if !strings.Contains(stderr, "Current 9.9.9 is not listed by any source") {
		t.Fatalf("no warning for the unlisted version:\n%s", stderr)
	}
}

// The metadata timeout names the sources it still waited for.
func TestMetadataTimeoutNamesTheWaitingSource(t *testing.T) {
	root := sourceFailureWorkspace(t, 0, "")
	saved := defaultMetadataTimeout
	defaultMetadataTimeout = 200 * time.Millisecond
	defer func() { defaultMetadataTimeout = saved }()
	code, _, stderr := runCLIWith(t, &cliRuntime{}, "list", "--project", root, "--outdated")
	if code != ExitTimeout || !strings.Contains(stderr, "still waiting for company") {
		t.Fatalf("code %d\n%s", code, stderr)
	}
}

// The TUI names a NuGet source that failed by its key, not by the first
// source a project lists.
func TestFailedNuGetLookupNamesItsSource(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	p := m.nugetProjects()[0]
	for i := range p.assessments {
		p.assessments[i] = ecosystem.Assessment{Source: "http://127.0.0.1:1/index.json", SourceName: "company",
			Err: "source company failed: HTTP 401 Unauthorized for http://127.0.0.1:1/index.json (credentials refused)"}
	}
	m.eco.loadEnded, m.eco.reportLoad = true, true
	m.checkLoadEnd()
	if !strings.Contains(m.ctx.StatusLine, "company") || strings.Contains(m.ctx.StatusLine, "127.0.0.1") {
		t.Fatalf("status %q", m.ctx.StatusLine)
	}
	if got := describeProblem(m.lookupHost(p, 0), "A", p.assessments[0].Err); got != "company refused the credentials" {
		t.Fatalf("the detail panel says %q", got)
	}
}

// A Go module GOPRIVATE keeps guget from is a deliberate skip: no error
// status, no log line, and the detail panel names the setting and the
// opt-in rather than offering a retry.
func TestGoPrivateSkipIsNotAFailure(t *testing.T) {
	skip := "private module (GOPRIVATE); guget does not fetch it"
	p := &ecoProject{project: ecosystem.Project{Ecosystem: ecosystem.Go, Dependencies: []ecosystem.Dependency{{Name: "github.com/google/uuid", Source: "direct"}}}}
	p.assessments = []ecosystem.Assessment{{Err: skip}}
	if got := sourceFailures([]*ecoProject{p}, func(ecosystem.ID) string { return "Go" }); len(got) != 0 {
		t.Fatalf("logged as a failure: %+v", got)
	}
	note, ok := deliberateSkip(skip)
	if !ok || !strings.Contains(note, "GOPRIVATE") || !strings.Contains(note, "GUGET_GO_LIST=1") {
		t.Fatalf("note %q, %v", note, ok)
	}
}

// sourceProblem reads each kind of failure, naming the source once.
func TestSourceProblemWording(t *testing.T) {
	for _, test := range []struct{ who, name, problem, want string }{
		{"", "@acme/priv", "@acme/priv: 127.0.0.1:4873: 500 Internal Server Error", "127.0.0.1:4873 answered with a server error (500)"},
		{"", "", "advisories: osv: api.osv.dev: proxyconnect tcp: dial tcp 127.0.0.1:1: connect: connection refused", "the proxy refused the connection to api.osv.dev"},
		{"nuget.org", "", `fetching service index: Get "https://api.nuget.org/v3/index.json": Bad Gateway`, "nuget.org answered with a server error (Bad Gateway)"},
		{"", "", `source company failed: fetching service index: Get "http://pkgs.corp.invalid/index.json": dial tcp: lookup pkgs.corp.invalid: no such host`, "company could not be found (DNS)"},
		{"company", "", "HTTP 401 Unauthorized for http://x/index.json (the source wants credentials, and none are set up for it)", "company wants credentials, and none were found for it"},
		{"company", "", "not a NuGet V3 service index: invalid character 'n' looking for beginning of object key string", "company is not a NuGet V3 service index"},
		{"company", "", "company: no answer within 30s", "company did not answer"},
		{"", "left-pad", "left-pad: something new", "something new"},
	} {
		if got := describeProblem(test.who, test.name, test.problem); got != test.want {
			t.Errorf("describeProblem(%q, %q, %q) = %q, want %q", test.who, test.name, test.problem, got, test.want)
		}
	}
}

// The log has one line for each source in a load: what it left not
// checked, without newer versions, and without vulnerability data, with
// one reason when the packages failed alike.
func TestSourceFailuresAreOneLineForEachSource(t *testing.T) {
	p := &ecoProject{project: ecosystem.Project{Ecosystem: ecosystem.NuGet, Dependencies: []ecosystem.Dependency{{Name: "Acme.Widgets"}, {Name: "Newtonsoft.Json"}}}}
	silent := "company: no answer within 30s"
	p.assessments = []ecosystem.Assessment{
		{Err: "source company failed: " + silent, SourceName: "company"},
		{Unanswered: []ecosystem.SourceProblem{{Source: "company", Err: silent}}, AdvisoryErr: "source company failed: " + silent},
	}
	got := sourceFailures([]*ecoProject{p}, func(ecosystem.ID) string { return "NuGet" })
	if len(got) != 1 || !got[0].failed {
		t.Fatalf("lines %+v, want one error", got)
	}
	for _, want := range []string{"NuGet company: ", "1 package not checked", "1 package may lack newer versions", "vulnerabilities not checked for 1 package", "did not answer within 30s"} {
		if !strings.Contains(got[0].line, want) {
			t.Errorf("no %q in %q", want, got[0].line)
		}
	}

	npm := &ecoProject{project: ecosystem.Project{Ecosystem: ecosystem.NPM, Dependencies: []ecosystem.Dependency{{Name: "left-pad", Source: "http://127.0.0.1:4873/"}, {Name: "lodash", Source: "http://127.0.0.1:4873/"}}}}
	npm.assessments = []ecosystem.Assessment{{Err: "left-pad: 127.0.0.1:4873: 401 Unauthorized"}, {Err: "lodash: 127.0.0.1:4873: 401 Unauthorized"}}
	got = sourceFailures([]*ecoProject{npm}, func(ecosystem.ID) string { return "npm" })
	if len(got) != 1 || strings.Contains(got[0].line, "other error") || strings.Contains(got[0].line, "left-pad") {
		t.Fatalf("lines %+v", got)
	}
}

// A search that other sources answered shows their results and a row
// naming the source that failed; the log names it too.
func TestSearchNamesAFailedSource(t *testing.T) {
	reports := make(chan ecoSearchProgress, 1)
	failure := fmt.Errorf("App: %w", &feed.SourceError{Source: "company", Err: errors.New("dial tcp: lookup pkgs.corp.invalid: no such host")})
	reports <- ecoSearchProgress{results: []ecoSearchResult{{SearchResult: ecosystem.SearchResult{Name: "Newtonsoft.Json"}}}, failures: []error{failure}, done: true}
	close(reports)
	msg, _ := searchReportCmd(context.Background(), reports, "NuGet", searchResultsMsg{})().(searchResultsMsg)
	if failed, ok := partialSearch(msg.err); !ok || failed.Error() != "company failed" || len(msg.ecoResults) != 1 {
		t.Fatalf("err %v, results %d", msg.err, len(msg.ecoResults))
	}
	if source, problem := searchFailure(failure); source != "company" || problem != "company could not be found (DNS)" {
		t.Fatalf("log: %q, %q", source, problem)
	}
}
