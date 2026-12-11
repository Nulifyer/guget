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

// A caller without Followups (the CLI) shows no successor, so Assess does
// not ask the proxy for newer majors: proxy.golang.org can take half a
// minute to say a path does not exist.
func TestAssessWithoutFollowupsAsksNoNewerMajor(t *testing.T) {
	proxy, srv := newFakeProxy(t, proxyModules)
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
	got := ecosystem.AssessAll(context.Background(), a, projects)[0][0]
	if got.Err != "" || got.Successor != "" || latestFor("v1.2.0", got) == "" {
		t.Fatalf("Err %q, Successor %q, Versions %+v; want the row without a successor", got.Err, got.Successor, got.Versions)
	}
	time.Sleep(50 * time.Millisecond) // a stray background probe would have asked by now
	if n := proxy.hit("/github.com/acme/lib/v2/@latest"); n != 0 {
		t.Errorf("/v2/@latest asked %d times, want never", n)
	}
}

// A caller that runs Followups gets the row at once, without waiting for
// the successor probe at all, and Followups then delivers the successor
// once the proxy answers.
func TestFollowupsDeliverTheSuccessor(t *testing.T) {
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
