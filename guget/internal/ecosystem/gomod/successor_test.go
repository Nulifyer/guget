package gomod

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

// A successor probe the proxy is slow to answer, as proxy.golang.org is the
// first time it is asked for a path that does not exist, does not hold the
// row: the row comes without it, and the next assessment has it.
func TestSlowSuccessorProbeDoesNotHoldTheRow(t *testing.T) {
	defer func(w time.Duration) { successorWait = w }(successorWait)
	successorWait = 50 * time.Millisecond

	release := make(chan struct{})
	proxy := &fakeProxy{t: t, modules: proxyModules, hits: map[string]int{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/github.com/acme/lib/v2/@latest" {
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	var seen []string
	osvSrv := fakeOSV(t, nil, nil, &seen)
	dir := writeTree(t, map[string]string{"app/go.mod": "module example.com/app\n\ngo 1.22\n\nrequire github.com/acme/lib v1.2.0\n"})
	a := New(Options{
		HTTP: mirror(srv),
		Env:  envOf(nil),
		OSV:  osv.New(osv.Options{HTTP: osvSrv.Client(), API: osvSrv.URL}),
	})
	projects, warnings := a.Load(dir, []string{filepath.Join(dir, "app", "go.mod")})
	if len(warnings) != 0 {
		t.Fatal(warnings)
	}

	start := time.Now()
	first := ecosystem.AssessAll(context.Background(), a, projects)[0][0]
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("first assessment took %s", elapsed)
	}
	if first.Err != "" || first.Successor != "" {
		t.Fatalf("first assessment: Err %q, Successor %q; want the row without a successor", first.Err, first.Successor)
	}
	if latestFor("v1.2.0", first) == "" {
		t.Errorf("first assessment has no versions: %+v", first.Versions)
	}

	// The probe started then finishes once the proxy answers.
	close(release)
	successorWait = 5 * time.Second
	second := ecosystem.AssessAll(context.Background(), a, projects)[0][0]
	if want := "github.com/acme/lib/v3 v3.0.0"; second.Successor != want {
		t.Errorf("second assessment Successor = %q, want %q", second.Successor, want)
	}
	if n := proxy.hit("/github.com/acme/lib/v2/@latest"); n != 1 {
		t.Errorf("/v2/@latest asked %d times, want once", n)
	}
}
