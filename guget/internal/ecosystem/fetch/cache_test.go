package fetch

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestCacheSharesOneLoadAmongConcurrentCallers(t *testing.T) {
	synctest.Test(t, testCacheSharesOneLoad)
}

func testCacheSharesOneLoad(t *testing.T) {
	c := NewCache[int](time.Minute)
	var loads atomic.Int32
	release := make(chan struct{})
	var wg sync.WaitGroup
	results := make([]int, 20)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, err := c.Get(context.Background(), "k", func(context.Context, *int) (int, error) {
				loads.Add(1)
				<-release
				return 42, nil
			})
			if err != nil {
				t.Error(err)
			}
			results[i] = v
		}()
	}
	synctest.Wait() // one loads, the rest wait for it
	close(release)
	wg.Wait()
	if loads.Load() != 1 {
		t.Errorf("loads = %d, want 1", loads.Load())
	}
	for i, v := range results {
		if v != 42 {
			t.Errorf("caller %d got %d", i, v)
		}
	}
}

func TestCacheNeverKeepsFailures(t *testing.T) {
	c := NewCache[string](time.Minute)
	calls := 0
	load := func(context.Context, *string) (string, error) {
		calls++
		if calls == 1 {
			return "", errors.New("boom")
		}
		return "fine", nil
	}
	if _, err := c.Get(context.Background(), "k", load); err == nil {
		t.Fatal("first load should fail")
	}
	if _, ok := c.Peek("k"); ok {
		t.Error("a failure is visible to Peek")
	}
	if v, err := c.Get(context.Background(), "k", load); err != nil || v != "fine" {
		t.Errorf("second Get = %q, %v; the failure was kept", v, err)
	}
	if v, err := c.Get(context.Background(), "k", load); v != "fine" || err != nil || calls != 2 {
		t.Errorf("third Get = %q, %v after %d loads; the success was not kept", v, err, calls)
	}
}

func TestCacheKeepsOnlyErrorsKeepAllows(t *testing.T) {
	notFound := errors.New("not found")
	c := NewCache[string](time.Minute)
	c.Keep = func(err error) bool { return errors.Is(err, notFound) }
	calls := 0
	load := func(context.Context, *string) (string, error) { calls++; return "", notFound }
	c.Get(context.Background(), "k", load)
	if _, err := c.Get(context.Background(), "k", load); !errors.Is(err, notFound) || calls != 1 {
		t.Errorf("kept error: %v after %d loads", err, calls)
	}
	// A context error is never kept, even if Keep would say yes.
	c.Keep = func(error) bool { return true }
	cancelled := 0
	c.Get(context.Background(), "c", func(context.Context, *string) (string, error) { cancelled++; return "", context.Canceled })
	c.Get(context.Background(), "c", func(context.Context, *string) (string, error) { cancelled++; return "ok", nil })
	if cancelled != 2 {
		t.Errorf("a cancelled load was kept")
	}
}

func TestCacheExpiresAndHandsTheStaleValueToTheLoad(t *testing.T) {
	now := time.Now()
	c := NewCache[string](time.Minute)
	c.Now = func() time.Time { return now }
	var stales []*string
	load := func(_ context.Context, stale *string) (string, error) {
		stales = append(stales, stale)
		return "v" + string(rune('0'+len(stales))), nil
	}
	c.Get(context.Background(), "k", load)
	c.Get(context.Background(), "k", load)
	if len(stales) != 1 || stales[0] != nil {
		t.Fatalf("fresh value reloaded: %v", stales)
	}
	now = now.Add(2 * time.Minute)
	if v, _ := c.Get(context.Background(), "k", load); v != "v2" {
		t.Errorf("expired Get = %q", v)
	}
	if len(stales) != 2 || stales[1] == nil || *stales[1] != "v1" {
		t.Errorf("stale value not passed: %v", stales)
	}
}

func TestCacheZeroTTLKeepsForever(t *testing.T) {
	now := time.Now()
	c := NewCache[int](0)
	c.Now = func() time.Time { return now }
	calls := 0
	load := func(context.Context, *int) (int, error) { calls++; return calls, nil }
	c.Get(context.Background(), "k", load)
	now = now.Add(1000 * time.Hour)
	if v, _ := c.Get(context.Background(), "k", load); v != 1 {
		t.Errorf("Get = %d", v)
	}
}

