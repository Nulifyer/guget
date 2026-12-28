package fetch

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/memhttp"
)

// fastClient retries without real waits and records each wait asked for.
func fastClient(t *testing.T, opts Options) (*Client, *[]time.Duration) {
	t.Helper()
	c := New(opts)
	var mu sync.Mutex
	waits := []time.Duration{}
	c.wait = func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		waits = append(waits, d)
		mu.Unlock()
		return ctx.Err()
	}
	return c, &waits
}

// statusServer answers with the given statuses in turn, then 200 "ok".
func statusServer(t *testing.T, statuses ...int) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(calls.Add(1))
		mu.Lock()
		defer mu.Unlock()
		if n <= len(statuses) {
			w.WriteHeader(statuses[n-1])
			return
		}
		io.WriteString(w, "ok")
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestUserAgentAuthAndHeaders(t *testing.T) {
	var got http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		io.WriteString(w, "ok")
	}))
	defer srv.Close()
	c := New(Options{HTTP: srv.Client()})
	resp, err := c.Do(context.Background(), Request{URL: srv.URL, Auth: "Bearer t0k", Header: http.Header{"Accept": {"application/json"}}})
	if err != nil || string(resp.Body) != "ok" || resp.StatusCode != 200 {
		t.Fatalf("Do = %+v, %v", resp, err)
	}
	if got.Get("User-Agent") != ecosystem.UserAgent || got.Get("Authorization") != "Bearer t0k" || got.Get("Accept") != "application/json" {
		t.Errorf("headers = %v", got)
	}
}

func TestRetriesServerErrorsAndRateLimits(t *testing.T) {
	srv, calls := statusServer(t, 503, 429)
	c, waits := fastClient(t, Options{HTTP: srv.Client()})
	resp, err := c.Do(context.Background(), Request{URL: srv.URL})
	if err != nil || string(resp.Body) != "ok" {
		t.Fatalf("Do = %v", err)
	}
	if calls.Load() != 3 || len(*waits) != 2 {
		t.Errorf("calls %d waits %v, want 3 and 2", calls.Load(), *waits)
	}
}

func TestRetriesAreBounded(t *testing.T) {
	srv, calls := statusServer(t, 500, 502, 503, 504, 500)
	c, _ := fastClient(t, Options{HTTP: srv.Client(), MaxAttempts: 3})
	_, err := c.Do(context.Background(), Request{URL: srv.URL})
	if calls.Load() != 3 {
		t.Errorf("calls = %d, want 3", calls.Load())
	}
	var fe *Error
	if !errors.As(err, &fe) || fe.StatusCode != 503 || err.Error() != fe.Host+": 503 Service Unavailable" {
		t.Errorf("err = %v", err)
	}
	if fe.Host != strings.TrimPrefix(srv.URL, "http://") {
		t.Errorf("host = %q", fe.Host)
	}
}

func TestDoesNotRetryClientErrors(t *testing.T) {
	for _, code := range []int{400, 401, 403, 404, 410, 501} {
		srv, calls := statusServer(t, code, code, code)
		c, _ := fastClient(t, Options{HTTP: srv.Client()})
		_, err := c.Do(context.Background(), Request{URL: srv.URL})
		if calls.Load() != 1 || StatusCode(err) != code {
			t.Errorf("%d: calls %d err %v", code, calls.Load(), err)
		}
		if IsNotFound(err) != (code == 404 || code == 410) {
			t.Errorf("%d: IsNotFound = %v", code, IsNotFound(err))
		}
	}
}

func TestPostIsRetriedOnlyWhenMarkedSafe(t *testing.T) {
	srv, calls := statusServer(t, 503, 503, 503)
	c, _ := fastClient(t, Options{HTTP: srv.Client()})
	if _, err := c.Do(context.Background(), Request{Method: http.MethodPost, URL: srv.URL, Body: []byte("{}")}); StatusCode(err) != 503 || calls.Load() != 1 {
		t.Errorf("unmarked POST: calls %d err %v", calls.Load(), err)
	}

	var bodies []string
	var mu sync.Mutex
	n := 0
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		n++
		first := n == 1
		mu.Unlock()
		if first {
			w.WriteHeader(503)
			return
		}
		io.WriteString(w, "ok")
	}))
	defer srv2.Close()
	c2, _ := fastClient(t, Options{HTTP: srv2.Client()})
	if _, err := c2.Do(context.Background(), Request{Method: http.MethodPost, URL: srv2.URL, Body: []byte(`{"q":1}`), Retry: true}); err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 2 || bodies[0] != `{"q":1}` || bodies[1] != `{"q":1}` {
		t.Errorf("retried POST bodies = %q", bodies)
	}
}

