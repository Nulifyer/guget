package npm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/fetch"
)

// The bulk advisory endpoint answers each package on its own, so clients of
// one command ask about a package and its versions once.
func TestAdvisoriesAskEachPackageOnceInACommand(t *testing.T) {
	var mu sync.Mutex
	var asked [][]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string][]string
		json.NewDecoder(r.Body).Decode(&body)
		var names []string
		out := map[string][]bulkAdvisory{}
		for name := range body {
			names = append(names, name)
			if name == "bad" {
				out[name] = []bulkAdvisory{{Title: "bad " + body[name][0], VulnerableVersions: "<2"}}
			}
		}
		slices.Sort(names)
		mu.Lock()
		asked = append(asked, names)
		mu.Unlock()
		json.NewEncoder(w).Encode(out)
	}))
	defer srv.Close()
	ctx := fetch.WithMemo(context.Background(), fetch.NewMemo())
	ask := func(versions map[string][]string) map[string][]bulkAdvisory {
		t.Helper()
		got, err := newRegistryClient(Options{Home: t.TempDir(), Env: func(string) string { return "" }}).advisories(ctx, srv.URL+"/", "", versions)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	ask(map[string][]string{"bad": {"1.0.0"}, "good": {"1.0.0"}})
	got := ask(map[string][]string{"bad": {"1.0.0"}, "good": {"1.0.0"}, "new": {"1.0.0"}})
	if len(got["bad"]) != 1 || got["bad"][0].Title != "bad 1.0.0" || len(got["good"]) != 0 {
		t.Fatalf("kept answers: %+v", got)
	}
	ask(map[string][]string{"bad": {"1.0.0", "1.5.0"}})
	want := [][]string{{"bad", "good"}, {"new"}, {"bad"}}
	if !slices.EqualFunc(asked, want, slices.Equal[[]string]) {
		t.Fatalf("asked %v, want %v", asked, want)
	}
}
