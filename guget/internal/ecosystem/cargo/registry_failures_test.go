package cargo

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

// A registry that answers a crate's index file with something other than
// index lines (a login page, a captive portal) gave no answer: the crate
// reads as failed at that host, never as a crate with no versions. Other
// failures name the host too, and a 401 says whether credentials went out.
func TestIndexFailuresNameTheHost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/" + indexPath("corp-a"):
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<!doctype html>\n<html><body>Sign in</body></html>\n"))
		case "/" + indexPath("corp-b"):
			http.Error(w, "down", http.StatusInternalServerError)
		case "/config.json":
			http.NotFound(w, r)
		default:
			http.Error(w, "who are you", http.StatusUnauthorized)
		}
	}))
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")
	a := newTestAdapter(t, Options{OSV: osv.New(osv.Options{API: fakeOSV(t, nil, false).URL})})
	writeUserCargoConfig(t, a, "[registries.corp]\nindex = \"sparse+"+srv.URL+"/\"\n")
	root := writeTree(t, map[string]string{
		"Cargo.toml": pkg + "[dependencies]\ncorp-a = { version = \"1\", registry = \"corp\" }\ncorp-b = { version = \"1\", registry = \"corp\" }\ncorp-c = { version = \"1\", registry = \"corp\" }\n",
		"Cargo.lock": "version = 4\n",
	})
	projects, _ := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
	got := ecosystem.AssessAll(context.Background(), a, projects)[0]
	for i, want := range []string{
		host + ": unreadable answer for corp-a",
		host + ": 500 Internal Server Error",
		host + ": 401 Unauthorized (credentials missing)",
	} {
		if got[i].Err != want || len(got[i].Versions) != 0 {
			t.Errorf("%s: err %q versions %v, want %q", projects[0].Dependencies[i].Name, got[i].Err, got[i].Versions, want)
		}
	}
}

func TestParseIndexFileWithoutEntries(t *testing.T) {
	for _, body := range []string{"", "\n", "<html>\n<body>Sign in</body>\n</html>\n", "{\"not\":\"an entry\"}\n"} {
		if _, err := parseIndexFile(strings.NewReader(body)); err == nil {
			t.Errorf("parseIndexFile(%q) read it as an index file", body)
		}
	}
	got, err := parseIndexFile(strings.NewReader("<html>\n" + `{"name":"x","vers":"1.0.0","deps":[]}` + "\n"))
	if err != nil || len(got) != 1 {
		t.Errorf("one readable line among unreadable ones: %v, %v", got, err)
	}
}