func TestRetryAfterIsHonouredAndCapped(t *testing.T) {
	future := time.Now().Add(time.Hour).UTC().Format(http.TimeFormat)
	for header, want := range map[string]time.Duration{
		"0":    0,
		"3":    3 * time.Second,
		"600":  7 * time.Second, // capped
		"-5":   0,
		future: 7 * time.Second,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", header)
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		c, waits := fastClient(t, Options{HTTP: srv.Client(), MaxAttempts: 2, MaxRetryAfter: 7 * time.Second})
		c.Do(context.Background(), Request{URL: srv.URL})
		srv.Close()
		if len(*waits) != 1 || (*waits)[0] != want {
			t.Errorf("Retry-After %q: waits %v, want [%v]", header, *waits, want)
		}
	}
}

func TestRetryAfterParsing(t *testing.T) {
	if got := retryAfter(""); got != -1 {
		t.Errorf("absent = %v", got)
	}
	if got := retryAfter("soon"); got != -1 {
		t.Errorf("garbage = %v", got)
	}
	if got := retryAfter(time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat)); got != 0 {
		t.Errorf("past date = %v", got)
	}
	if got := retryAfter(" 5 "); got != 5*time.Second {
		t.Errorf("padded = %v", got)
	}
}

func TestBackoffGrowsWithJitterAndCap(t *testing.T) {
	c := New(Options{BaseDelay: 100 * time.Millisecond, MaxDelay: 300 * time.Millisecond})
	for range 50 {
		for n, limit := range map[int]time.Duration{1: 100 * time.Millisecond, 2: 200 * time.Millisecond, 3: 300 * time.Millisecond, 9: 300 * time.Millisecond} {
			d := c.backoff(n)
			if d < limit/2 || d > limit {
				t.Fatalf("backoff(%d) = %v, want within [%v, %v]", n, d, limit/2, limit)
			}
		}
	}
}

func TestCancelDuringBackoffReturnsAtOnce(t *testing.T) {
	srv, calls := statusServer(t, 503, 503, 503)
	c := New(Options{HTTP: srv.Client(), BaseDelay: time.Hour, MaxDelay: time.Hour})
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for calls.Load() == 0 {
			time.Sleep(time.Millisecond)
		}
		cancel()
	}()
	start := time.Now()
	_, err := c.Do(ctx, Request{URL: srv.URL})
	if !errors.Is(err, context.Canceled) || time.Since(start) > 10*time.Second {
		t.Errorf("err %v after %v", err, time.Since(start))
	}
	if calls.Load() != 1 {
		t.Errorf("calls = %d", calls.Load())
	}
}

func TestCancelledContextSendsNothing(t *testing.T) {
	srv, calls := statusServer(t)
	c := New(Options{HTTP: srv.Client()})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Do(ctx, Request{URL: srv.URL}); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
	if calls.Load() != 0 {
		t.Errorf("calls = %d", calls.Load())
	}
}

func TestAttemptTimeoutIsRetried(t *testing.T) {
	synctest.Test(t, testAttemptTimeoutIsRetried)
}

func testAttemptTimeoutIsRetried(t *testing.T) {
	var calls atomic.Int32
	client := memhttp.Client(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			<-r.Context().Done()
			return
		}
		io.WriteString(w, "ok")
	})
	c, _ := fastClient(t, Options{HTTP: client, Timeout: 50 * time.Millisecond})
	resp, err := c.Do(context.Background(), Request{URL: "https://registry.example"})
	if err != nil || string(resp.Body) != "ok" || calls.Load() != 2 {
		t.Errorf("Do = %v, calls %d", err, calls.Load())
	}

	// With every attempt timing out, the error says so.
	slow := memhttp.Client(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	c2, _ := fastClient(t, Options{HTTP: slow, Timeout: 20 * time.Millisecond, MaxAttempts: 2})
	if _, err := c2.Do(context.Background(), Request{URL: "https://registry.example"}); err == nil || !strings.Contains(err.Error(), "no response for") {
		t.Errorf("err = %v", err)
	}
}

