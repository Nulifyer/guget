package nuget

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/memhttp"
)

// flightFeed serves "Shared" from a registration index that waits for
// release, answering status (200 for the package), and counts the requests
// for it. hit receives each one as it arrives.
func flightFeed(t *testing.T, status int) (services []*feed.NugetService, hits *atomic.Int32, hit chan struct{}, release chan struct{}) {
	t.Helper()
	hits = new(atomic.Int32)
	hit = make(chan struct{}, 16)
	release = make(chan struct{})
	client := memhttp.Client(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/registration/shared/index.json":
			hits.Add(1)
			hit <- struct{}{}
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			if status != http.StatusOK {
				w.WriteHeader(status)
				return
			}
			fmt.Fprint(w, `{"items":[{"items":[{"catalogEntry":{"id":"Shared","version":"1.0.0"}},{"catalogEntry":{"id":"Shared","version":"2.0.0"}}]}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	host := memhttp.Host()
	service := feed.NewServiceWithEndpoints(feed.Endpoints{SourceName: "feed", SourceURL: host + "/index.json", RegBase: host + "/registration/", Client: client})
	return []*feed.NugetService{service}, hits, hit, release
}

var workspaceScope = []int{nugetconfig.WorkspaceScope}

func waitHit(t *testing.T, hit chan struct{}) {
	t.Helper()
	select {
	case <-hit:
	case <-time.After(5 * time.Second):
		t.Fatal("the feed was not asked")
	}
}

// Calls for a package another call is fetching share its fetch and get the
// same answer.
func TestScopedMetadataSharesAFetchOnItsWay(t *testing.T) {
	synctest.Test(t, testScopedMetadataSharesAFetchOnItsWay)
}

func testScopedMetadataSharesAFetchOnItsWay(t *testing.T) {
	services, hits, hit, release := flightFeed(t, http.StatusOK)
	a := &Adapter{}
	const callers = 4
	results := make([]map[int]feed.PackageMetadata, callers)
	var wg sync.WaitGroup
	start := func(i int) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = a.scopedMetadata(context.Background(), services, nil, "Shared", workspaceScope, nil)
		}()
	}
	start(0)
	waitHit(t, hit)
	for i := 1; i < callers; i++ {
		start(i)
	}
	synctest.Wait() // the later calls wait for the fetch
	close(release)
	wg.Wait()
	if got := hits.Load(); got != 1 {
		t.Fatalf("the registration index was fetched %d times, want 1", got)
	}
	for i, result := range results {
		info := result[nugetconfig.WorkspaceScope].Info
		if info == nil || info.LatestVersion != "2.0.0" || len(info.Versions) != 2 {
			t.Fatalf("caller %d got %+v", i, result[nugetconfig.WorkspaceScope])
		}
		if info != results[0][nugetconfig.WorkspaceScope].Info {
			t.Fatalf("caller %d got a different answer", i)
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.flights) != 0 {
		t.Fatalf("%d flights left", len(a.flights))
	}
}

// A call waiting for a fetch whose own context ends fetches for itself.
func TestScopedMetadataRefetchesWhenTheFetchItWaitsForEnds(t *testing.T) {
	synctest.Test(t, testScopedMetadataRefetchesWhenTheFetchItWaitsForEnds)
}

func testScopedMetadataRefetchesWhenTheFetchItWaitsForEnds(t *testing.T) {
	services, hits, hit, release := flightFeed(t, http.StatusOK)
	a := &Adapter{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.scopedMetadata(ctx, services, nil, "Shared", workspaceScope, nil)
	}()
	waitHit(t, hit)
	result := make(chan map[int]feed.PackageMetadata, 1)
	go func() {
		result <- a.scopedMetadata(context.Background(), services, nil, "Shared", workspaceScope, nil)
	}()
	synctest.Wait() // the later calls wait for the fetch
	cancel()
	<-done
	waitHit(t, hit)
	close(release)
	got := <-result
	if info := got[nugetconfig.WorkspaceScope].Info; info == nil || info.LatestVersion != "2.0.0" {
		t.Fatalf("the waiting call got %+v", got[nugetconfig.WorkspaceScope])
	}
	if n := hits.Load(); n != 2 {
		t.Fatalf("the registration index was fetched %d times, want 2", n)
	}
}

// Calls waiting for a fetch that fails share the failure; it is not kept,
// so a later call asks again.
func TestScopedMetadataSharesAFailureWithoutKeepingIt(t *testing.T) {
	synctest.Test(t, testScopedMetadataSharesAFailureWithoutKeepingIt)
}

func testScopedMetadataSharesAFailureWithoutKeepingIt(t *testing.T) {
	services, hits, hit, release := flightFeed(t, http.StatusGone)
	a := &Adapter{}
	results := make([]map[int]feed.PackageMetadata, 2)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		results[0] = a.scopedMetadata(context.Background(), services, nil, "Shared", workspaceScope, nil)
	}()
	waitHit(t, hit)
	wg.Add(1)
	go func() {
		defer wg.Done()
		results[1] = a.scopedMetadata(context.Background(), services, nil, "Shared", workspaceScope, nil)
	}()
	synctest.Wait() // the later calls wait for the fetch
	close(release)
	wg.Wait()
	if n := hits.Load(); n != 1 {
		t.Fatalf("the registration index was fetched %d times, want 1", n)
	}
	for i, result := range results {
		if metadata := result[nugetconfig.WorkspaceScope]; metadata.Info != nil || metadata.Err == nil {
			t.Fatalf("caller %d got %+v, want the failure", i, metadata)
		}
	}
	a.scopedMetadata(context.Background(), services, nil, "Shared", workspaceScope, nil)
	if n := hits.Load(); n != 2 {
		t.Fatalf("after the failure the index was fetched %d times, want 2", n)
	}
}
