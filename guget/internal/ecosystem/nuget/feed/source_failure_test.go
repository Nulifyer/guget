package feed

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/memhttp"
)

// isolateCredentials keeps credential providers and the user's NuGet
// configuration out of a test.
func isolateCredentials(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "NUGET_PLUGIN_PATHS", "NUGET_CREDENTIALPROVIDERS_PATH", "VSS_NUGET_EXTERNAL_FEED_ENDPOINTS"} {
		t.Setenv(key, home)
	}
}

// indexServer answers every service index request with status, counting
// them; with release set, each request waits for it first.
func indexServer(t *testing.T, status int, release chan struct{}) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if release != nil {
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(server.Close)
	return server, &hits
}

func indexClient(source nugetconfig.Source) *NugetService {
	return &NugetService{sourceURL: source.URL, sourceName: source.Name, client: newSourceHTTPClient(source, serviceIndexTimeout)}
}

// A failed service index read is kept for the rest of a run, so the
// audit's read after the metadata service's costs nothing; outside a run,
// a later read asks again, as a new handle after a reload does.
func TestFailedServiceIndexIsReadOnceInARun(t *testing.T) {
	isolateCredentials(t)
	server, hits := indexServer(t, http.StatusNotFound, nil)
	source := nugetconfig.Source{Name: "company", URL: server.URL + "/index.json"}
	ctx, _ := WithRun(context.Background())
	for range 3 {
		if _, err := readServiceIndex(ctx, indexClient(source), sourceKey(source)); err == nil {
			t.Fatal("a failing index was read")
		}
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("the run read the failing index %d times, want 1", got)
	}
	if _, err := readServiceIndex(context.Background(), indexClient(source), sourceKey(source)); err == nil || hits.Load() != 2 {
		t.Fatalf("a read outside the run did not ask again: %d requests, err %v", hits.Load(), err)
	}
}

// Readers that wait on one read get its failure; they do not each read
// the index again.
func TestConcurrentReadersShareAFailedRead(t *testing.T) {
	isolateCredentials(t)
	synctest.Test(t, testConcurrentReadersShareAFailedRead)
}

func testConcurrentReadersShareAFailedRead(t *testing.T) {
	release := make(chan struct{})
	var hits atomic.Int32
	client := memhttp.Client(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		<-release
		w.WriteHeader(http.StatusNotFound)
	})
	source := nugetconfig.Source{Name: "company", URL: memhttp.Host() + "/index.json"}
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = readServiceIndex(context.Background(), &NugetService{sourceURL: source.URL, sourceName: source.Name, client: client}, sourceKey(source))
		}()
	}
	synctest.Wait() // one reads, the others wait for it
	close(release)
	wg.Wait()
	for _, err := range errs {
		if err == nil {
			t.Fatal("a reader got an index from a failing source")
		}
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("%d requests for one failed read, want 1", got)
	}
}

// A 401 says whether guget sent credentials, so a refused password reads
// differently from a missing one.
func TestAuthFailureSaysWhetherCredentialsWereSent(t *testing.T) {
	isolateCredentials(t)
	ForgetServiceIndexes()
	server, _ := indexServer(t, http.StatusUnauthorized, nil)
	for _, test := range []struct {
		name, user, password, want string
	}{
		{"none", "", "", credentialsNone},
		{"refused", "user", "secret", credentialsSent},
	} {
		source := nugetconfig.Source{Name: "company-" + test.name, URL: server.URL + "/" + test.name + "/index.json", Username: test.user, Password: test.password}
		_, err := NewNugetServiceContext(context.Background(), source)
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: %v, want %q", test.name, err, test.want)
		}
	}
}

// An answer that is not a service index says so.
func TestNotAServiceIndexSaysSo(t *testing.T) {
	isolateCredentials(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("{not json"))
	}))
	defer server.Close()
	_, err := NewNugetServiceContext(context.Background(), nugetconfig.Source{Name: "company", URL: server.URL + "/index.json"})
	if !errors.Is(err, errNotServiceIndex) {
		t.Fatalf("err %v, want %v", err, errNotServiceIndex)
	}
}

// A run names the sources its context cut off, for the timeout message.
func TestRunNamesTheSourcesItCutOff(t *testing.T) {
	isolateCredentials(t)
	release := make(chan struct{})
	defer close(release)
	server, _ := indexServer(t, http.StatusOK, release)
	ctx, run := WithRun(context.Background())
	ctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := NewNugetServiceContext(ctx, nugetconfig.Source{Name: "company", URL: server.URL + "/index.json"}); err == nil {
		t.Fatal("a silent source answered")
	}
	if got := run.Waiting(); !slices.Equal(got, []string{"company"}) {
		t.Fatalf("waiting for %q, want company", got)
	}
	if again, same := WithRun(ctx); RunOf(again) != run || same != run {
		t.Fatal("a context with a run got another")
	}
}

// A source that cannot be reached is named in a search failure, and a
// lookup keeps the reason.
func TestUnreachableSourceIsNamed(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	source := nugetconfig.Source{Name: "company", URL: server.URL + "/index.json"}
	service, err := NewDeferredNugetService(source, []nugetconfig.Source{source})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.SearchExactContext(context.Background(), "Acme.Widgets"); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("lookup: %v", err)
	}
	_, err = service.SearchProgressContext(context.Background(), "Acme", SearchOptions{Take: 5}, nil)
	var named *SourceError
	if !errors.As(err, &named) || named.Source != "company" {
		t.Fatalf("search: %v", err)
	}
}

// A package no answering source has, while another failed, is that
// source's failure.
func TestFailedSourceIsThePackagesAnswer(t *testing.T) {
	err := failedSourcesError([]SourceFailure{{Source: "company", Err: errors.New("HTTP 500")}})
	if !strings.HasPrefix(err.Error(), "source company failed: ") {
		t.Fatalf("one source: %v", err)
	}
	err = failedSourcesError([]SourceFailure{{Source: "company", Err: errors.New("x")}, {Source: "tools", Err: errors.New("y")}})
	if !strings.HasPrefix(err.Error(), "sources company, tools failed: ") {
		t.Fatalf("two sources: %v", err)
	}
}
