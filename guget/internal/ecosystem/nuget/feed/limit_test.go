package feed

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/memhttp"
)

// Many packages with many pages each, asked at once, keep at most
// maxSourceRequests requests in flight to their source.
func TestSourceRequestsAreBounded(t *testing.T) {
	isolateCredentials(t)
	t.Cleanup(ForgetServiceIndexes)
	const packages, pages = 16, maxPageFetches
	var inFlight, most, asked atomic.Int32
	full := make(chan struct{})
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/index.json" {
			fmt.Fprintf(w, `{"version":"3.0.0","resources":[{"@id":"%s/registration/","@type":"RegistrationsBaseUrl/3.6.0"}]}`, server.URL)
			return
		}
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		for {
			m := most.Load()
			if n <= m || most.CompareAndSwap(m, n) {
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
		var id string
		var page int
		rest := strings.TrimPrefix(r.URL.Path, "/registration/")
		if _, err := fmt.Sscanf(strings.ReplaceAll(rest, "/", " "), "%s page %d.json", &id, &page); err == nil {
			// The first pages wait for a full set in flight.
			if asked.Add(1) == maxSourceRequests {
				close(full)
			}
			select {
			case <-full:
			case <-time.After(30 * time.Second): // only so that a bug cannot hang the test
			}
			fmt.Fprintf(w, `{"items":[{"catalogEntry":{"id":%q,"version":"%d.0.0"}}]}`, id, page)
			return
		}
		id = strings.TrimSuffix(rest, "/index.json")
		var items []string
		for i := 1; i <= pages; i++ {
			items = append(items, fmt.Sprintf(`{"@id":"%s/registration/%s/page/%d.json","lower":"%d.0.0","upper":"%d.0.0"}`, server.URL, id, i, i, i))
		}
		fmt.Fprintf(w, `{"items":[%s]}`, strings.Join(items, ","))
	}))
	t.Cleanup(server.Close)
	service, err := NewNugetServiceContext(context.Background(), nugetconfig.Source{Name: "feed", URL: server.URL + "/index.json"})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range packages {
		wg.Add(1)
		go func() {
			defer wg.Done()
			info, err := service.SearchExactContext(context.Background(), fmt.Sprintf("pkg%d", i))
			if err != nil {
				t.Error(err)
			} else if len(info.Versions) != pages {
				t.Errorf("pkg%d: %d versions, want %d", i, len(info.Versions), pages)
			}
		}()
	}
	wg.Wait()
	if got := most.Load(); got != maxSourceRequests {
		t.Fatalf("at most %d requests were in flight at once, want %d", got, maxSourceRequests)
	}
}

// Requests in the background take a third of a source's slots, so that one of
// the user's goes ahead of any number of them.
func TestBackgroundRequestsLeaveRoom(t *testing.T) {
	isolateCredentials(t)
	synctest.Test(t, func(t *testing.T) {
		var held atomic.Int32
		client := memhttp.Client(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/background" {
				held.Add(1)
				<-r.Context().Done()
				return
			}
			fmt.Fprint(w, `{}`)
		})
		service := NewServiceWithEndpoints(Endpoints{SourceName: "feed", SourceURL: memhttp.Host(), Client: client})
		ctx, cancel := context.WithCancel(ecosystem.WithBackground(context.Background()))
		var wg sync.WaitGroup
		for range 3 * maxSourceRequests {
			wg.Go(func() {
				var out struct{}
				if err := service.getJSONContext(ctx, "https://feed.example/background", &out); err == nil {
					t.Error("a held request was answered")
				}
			})
		}
		synctest.Wait()
		if got := held.Load(); got != maxBackgroundRequests {
			t.Errorf("%d background requests in flight, want %d", got, maxBackgroundRequests)
		}
		var out struct{}
		if err := service.getJSONContext(context.Background(), "https://feed.example/user", &out); err != nil {
			t.Error(err)
		}
		cancel()
		wg.Wait()
	})
}

// A 429's Retry-After sets the wait before the retry, in place of the
// usual half second or more.
func TestRetryAfterIsHonoured(t *testing.T) {
	isolateCredentials(t)
	synctest.Test(t, testRetryAfterIsHonoured)
}

func testRetryAfterIsHonoured(t *testing.T) {
	var calls atomic.Int32
	client := memhttp.Client(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		fmt.Fprint(w, `{}`)
	})
	service := NewServiceWithEndpoints(Endpoints{SourceName: "feed", SourceURL: memhttp.Host(), Client: client})
	start := time.Now()
	var out struct{}
	if err := service.getJSONContext(context.Background(), "https://feed.example/x", &out); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 || time.Since(start) != 0 {
		t.Fatalf("%d calls in %s, want a retry at once", calls.Load(), time.Since(start))
	}
}

func TestRetryAfterParsing(t *testing.T) {
	for _, c := range []struct {
		status int
		header string
		want   time.Duration
		ok     bool
	}{
		{http.StatusTooManyRequests, "3", 3 * time.Second, true},
		{http.StatusServiceUnavailable, " 2 ", 2 * time.Second, true},
		{http.StatusTooManyRequests, "600", maxRetryAfter, true},
		{http.StatusTooManyRequests, "-5", 0, true},
		{http.StatusTooManyRequests, time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat), 0, true},
		{http.StatusTooManyRequests, time.Now().Add(time.Hour).UTC().Format(http.TimeFormat), maxRetryAfter, true},
		{http.StatusTooManyRequests, "soon", 0, false},
		{http.StatusTooManyRequests, "", 0, false},
		{http.StatusBadGateway, "3", 0, false},
	} {
		resp := &http.Response{StatusCode: c.status, Header: http.Header{}}
		resp.Header.Set("Retry-After", c.header)
		got, ok := retryAfter(resp)
		if got != c.want || ok != c.ok {
			t.Errorf("%d %q: %v %v, want %v %v", c.status, c.header, got, ok, c.want, c.ok)
		}
	}
}