func TestTimeoutCatchesStallsNotSlowDownloads(t *testing.T) {
	synctest.Test(t, testTimeoutCatchesStallsNotSlowDownloads)
}

func testTimeoutCatchesStallsNotSlowDownloads(t *testing.T) {
	// A body that keeps arriving outlasts the timeout several times over.
	trickle := roundTripper(func(r *http.Request) (*http.Response, error) {
		reader, writer := io.Pipe()
		go func() {
			for range 6 {
				io.WriteString(writer, "x")
				time.Sleep(90 * time.Millisecond)
			}
			writer.Close()
		}()
		return &http.Response{StatusCode: http.StatusOK, Body: reader, Request: r}, nil
	})
	c := New(Options{HTTP: &http.Client{Transport: trickle}, Timeout: 100 * time.Millisecond})
	if resp, err := c.Do(context.Background(), Request{URL: "https://registry.example"}); err != nil || string(resp.Body) != "xxxxxx" {
		t.Errorf("slow download: %v", err)
	}

	// Under a caller's deadline a stalled registry still fails its own
	// request, early, with an error rather than the caller's timeout.
	stall := memhttp.Client(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	c = New(Options{HTTP: stall, Timeout: 50 * time.Millisecond, BaseDelay: time.Millisecond})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	started := time.Now()
	_, err := c.Do(ctx, Request{URL: "https://registry.example"})
	if err == nil || IsContext(err) || !strings.Contains(err.Error(), "no response for 50ms") {
		t.Errorf("stalled: %v", err)
	}
	if time.Since(started) > 2*time.Second {
		t.Errorf("stalled request took %v", time.Since(started))
	}

	// A retry that the deadline would cut short is not started: the deadline
	// leaves less than the half timeout a retry needs.
	c = New(Options{HTTP: stall, Timeout: 400 * time.Millisecond, BaseDelay: time.Millisecond})
	ctx, cancel = context.WithTimeout(context.Background(), 590*time.Millisecond)
	defer cancel()
	if _, err := c.Do(ctx, Request{URL: "https://registry.example"}); err == nil || IsContext(err) {
		t.Errorf("near the deadline: %v, want the attempt's own error", err)
	}
}

func TestRefusedConnectionIsNotRetried(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	c, waits := fastClient(t, Options{})
	_, err = c.Do(context.Background(), Request{URL: "http://alice:s3cr3t@" + addr + "/x?token=abc"})
	if err == nil || len(*waits) != 0 {
		t.Fatalf("err %v waits %v", err, *waits)
	}
	for _, secret := range []string{"alice", "s3cr3t", "abc", "/x"} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("error %q contains %q", err, secret)
		}
	}
	if !strings.HasPrefix(err.Error(), addr+": ") {
		t.Errorf("error %q does not lead with the host", err)
	}
}

func TestDroppedConnectionIsRetried(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				conn.Close()
			}
			return
		}
		io.WriteString(w, "ok")
	}))
	defer srv.Close()
	c, _ := fastClient(t, Options{HTTP: srv.Client()})
	resp, err := c.Do(context.Background(), Request{URL: srv.URL})
	if err != nil || string(resp.Body) != "ok" || calls.Load() != 2 {
		t.Errorf("Do = %v, calls %d", err, calls.Load())
	}
}

func TestErrorsNeverCarryCredentials(t *testing.T) {
	srv, _ := statusServer(t, 401)
	withCreds := strings.Replace(srv.URL, "http://", "http://alice:s3cr3t@", 1) + "/simple/pkg/?token=t0psecret&page=2"
	c, _ := fastClient(t, Options{HTTP: srv.Client()})
	_, err := c.Do(context.Background(), Request{URL: withCreds, Auth: "Bearer b34rer"})
	if err == nil {
		t.Fatal("401 should fail")
	}
	for _, secret := range []string{"alice", "s3cr3t", "t0psecret", "b34rer", "/simple"} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("error %q contains %q", err, secret)
		}
	}
	if err.Error() != strings.TrimPrefix(srv.URL, "http://")+": 401 Unauthorized" {
		t.Errorf("error = %q", err)
	}
}