func TestCacheWaiterReloadsWhenTheLeaderIsCancelled(t *testing.T) {
	synctest.Test(t, testCacheWaiterReloads)
}

func testCacheWaiterReloads(t *testing.T) {
	c := NewCache[string](time.Minute)
	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	started := make(chan struct{})
	leaderDone := make(chan error)
	go func() {
		_, err := c.Get(leaderCtx, "k", func(ctx context.Context, _ *string) (string, error) {
			close(started)
			<-ctx.Done()
			return "", ctx.Err()
		})
		leaderDone <- err
	}()
	<-started
	waiterDone := make(chan string)
	go func() {
		v, err := c.Get(context.Background(), "k", func(context.Context, *string) (string, error) { return "mine", nil })
		if err != nil {
			t.Error(err)
		}
		waiterDone <- v
	}()
	synctest.Wait() // the waiter joins the leader's load
	cancelLeader()
	if err := <-leaderDone; !errors.Is(err, context.Canceled) {
		t.Errorf("leader err = %v", err)
	}
	if v := <-waiterDone; v != "mine" {
		t.Errorf("waiter got %q; a cancelled leader's error leaked to it", v)
	}
}

func TestCacheWaiterHonoursItsOwnContext(t *testing.T) {
	c := NewCache[string](time.Minute)
	release := make(chan struct{})
	defer close(release)
	started := make(chan struct{})
	go c.Get(context.Background(), "k", func(context.Context, *string) (string, error) {
		close(started)
		<-release
		return "late", nil
	})
	<-started
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := c.Get(ctx, "k", nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v", err)
	}
}

func TestCacheReleasesWaitersWhenALoadPanics(t *testing.T) {
	c := NewCache[int](time.Minute)
	func() {
		defer func() { recover() }()
		c.Get(context.Background(), "k", func(context.Context, *int) (int, error) { panic("bad") })
	}()
	if v, err := c.Get(context.Background(), "k", func(context.Context, *int) (int, error) { return 7, nil }); err != nil || v != 7 {
		t.Errorf("after a panic: %d, %v", v, err)
	}
}

func TestCacheReset(t *testing.T) {
	c := NewCache[int](time.Minute)
	calls := 0
	load := func(context.Context, *int) (int, error) { calls++; return calls, nil }
	c.Get(context.Background(), "k", load)
	c.Reset()
	if v, _ := c.Get(context.Background(), "k", load); v != 2 {
		t.Errorf("after Reset = %d", v)
	}
}

// TestGetEvictsFailedFetches is the end-to-end case: a registry that fails,
// then recovers, is asked again; a success is then served from the cache.
func TestGetEvictsFailedFetches(t *testing.T) {
	var calls atomic.Int32
	var fail atomic.Bool
	fail.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if fail.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, "doc")
	}))
	defer srv.Close()
	client, _ := fastClient(t, Options{HTTP: srv.Client(), MaxAttempts: 2})
	cache := NewCache[string](time.Minute)
	decode := func(r *Response) (string, error) { return string(r.Body), nil }
	req := Request{URL: srv.URL + "/pkg"}
	if _, err := Get(context.Background(), client, cache, req, decode); StatusCode(err) != 503 {
		t.Fatalf("err = %v", err)
	}
	fail.Store(false)
	if v, err := Get(context.Background(), client, cache, req, decode); err != nil || v != "doc" {
		t.Fatalf("after recovery = %q, %v", v, err)
	}
	before := calls.Load()
	if v, _ := Get(context.Background(), client, cache, req, decode); v != "doc" || calls.Load() != before {
		t.Errorf("cached success was fetched again")
	}
	// A decode failure is not kept either.
	bad := Request{URL: srv.URL + "/bad"}
	n := 0
	decodeOnce := func(r *Response) (string, error) {
		n++
		if n == 1 {
			return "", errors.New("garbled")
		}
		return "ok", nil
	}
	Get(context.Background(), client, cache, bad, decodeOnce)
	if v, err := Get(context.Background(), client, cache, bad, decodeOnce); err != nil || v != "ok" {
		t.Errorf("decode failure was kept: %q, %v", v, err)
	}
	// A different credential is a different entry.
	authed := req
	authed.Auth = "Bearer x"
	before = calls.Load()
	Get(context.Background(), client, cache, authed, decode)
	if calls.Load() != before+1 {
		t.Error("a document fetched without credentials answered a request with them")
	}
}
