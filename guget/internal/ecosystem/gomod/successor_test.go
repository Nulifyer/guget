package gomod

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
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

// A caller that runs Followups gets the row at once, without waiting for
// the successor probe at all, and Followups then delivers the successor
// once the proxy answers.
func TestFollowupsDeliverTheSuccessor(t *testing.T) {
	defer func(w time.Duration) { successorWait = w }(successorWait)
	successorWait = time.Hour // Assess must not wait when followed up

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
	dir := writeTree(t, map[string]string{"app/go.mod": "module example.com/app\n\ngo 1.22\n\nrequire (\n\tgithub.com/acme/lib v1.2.0\n\tgithub.com/old/thing v0.1.0\n)\n"})
	a := New(Options{
		HTTP: mirror(srv),
		Env:  envOf(nil),
		OSV:  osv.New(osv.Options{HTTP: osvSrv.Client(), API: osvSrv.URL}),
	})
	projects, warnings := a.Load(dir, []string{filepath.Join(dir, "app", "go.mod")})
	if len(warnings) != 0 {
		t.Fatal(warnings)
	}

	ctx := ecosystem.WithFollowups(context.Background())
	done := make(chan [][]ecosystem.Assessment, 1)
	go func() { done <- ecosystem.AssessAll(ctx, a, projects) }()
	var results [][]ecosystem.Assessment
	select {
	case results = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Assess waited for the successor probe")
	}
	lib := slices.IndexFunc(projects[0].Dependencies, func(d ecosystem.Dependency) bool { return d.Name == "github.com/acme/lib" })
	if got := results[0][lib]; got.Err != "" || got.Successor != "" {
		t.Fatalf("Assess: Err %q, Successor %q; want the row without a successor", got.Err, got.Successor)
	}

	close(release)
	type detail struct {
		dep int
		d   ecosystem.Detail
	}
	var got []detail
	a.Followups(context.Background(), projects, results, func(project, dep int, d ecosystem.Detail) {
		got = append(got, detail{dep, d})
	})
	// /v2 may show first, as the probe finds it; /v3 is the last word.
	want := detail{lib, ecosystem.Detail{Successor: "github.com/acme/lib/v3 v3.0.0"}}
	if len(got) == 0 || got[len(got)-1] != want || len(got) > 2 {
		t.Errorf("Followups emitted %+v, want %+v last", got, want)
	}
}

// A newer major found first shows before the probe asks whether there is
// one newer still: acme/lib/v2 shows while the proxy holds the /v3 probe,
// and /v3 replaces it once the proxy answers.
func TestFollowupsShowEachNewerMajorAsFound(t *testing.T) {
	release := make(chan struct{})
	proxy := &fakeProxy{t: t, modules: proxyModules, hits: map[string]int{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/github.com/acme/lib/v3/@latest" {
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
	projects, _ := a.Load(dir, []string{filepath.Join(dir, "app", "go.mod")})
	results := ecosystem.AssessAll(ecosystem.WithFollowups(context.Background()), a, projects)
	if results[0][0].Err != "" || results[0][0].Successor != "" {
		t.Fatalf("Assess: %+v", results[0][0])
	}

	shown := make(chan string, 4)
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.Followups(context.Background(), projects, results, func(_, _ int, d ecosystem.Detail) { shown <- d.Successor })
	}()
	expect := func(want string) {
		t.Helper()
		select {
		case got := <-shown:
			if got != want {
				t.Fatalf("shown %q, want %q", got, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%q never shown", want)
		}
	}
	expect("github.com/acme/lib/v2 v2.3.1")
	close(release)
	expect("github.com/acme/lib/v3 v3.0.0")
	<-done
}
