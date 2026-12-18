package maven

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

// failingRepos serves Central's listing of org.slf4j:slf4j-api under
// /central/, a login page under /html/, and 401 under /locked/.
func failingRepos(t *testing.T) (*Adapter, *httptest.Server) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/html/"):
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<!DOCTYPE html><html><body>Sign in</body></html>")
		case strings.HasPrefix(r.URL.Path, "/locked/"):
			http.Error(w, "no", http.StatusUnauthorized)
		case r.URL.Path == "/central/org/slf4j/slf4j-api/maven-metadata.xml":
			fmt.Fprint(w, `<?xml version="1.0"?><metadata><versioning><versions><version>2.0.9</version><version>2.0.20</version></versions></versioning></metadata>`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	osvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"results":[{}]}`)
	}))
	t.Cleanup(osvSrv.Close)
	a := New(Options{
		HTTP: srv.Client(), Central: srv.URL + "/central/", Google: srv.URL + "/google/", PluginPortal: srv.URL + "/portal/",
		OSV: osv.New(osv.Options{HTTP: osvSrv.Client(), API: osvSrv.URL}), MavenSettings: filepath.Join(t.TempDir(), "settings.xml"),
	})
	return a, srv
}

func pomWithRepos(srvURL string, repos ...string) string {
	var b strings.Builder
	b.WriteString(`<project><groupId>g</groupId><artifactId>app</artifactId><version>1</version><repositories>`)
	for i, r := range repos {
		fmt.Fprintf(&b, `<repository><id>r%d</id><url>%s/%s/</url></repository>`, i, srvURL, r)
	}
	b.WriteString(`</repositories><dependencies><dependency><groupId>org.slf4j</groupId><artifactId>slf4j-api</artifactId><version>2.0.9</version></dependency></dependencies></project>`)
	return b.String()
}

// A repository declared before Central that answers with HTML or 401 does
// not answer for the artifact: Central's versions stand, and the failed
// repositories are reported as unanswered, each at its host.
func TestFailedRepositoryBeforeCentralIsUnanswered(t *testing.T) {
	a, srv := failingRepos(t)
	host := strings.TrimPrefix(srv.URL, "http://")
	root := writeTree(t, map[string]string{"pom.xml": pomWithRepos(srv.URL, "html", "locked")})
	projects := loadTree(t, a, root)
	got := ecosystem.AssessAll(context.Background(), a, projects)[0][0]
	if got.Err != "" || len(got.Versions) != 2 || got.Versions[0].Version != "2.0.20" {
		t.Fatalf("assessment = %+v", got)
	}
	if strings.HasPrefix(got.AdvisoryErr, ecosystem.NotChecked) {
		t.Errorf("Central answered, but advisories were skipped: %q", got.AdvisoryErr)
	}
	want := []string{host + ": unreadable answer for org.slf4j:slf4j-api", host + ": 401 Unauthorized (credentials missing)"}
	if len(got.Unanswered) != 2 || got.Unanswered[0].Err != want[0] || got.Unanswered[1].Err != want[1] {
		t.Errorf("unanswered = %+v, want errors %q", got.Unanswered, want)
	}

	info, err := a.Package(context.Background(), projects[0], "org.slf4j:slf4j-api")
	if err != nil || len(info.Unanswered) != 2 {
		t.Errorf("Package = %+v, %v; want both failed repositories unanswered", info.Unanswered, err)
	}
}

// A repository that answers with HTML alone is a failure at its host, not
// an artifact with no versions.
func TestHTMLRepositoryIsUnreadable(t *testing.T) {
	a, srv := failingRepos(t)
	host := strings.TrimPrefix(srv.URL, "http://")
	_, _, err := a.metadata(context.Background(), srv.URL+"/html/", "org.slf4j", "slf4j-api", nil)
	if err == nil || err.Error() != host+": unreadable answer for org.slf4j:slf4j-api" {
		t.Errorf("metadata error = %v", err)
	}
	for _, body := range []string{"", "<html><body/></html>", `<project/>`} {
		if _, err := parseMetadata([]byte(body)); err == nil {
			t.Errorf("parseMetadata(%q) read it as maven-metadata.xml", body)
		}
	}
}
