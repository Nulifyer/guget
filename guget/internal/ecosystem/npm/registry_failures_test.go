package npm

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// failingRegistry is a private registry: minimist's document, a login page
// for left-pad, 401 for search and for anything else, and status for the
// bulk advisory endpoint.
func failingRegistry(t *testing.T, status int) (*httptest.Server, string) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/-/npm/v1/security/"):
			w.WriteHeader(status)
		case r.URL.Path == "/minimist":
			io.WriteString(w, `{"dist-tags":{"latest":"1.2.8"},"versions":{"1.2.5":{},"1.2.8":{}}}`)
		case r.URL.Path == "/left-pad":
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, "<!doctype html><html><body>Sign in</body></html>")
		default:
			http.Error(w, "sign in", http.StatusUnauthorized)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, strings.TrimPrefix(srv.URL, "http://")
}

// A private registry that fails at the bulk advisory endpoint leaves its
// packages' vulnerabilities not checked as a failure, naming its host; only
// a registry without the endpoint is a deliberate skip.
func TestFailedAdvisoryRequestIsNotDeliberate(t *testing.T) {
	for _, tc := range []struct {
		status     int
		deliberate bool
		want       string
	}{
		{http.StatusInternalServerError, false, ": 500 Internal Server Error"},
		{http.StatusUnauthorized, false, ": 401 Unauthorized (credentials missing)"},
		{http.StatusNotFound, true, " has no advisory endpoint"},
	} {
		srv, host := failingRegistry(t, tc.status)
		root := t.TempDir()
		writeFiles(t, root, map[string]string{
			"package.json":      `{"name":"app","dependencies":{"minimist":"1.2.5"}}`,
			".npmrc":            "registry=" + srv.URL + "/\n",
			"package-lock.json": `{"lockfileVersion":3,"packages":{"":{},"node_modules/minimist":{"version":"1.2.5"}}}`,
		})
		client, asked := fakeOSV(t)
		a := New(Options{Home: t.TempDir(), Env: envMap(nil), OSV: client})
		p := loadDir(t, a, root)["package.json"]
		got := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})[0][0]
		if got.Err != "" || latestFor(got) != "1.2.8" {
			t.Errorf("%d: versions lost: %+v", tc.status, got)
		}
		if ecosystem.Deliberate(got.AdvisoryErr) != tc.deliberate || !strings.Contains(got.AdvisoryErr, host+tc.want) {
			t.Errorf("%d: AdvisoryErr = %q, want deliberate %v and %q", tc.status, got.AdvisoryErr, tc.deliberate, host+tc.want)
		}
		if len(asked()) != 0 {
			t.Errorf("%d: a private registry's package went to OSV", tc.status)
		}
	}
}

// A login page in place of a package document is a failure at the
// registry's host, and so is a refused search; neither names the package
// twice.
func TestRegistryFailuresNameTheHost(t *testing.T) {
	srv, host := failingRegistry(t, http.StatusNotFound)
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"package.json": `{"name":"app","dependencies":{"left-pad":"^1.0.0","secret":"^1.0.0"}}`,
		".npmrc":       "registry=" + srv.URL + "/\n",
	})
	a := New(Options{Home: t.TempDir(), Env: envMap(nil)})
	p := loadDir(t, a, root)["package.json"]
	results := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})[0]
	if got := depResult(t, p, results, "left-pad"); got.Err != host+": unreadable answer for left-pad" {
		t.Errorf("left-pad: Err = %q", got.Err)
	}
	if got := depResult(t, p, results, "secret"); got.Err != host+": 401 Unauthorized (credentials missing)" {
		t.Errorf("secret: Err = %q", got.Err)
	}
	if _, err := a.Search(context.Background(), p, "secret", 5); err == nil || err.Error() != host+": 401 Unauthorized (credentials missing)" {
		t.Errorf("search error = %v", err)
	}
	if _, err := a.Package(context.Background(), p, "secret"); err == nil || strings.Count(err.Error(), "secret") != 0 {
		t.Errorf("Package error = %v; want the host and the reason only", err)
	}
}
