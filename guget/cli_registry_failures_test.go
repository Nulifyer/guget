package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/maven"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

// useAdapters makes the CLI load other ecosystems with adapters alone.
func useAdapters(t *testing.T, adapters ...ecosystem.Adapter) {
	old := cliEcosystemAdapters
	cliEcosystemAdapters = func() []ecosystem.Adapter { return adapters }
	t.Cleanup(func() { cliEcosystemAdapters = old })
}

func writeFilesIn(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func listJSON(t *testing.T, args ...string) (ExitCode, listDocument, string) {
	t.Helper()
	code, stdout, stderr := runHermetic(t, append([]string{"list", "--format", "json"}, args...)...)
	var doc listDocument
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatalf("code %d: %v\n%s\n%s", code, err, stdout, stderr)
	}
	return code, doc, stderr
}

// A Maven repository declared before Central that refuses guget leaves
// Central's versions standing, but the result is incomplete: exit 7, status
// partial, and a warning naming the repository's host.
func TestFailedRepositoryBeforeCentralIsPartial(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/locked/"):
			http.Error(w, "no", http.StatusUnauthorized)
		case r.URL.Path == "/central/org/slf4j/slf4j-api/maven-metadata.xml":
			fmt.Fprint(w, `<metadata><versioning><versions><version>2.0.9</version><version>2.0.20</version></versions></versioning></metadata>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	osvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"results":[{}]}`) }))
	defer osvSrv.Close()
	useAdapters(t, maven.New(maven.Options{HTTP: srv.Client(), Central: srv.URL + "/central/", Google: srv.URL + "/google/", PluginPortal: srv.URL + "/portal/",
		OSV: osv.New(osv.Options{API: osvSrv.URL}), MavenSettings: filepath.Join(t.TempDir(), "settings.xml")}))
	root := t.TempDir()
	writeFilesIn(t, root, map[string]string{"pom.xml": `<project><groupId>g</groupId><artifactId>app</artifactId><version>1</version>
<repositories><repository><id>corp</id><url>` + srv.URL + `/locked/</url></repository></repositories>
<dependencies><dependency><groupId>org.slf4j</groupId><artifactId>slf4j-api</artifactId><version>2.0.9</version></dependency></dependencies></project>`})

	code, doc, stderr := listJSON(t, "--project", root, "--ecosystem", "maven", "--outdated")
	host := strings.TrimPrefix(srv.URL, "http://")
	if code != ExitPartial || doc.Status != "partial" {
		t.Errorf("code %d status %q, want %d partial", code, doc.Status, ExitPartial)
	}
	if len(doc.Packages) != 1 || doc.Packages[0].UpdateTarget == nil || *doc.Packages[0].UpdateTarget != "2.0.20" {
		t.Errorf("rows = %+v, want Central's 2.0.20", doc.Packages)
	}
	if len(doc.Packages) == 1 && deref(doc.Packages[0].MetadataError) != strings.TrimPrefix(srv.URL, "http://")+": 401 Unauthorized (credentials missing)" {
		t.Errorf("metadataError = %q, want the failed repository", deref(doc.Packages[0].MetadataError))
	}
	if !anyContains(doc.Warnings, host+": 401 Unauthorized (credentials missing)") || !strings.Contains(stderr, host) {
		t.Errorf("warnings = %q, stderr = %q; want the failed repository", doc.Warnings, stderr)
	}
}

// A private npm registry that fails at the bulk advisory endpoint leaves
// its packages' vulnerabilities not checked: list --vulnerable is partial
// and counts them, rather than reading as clean.
func TestFailedAdvisoryRequestMakesVulnerableListPartial(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/-/npm/v1/security/") {
			http.Error(w, "down", http.StatusInternalServerError)
			return
		}
		io.WriteString(w, `{"dist-tags":{"latest":"1.2.8"},"versions":{"1.2.5":{},"1.2.8":{}}}`)
	}))
	defer srv.Close()
	useAdapters(t, npm.New(npm.Options{Home: t.TempDir(), Env: func(string) string { return "" }, OSV: osv.New(osv.Options{API: srv.URL + "/osv/"})}))
	root := t.TempDir()
	writeFilesIn(t, root, map[string]string{
		"package.json":      `{"name":"app","dependencies":{"minimist":"1.2.5"}}`,
		".npmrc":            "registry=" + srv.URL + "/\n",
		"package-lock.json": `{"lockfileVersion":3,"packages":{"":{},"node_modules/minimist":{"version":"1.2.5"}}}`,
	})
	code, doc, _ := listJSON(t, "--project", root, "--ecosystem", "npm", "--vulnerable")
	if code != ExitPartial || doc.Status != "partial" || len(doc.Packages) != 0 {
		t.Errorf("code %d status %q rows %d, want %d partial and no rows", code, doc.Status, len(doc.Packages), ExitPartial)
	}
	if !anyContains(doc.Warnings, "vulnerabilities not checked: "+strings.TrimPrefix(srv.URL, "http://")+": 500") {
		t.Errorf("warnings = %q", doc.Warnings)
	}
}

func anyContains(values []string, want string) bool {
	for _, v := range values {
		if strings.Contains(v, want) {
			return true
		}
	}
	return false
}

func TestVulnerabilitiesNotCheckedCountsEveryReason(t *testing.T) {
	no, yes := false, true
	rows := []cliPackageRow{
		{Ecosystem: "cargo", Package: "corp-a", AdvisoryError: stringPtr(ecosystem.NotChecked + "crate comes from registry corp")},
		{Ecosystem: "cargo", Package: "corp-a", AdvisoryError: stringPtr(ecosystem.NotChecked + "crate comes from registry corp")},
		{Ecosystem: "npm", Package: "left-pad", MetadataError: stringPtr("corp.test: 500 Internal Server Error")},
		{Ecosystem: "npm", Package: "react", Vulnerable: &no},
		{Ecosystem: "npm", Package: "minimist", Vulnerable: &yes},
		{Ecosystem: "npm", Package: "local"}, // a path dependency: nothing to check
		{Ecosystem: "nuget", Package: "Newtonsoft.Json"},
	}
	if got := vulnerabilitiesNotChecked(rows); got != "vulnerabilities not checked: 2 packages (corp-a, left-pad)" {
		t.Errorf("vulnerabilitiesNotChecked = %q", got)
	}
	if got := vulnerabilitiesNotChecked(rows[3:]); got != "" {
		t.Errorf("every package checked: %q", got)
	}
}

func TestUnansweredWarning(t *testing.T) {
	got := unansweredWarning("org.slf4j:slf4j-api", []ecosystem.SourceProblem{{Source: "https://corp.test/maven/", Err: "corp.test: 401 Unauthorized (credentials missing)"}})
	if got != "metadata for org.slf4j:slf4j-api may be incomplete: corp.test: 401 Unauthorized (credentials missing)" {
		t.Errorf("unansweredWarning = %q", got)
	}
	if unansweredWarning("x", nil) != "" {
		t.Error("a warning without a failed source")
	}
}
