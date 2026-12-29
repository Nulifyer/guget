// Package osvtest is a stand-in for OSV that answers for whole packages, for
// the tests of adapters that mark versions.
package osvtest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

// Fake answers v1/query with its records and logs every request it gets.
type Fake struct {
	Client  *osv.Client
	mu      sync.Mutex
	records []string
	down    bool
	asked   []string
}

// New serves records, each an OSV record as JSON, whichever package is asked
// about; the client leaves out those of other packages.
func New(t *testing.T, records ...string) *Fake {
	t.Helper()
	f := &Fake{records: records}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	f.Client = osv.New(osv.Options{API: srv.URL})
	return f
}

// Down is a service that answers every request with an error.
func Down(t *testing.T) *Fake {
	t.Helper()
	f := New(t)
	f.down = true
	return f
}

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var query struct {
		Package struct{ Ecosystem, Name string } `json:"package"`
	}
	json.Unmarshal(body, &query)
	entry := query.Package.Ecosystem + ":" + query.Package.Name
	if r.URL.Path != "/v1/query" || strings.Contains(string(body), `"version"`) {
		entry = r.URL.Path + " " + string(body)
	}
	f.mu.Lock()
	f.asked = append(f.asked, entry)
	f.mu.Unlock()
	if f.down {
		http.Error(w, "down", http.StatusNotImplemented)
		return
	}
	fmt.Fprintf(w, `{"vulns":[%s]}`, strings.Join(f.records, ","))
}

// Asked is what the requests so far were about, as "Go:example.com/lib", or
// for a request other than one about a whole package, its path and body.
func (f *Fake) Asked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asked)
}

// Record is a high-severity record for name's versions from introduced, or
// from the first for "0", up to fixed.
func Record(id, eco, name, introduced, fixed string) string {
	return fmt.Sprintf(`{"id":%q,"summary":"Bad thing","database_specific":{"severity":"HIGH"},"affected":[{"package":{"ecosystem":%q,"name":%q},
		"ranges":[{"type":"ECOSYSTEM","events":[{"introduced":%q},{"fixed":%q}]}]}]}`, id, eco, name, introduced, fixed)
}

// Informational is a RustSec notice about every version of name.
func Informational(id, eco, name string) string {
	return fmt.Sprintf(`{"id":%q,"affected":[{"package":{"ecosystem":%q,"name":%q},"ranges":[{"type":"SEMVER","events":[{"introduced":"0.0.0-0"}]}],
		"database_specific":{"informational":"unmaintained"}}]}`, id, eco, name)
}

// Marks writes versions with their marks: "2.0✗ 1.5✓ 1.0▲".
func Marks(versions []ecosystem.PublishedVersion) string {
	var out []string
	for _, v := range versions {
		s := v.Version
		if len(v.Advisories) > 0 {
			s += "▲"
		}
		switch v.Compat {
		case ecosystem.Incompatible:
			s += "✗"
		case ecosystem.Compatible:
			s += "✓"
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}

// Reason is the Reason of version in versions.
func Reason(versions []ecosystem.PublishedVersion, version string) string {
	for _, v := range versions {
		if v.Version == version {
			return v.Reason
		}
	}
	return ""
}