func TestBadURLErrorIsRedacted(t *testing.T) {
	c := New(Options{})
	_, err := c.Do(context.Background(), Request{URL: "http://alice:s3cr3t@bad host/%zz?token=x"})
	if err == nil || strings.Contains(err.Error(), "s3cr3t") || strings.Contains(err.Error(), "alice") || strings.Contains(err.Error(), "token=x") {
		t.Errorf("err = %v", err)
	}
}

func TestBodySizeLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, strings.Repeat("x", 100))
	}))
	defer srv.Close()
	c, waits := fastClient(t, Options{HTTP: srv.Client(), MaxBody: 99})
	_, err := c.Do(context.Background(), Request{URL: srv.URL})
	if err == nil || !strings.Contains(err.Error(), "response larger than 99 bytes") || len(*waits) != 0 {
		t.Errorf("err %v waits %v", err, *waits)
	}
	if resp, err := c.Do(context.Background(), Request{URL: srv.URL, MaxBody: 100}); err != nil || len(resp.Body) != 100 {
		t.Errorf("per-request limit: %v", err)
	}
	if resp, err := New(Options{HTTP: srv.Client(), MaxBody: 100}).Do(context.Background(), Request{URL: srv.URL}); err != nil || len(resp.Body) != 100 {
		t.Errorf("exact size: %v", err)
	}
}

func TestGzipIsDecoded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			io.WriteString(w, "plain")
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		io.WriteString(gz, "unzipped")
		gz.Close()
	}))
	defer srv.Close()
	resp, err := New(Options{HTTP: srv.Client()}).Do(context.Background(), Request{URL: srv.URL})
	if err != nil || string(resp.Body) != "unzipped" {
		t.Errorf("Do = %q, %v", resp.Body, err)
	}
}

func TestNotModifiedIsAnAnswer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		io.WriteString(w, "body")
	}))
	defer srv.Close()
	c := New(Options{HTTP: srv.Client()})
	resp, err := c.Do(context.Background(), Request{URL: srv.URL, Header: http.Header{"If-None-Match": {`"v1"`}}})
	if err != nil || resp.StatusCode != http.StatusNotModified {
		t.Errorf("Do = %+v, %v", resp, err)
	}
}

func TestMaxInFlight(t *testing.T) {
	synctest.Test(t, testMaxInFlight)
}

func testMaxInFlight(t *testing.T) {
	var inFlight, peak atomic.Int32
	client := memhttp.Client(func(w http.ResponseWriter, r *http.Request) {
		n := inFlight.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
		inFlight.Add(-1)
	})
	c := New(Options{HTTP: client, MaxInFlight: 2})
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.Do(context.Background(), Request{URL: "https://registry.example"})
		}()
	}
	wg.Wait()
	if p := peak.Load(); p > 2 {
		t.Errorf("peak in flight = %d", p)
	}
}

// MaxInFlightPerHost bounds each host apart: a slow host does not hold
// the slots of another.
func TestMaxInFlightPerHost(t *testing.T) {
	synctest.Test(t, testMaxInFlightPerHost)
}

func testMaxInFlightPerHost(t *testing.T) {
	var mu sync.Mutex
	inFlight, peak := map[string]int{}, map[string]int{}
	handler := func(name string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			inFlight[name]++
			peak[name] = max(peak[name], inFlight[name])
			mu.Unlock()
			time.Sleep(20 * time.Millisecond)
			mu.Lock()
			inFlight[name]--
			mu.Unlock()
		})
	}
	client := memhttp.Client(func(w http.ResponseWriter, r *http.Request) { handler(r.URL.Host).ServeHTTP(w, r) })
	c := New(Options{HTTP: client, MaxInFlightPerHost: 2})
	var wg sync.WaitGroup
	for i := range 12 {
		u := "https://one"
		if i%2 == 1 {
			u = "https://two"
		}
		wg.Go(func() { c.Do(context.Background(), Request{URL: u}) })
	}
	wg.Wait()
	if peak["one"] != 2 || peak["two"] != 2 {
		t.Errorf("peak in flight = %v, want 2 each", peak)
	}
}

