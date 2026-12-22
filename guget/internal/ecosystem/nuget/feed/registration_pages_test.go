package feed

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
)

// pagedRegistration serves a registration index for "paged" whose pages are
// not inlined, one version on each. fail maps a page number to the status it
// answers, page 2 after the others. Each page waits until as many pages as
// may be fetched at once have been asked for, or until a second has passed,
// and counts the most asked for at once.
func pagedRegistration(t *testing.T, pages int, fail map[int]int) (*NugetService, *atomic.Int32) {
	t.Helper()
	isolateCredentials(t)
	t.Cleanup(ForgetServiceIndexes)
	var inFlight, most atomic.Int32
	all := make(chan struct{})
	var asked atomic.Int32
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/index.json":
			fmt.Fprintf(w, `{"version":"3.0.0","resources":[{"@id":"%s/registration/","@type":"RegistrationsBaseUrl/3.6.0"}]}`, server.URL)
		case r.URL.Path == "/registration/paged/index.json":
			var items []string
			for i := 1; i <= pages; i++ {
				items = append(items, fmt.Sprintf(`{"@id":"%s/registration/paged/page/%d.json","lower":"%d.0.0","upper":"%d.0.0"}`, server.URL, i, i, i))
			}
			fmt.Fprintf(w, `{"items":[%s]}`, strings.Join(items, ","))
		case strings.HasPrefix(r.URL.Path, "/registration/paged/page/"):
			n := inFlight.Add(1)
			defer inFlight.Add(-1)
			for {
				m := most.Load()
				if n <= m || most.CompareAndSwap(m, n) {
					break
				}
			}
			if asked.Add(1) == int32(min(pages, maxPageFetches)) {
				close(all)
			}
			select {
			case <-all:
			case <-time.After(time.Second):
			}
			var page int
			fmt.Sscanf(strings.TrimPrefix(r.URL.Path, "/registration/paged/page/"), "%d.json", &page)
			if page == 2 {
				time.Sleep(50 * time.Millisecond)
			}
			if status := fail[page]; status != 0 {
				w.WriteHeader(status)
				return
			}
			fmt.Fprintf(w, `{"items":[{"catalogEntry":{"id":"Paged","version":"%d.0.0","published":"2024-0%d-01T00:00:00Z","dependencyGroups":[{"targetFramework":"net8.0"}]}}]}`, page, page)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	service, err := NewNugetServiceContext(context.Background(), nugetconfig.Source{Name: "feed", URL: server.URL + "/index.json"})
	if err != nil {
		t.Fatal(err)
	}
	return service, &most
}

// Pages the index does not inline are fetched together, and their versions
// come out as one fetch after another would give them.
func TestSearchExactFetchesPagesInParallel(t *testing.T) {
	service, most := pagedRegistration(t, 3, nil)
	info, err := service.SearchExactContext(context.Background(), "Paged")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range info.Versions {
		got = append(got, v.SemVer.String()+" "+v.Published.Format("2006-01-02")+" "+fmt.Sprint(len(v.Frameworks)))
	}
	want := []string{"3.0.0 2024-03-01 1", "2.0.0 2024-02-01 1", "1.0.0 2024-01-01 1"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("versions = %q, want %q", got, want)
	}
	if info.LatestVersion != "3.0.0" {
		t.Fatalf("latest = %s, want 3.0.0", info.LatestVersion)
	}
	if got := most.Load(); got != 3 {
		t.Fatalf("at most %d pages were asked for at once, want 3", got)
	}
}

// A failure names the first failing page in index order, whichever page
// answers first.
func TestSearchExactReportsFirstFailingPage(t *testing.T) {
	service, _ := pagedRegistration(t, 4, map[int]int{2: http.StatusGone, 4: http.StatusNotFound})
	_, err := service.SearchExactContext(context.Background(), "Paged")
	if err == nil || !strings.Contains(err.Error(), "fetching page ") || !strings.Contains(err.Error(), "/page/2.json") {
		t.Fatalf("err = %v, want page 2's failure", err)
	}
}

// Many pages are fetched at most maxPageFetches at a time.
func TestSearchExactBoundsPageFetches(t *testing.T) {
	service, most := pagedRegistration(t, maxPageFetches+4, nil)
	info, err := service.SearchExactContext(context.Background(), "Paged")
	if err != nil {
		t.Fatal(err)
	}
	if len(info.Versions) != maxPageFetches+4 {
		t.Fatalf("%d versions, want %d", len(info.Versions), maxPageFetches+4)
	}
	if got := most.Load(); got != maxPageFetches {
		t.Fatalf("at most %d pages were asked for at once, want %d", got, maxPageFetches)
	}
}