func TestRedact(t *testing.T) {
	for in, want := range map[string]string{
		"https://alice:s3cr3t@proxy.example/go":                    "https://proxy.example/go",
		"https://token@proxy.example":                              "https://proxy.example",
		"https://proxy.golang.org":                                 "https://proxy.golang.org",
		"https://a:b@bad host/%zz":                                 "https://bad host/%zz",
		"https://a:b@bad host/%zz?token=x&q=1":                     "https://bad host/%zz?token=***&q=1",
		"https://idx.example/simple/?token=abc&page=2":             "https://idx.example/simple/?token=***&page=2",
		"https://h.example/f?access_token=1&API_KEY=2&sig=3&x=4":   "https://h.example/f?access_token=***&API_KEY=***&sig=***&x=4",
		"https://h.example/f?X-Amz-Signature=abc&X-Amz-Credential": "https://h.example/f?X-Amz-Signature=***&X-Amz-Credential",
		"not a url": "not a url",
	} {
		if got := Redact(in); got != want {
			t.Errorf("Redact(%q) = %q, want %q", in, got, want)
		}
	}
	if got := Host("https://alice:pw@repo.example:8443/m2/?token=1"); got != "repo.example:8443" {
		t.Errorf("Host = %q", got)
	}
}

func TestKeySeparatesCredentialsWithoutHoldingThem(t *testing.T) {
	base := Request{URL: "https://reg.example/pkg"}
	alice := Request{URL: "https://alice:pw1@reg.example/pkg"}
	bob := Request{URL: "https://bob:pw2@reg.example/pkg"}
	tokenA := Request{URL: "https://reg.example/pkg?token=tok-a"}
	tokenB := Request{URL: "https://reg.example/pkg?token=tok-b"}
	bearer := Request{URL: "https://reg.example/pkg", Auth: "Bearer secret-1"}
	bearer2 := Request{URL: "https://reg.example/pkg", Auth: "Bearer secret-2"}
	full := Request{URL: "https://reg.example/pkg", Header: http.Header{"Accept": {"application/json"}}}
	keys := map[string]string{}
	for name, r := range map[string]Request{"base": base, "alice": alice, "bob": bob, "tokenA": tokenA, "tokenB": tokenB, "bearer": bearer, "bearer2": bearer2, "full": full} {
		k := Key(r)
		for _, secret := range []string{"alice", "bob", "pw1", "pw2", "tok-a", "tok-b", "secret-1", "secret-2"} {
			if strings.Contains(k, secret) {
				t.Errorf("%s key %q contains %q", name, k, secret)
			}
		}
		for other, ok := range keys {
			if ok == k {
				t.Errorf("%s and %s share key %q", name, other, k)
			}
		}
		keys[name] = k
	}
	if Key(bearer) != Key(Request{URL: "https://reg.example/pkg", Auth: "Bearer secret-1"}) {
		t.Error("the same credential gave two keys")
	}
}

// A Partial request takes 206 Partial Content; a server that ignores the
// range fails it with ErrRangeIgnored, and its body is not read.
func TestPartial(t *testing.T) {
	body := strings.Repeat("0123456789abcdef", 1<<16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ignore" {
			r.Header.Del("Range")
		}
		http.ServeContent(w, r, "f", time.Time{}, strings.NewReader(body))
	}))
	t.Cleanup(srv.Close)
	var read atomic.Int64
	c, _ := fastClient(t, Options{HTTP: &http.Client{Transport: countingTransport{srv.Client().Transport, &read}}})
	req := Request{URL: srv.URL + "/ranged", Header: http.Header{"Range": {"bytes=16-31"}}, Partial: true}
	resp, err := c.Do(context.Background(), req)
	if err != nil || string(resp.Body) != body[16:32] || resp.StatusCode != http.StatusPartialContent {
		t.Fatalf("ranged: %v, %+v", err, resp)
	}
	read.Store(0)
	req.URL = srv.URL + "/ignore"
	_, err = c.Do(context.Background(), req)
	if !errors.Is(err, ErrRangeIgnored) || StatusCode(err) != http.StatusOK {
		t.Fatalf("ignored: %v", err)
	}
	if n := read.Load(); n > 64<<10 {
		t.Errorf("read %d bytes of %d", n, len(body))
	}
}

// countingTransport counts the body bytes read.
type countingTransport struct {
	next http.RoundTripper
	read *atomic.Int64
}

func (c countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := c.next.RoundTrip(r)
	if err == nil {
		resp.Body = countingBody{resp.Body, c.read}
	}
	return resp, err
}

type countingBody struct {
	io.ReadCloser
	read *atomic.Int64
}

func (b countingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.read.Add(int64(n))
	return n, err
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
