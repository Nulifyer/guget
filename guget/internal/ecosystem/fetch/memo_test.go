package fetch

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nulifyer/guget/internal/memhttp"
)

// A request asked again in a context with a Memo is answered from it, by
// any client; one that differs in credential, header, or body, or failed,
// goes to the server.
func TestMemoAnswersARequestAskedAgain(t *testing.T) {
	var hits atomic.Int32
	fail := atomic.Bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if fail.Load() {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		body, _ := io.ReadAll(r.Body)
		w.Write([]byte(r.URL.Path + " " + r.Header.Get("Authorization") + " " + r.Header.Get("Accept") + " " + string(body)))
	}))
	defer srv.Close()
	ctx := WithMemo(context.Background(), NewMemo())
	ask := func(c *Client, r Request) string {
		t.Helper()
		resp, err := c.Do(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		return string(resp.Body)
	}
	a, b := New(Options{HTTP: srv.Client()}), New(Options{HTTP: srv.Client()})
	first := ask(a, Request{URL: srv.URL + "/x"})
	if got := ask(b, Request{URL: srv.URL + "/x"}); got != first || hits.Load() != 1 {
		t.Fatalf("asked again: %q, %d requests", got, hits.Load())
	}
	resp, _ := b.Do(ctx, Request{URL: srv.URL + "/x"})
	resp.Body[0] = 'X'
	resp.Header.Set("ETag", "changed")
	if again, _ := a.Do(ctx, Request{URL: srv.URL + "/x"}); string(again.Body) != first || again.Header.Get("ETag") != `"v1"` {
		t.Fatalf("a caller's change reached the memo: %q %q", again.Body, again.Header.Get("ETag"))
	}
	ask(a, Request{URL: srv.URL + "/x", Auth: "Bearer one"})
	ask(a, Request{URL: srv.URL + "/x", Header: http.Header{"Accept": {"application/json"}}})
	ask(a, Request{Method: http.MethodPost, URL: srv.URL + "/q", Body: []byte("a"), Retry: true})
	ask(a, Request{Method: http.MethodPost, URL: srv.URL + "/q", Body: []byte("b"), Retry: true})
	if hits.Load() != 5 {
		t.Fatalf("%d requests, want 5", hits.Load())
	}
	ask(a, Request{Method: http.MethodPost, URL: srv.URL + "/q", Body: []byte("a"), Retry: true})
	if hits.Load() != 5 {
		t.Fatalf("a query marked Retry was asked again")
	}
	// A POST that may not be repeated is never answered from the memo.
	ask(a, Request{Method: http.MethodPost, URL: srv.URL + "/p"})
	ask(a, Request{Method: http.MethodPost, URL: srv.URL + "/p"})
	if hits.Load() != 7 {
		t.Fatalf("%d requests, want 7", hits.Load())
	}
	// A failure other than 404 or 410 is not kept.
	fail.Store(true)
	for range 2 {
		if _, err := a.Do(ctx, Request{URL: srv.URL + "/missing", MaxBody: 1}); err == nil {
			t.Fatal("no error")
		}
	}
	if hits.Load() != 9 {
		t.Fatalf("%d requests, want 9", hits.Load())
	}
	// Without a Memo every request goes to the server.
	fail.Store(false)
	a.Do(context.Background(), Request{URL: srv.URL + "/x"})
	if hits.Load() != 10 {
		t.Fatalf("%d requests, want 10", hits.Load())
	}
}

// MemoTransport keeps a GET's 200, 404, or 410 for the command whose
// context carries a Memo, and leaves other answers and other requests to
// the network.
func TestMemoTransportKeepsOK(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/missing":
			w.Header().Set("X-Why", "gone")
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte("no such file"))
			return
		case "/broken":
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Write([]byte("hello " + r.Header.Get("Authorization")))
	}))
	defer srv.Close()
	client := &http.Client{Transport: MemoTransport(http.DefaultTransport)}
	ctx := WithMemo(context.Background(), NewMemo())
	get := func(ctx context.Context, path, auth string) (int, string) {
		t.Helper()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+path, nil)
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
	for range 2 {
		if code, body := get(ctx, "/a", ""); code != 200 || body != "hello " {
			t.Fatalf("%d %q", code, body)
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("%d requests, want 1", hits.Load())
	}
	if _, body := get(ctx, "/a", "Basic x"); body != "hello Basic x" {
		t.Fatalf("another credential got %q", body)
	}
	for range 2 {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/missing", nil)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound || string(body) != "no such file" || resp.Header.Get("X-Why") != "gone" {
			t.Fatalf("404 came back as %d %q %v", resp.StatusCode, body, resp.Header)
		}
	}
	get(ctx, "/broken", "")
	get(ctx, "/broken", "")
	get(context.Background(), "/a", "")
	if hits.Load() != 6 {
		t.Fatalf("%d requests, want 6", hits.Load())
	}
}

// Requests for one URL at the same time share the first one's answer;
// when it fails, each other asks for itself.
func TestMemoSharesARequestInFlight(t *testing.T) {
	synctest.Test(t, testMemoSharesARequestInFlight)
}

func testMemoSharesARequestInFlight(t *testing.T) {
	var hits atomic.Int32
	release := make(chan struct{})
	fail := atomic.Bool{}
	client := memhttp.Client(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			<-release
		}
		if fail.Load() {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Write([]byte("ok"))
	})
	for _, failing := range []bool{false, true} {
		hits.Store(0)
		fail.Store(failing)
		release = make(chan struct{})
		ctx := WithMemo(context.Background(), NewMemo())
		c := New(Options{HTTP: client})
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() { c.Do(ctx, Request{URL: "https://registry.example/x"}) })
		}
		synctest.Wait() // one asks, the rest wait for it
		close(release)
		wg.Wait()
		if want := map[bool]int32{false: 1, true: 4}[failing]; hits.Load() != want {
			t.Errorf("failing %v: %d requests, want %d", failing, hits.Load(), want)
		}
	}
}

// A body the Memo keeps deflated comes back as it was received.
func TestMemoReturnsAKeptBodyAsReceived(t *testing.T) {
	body := []byte(strings.Repeat(`{"version":"1.2.3","deprecated":false},`, 4000) + "\x00\xff")
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Write(body)
	}))
	defer srv.Close()
	ctx := WithMemo(context.Background(), NewMemo())
	c := New(Options{HTTP: srv.Client()})
	transport := &http.Client{Transport: MemoTransport(http.DefaultTransport)}
	for range 2 {
		resp, err := c.Do(ctx, Request{URL: srv.URL + "/doc"})
		if err != nil || !bytes.Equal(resp.Body, body) {
			t.Fatalf("client: %v, %d bytes", err, len(resp.Body))
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/raw", nil)
		raw, err := transport.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(raw.Body)
		raw.Body.Close()
		if !bytes.Equal(got, body) || raw.ContentLength != int64(len(body)) {
			t.Fatalf("transport: %d bytes, length %d", len(got), raw.ContentLength)
		}
	}
	if hits.Load() != 2 {
		t.Fatalf("%d requests, want 2", hits.Load())
	}
	m := MemoFrom(ctx)
	m.packs.Wait()
	m.mu.Lock()
	size := m.size
	m.mu.Unlock()
	if size >= int64(len(body)) {
		t.Fatalf("kept %d bytes for two bodies of %d: not deflated", size, len(body))
	}
	// A kept body read after it was deflated is still as received.
	resp, err := c.Do(ctx, Request{URL: srv.URL + "/doc"})
	if err != nil || !bytes.Equal(resp.Body, body) || hits.Load() != 2 {
		t.Fatalf("after deflate: %v, %d bytes, %d requests", err, len(resp.Body), hits.Load())
	}
}

// A Client keeps a 404 or 410 for the command as the same error, and asks
// again after any other failure.
func TestMemoKeepsNotFound(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/gone":
			w.WriteHeader(http.StatusGone)
		case "/denied":
			w.WriteHeader(http.StatusUnauthorized)
		case "/whole":
			w.Write([]byte("whole body"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	ctx := WithMemo(context.Background(), NewMemo())
	a, b := New(Options{HTTP: srv.Client()}), New(Options{HTTP: srv.Client()})
	var first error
	for i, c := range []*Client{a, b, a} {
		_, err := c.Do(ctx, Request{URL: srv.URL + "/missing"})
		if !IsNotFound(err) {
			t.Fatalf("ask %d: %v", i, err)
		}
		if i == 0 {
			first = err
		} else if err.Error() != first.Error() || err == first {
			t.Fatalf("ask %d: %v, want a copy of %v", i, err, first)
		}
	}
	for range 2 {
		if _, err := a.Do(ctx, Request{URL: srv.URL + "/gone"}); StatusCode(err) != http.StatusGone {
			t.Fatalf("gone: %v", err)
		}
	}
	if hits.Load() != 2 {
		t.Fatalf("%d requests, want 2", hits.Load())
	}
	// A refusal, and a range the server ignored, are asked again.
	for range 2 {
		a.Do(ctx, Request{URL: srv.URL + "/denied"})
		_, err := a.Do(ctx, Request{URL: srv.URL + "/whole", Header: http.Header{"Range": {"bytes=0-1"}}, Partial: true})
		if !errors.Is(err, ErrRangeIgnored) {
			t.Fatalf("whole: %v", err)
		}
	}
	if hits.Load() != 6 {
		t.Fatalf("%d requests, want 6", hits.Load())
	}
	// Without a Memo, a 404 is asked again.
	a.Do(context.Background(), Request{URL: srv.URL + "/missing"})
	if hits.Load() != 7 {
		t.Fatalf("%d requests, want 7", hits.Load())
	}
}

// refusingDoer fails every request as a host that refuses connections
// does, counting them.
type refusingDoer struct {
	calls atomic.Int32
	op    string
	err   error
}

func (d *refusingDoer) Do(req *http.Request) (*http.Response, error) {
	d.calls.Add(1)
	op := d.op
	if op == "" {
		op = "dial"
	}
	return nil, &url.Error{Op: "Get", URL: req.URL.String(), Err: &net.OpError{Op: op, Net: "tcp", Err: d.err}}
}

// A host a Client could not connect to fails every later request of the
// command at once, with the same error, through any Client; another
// route, or another command, asks again.
func TestMemoKeepsDeadHost(t *testing.T) {
	refused := &refusingDoer{err: &os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED}}
	ctx := WithMemo(context.Background(), NewMemo())
	a, b := New(Options{HTTP: refused}), New(Options{HTTP: refused})
	_, first := a.Do(ctx, Request{URL: "https://repo.example/m2/a.pom"})
	if first == nil || !strings.HasPrefix(first.Error(), "repo.example: ") {
		t.Fatalf("first: %v", first)
	}
	for _, r := range []Request{
		{URL: "https://repo.example/m2/b.pom"},
		{URL: "https://repo.example/m2/a.pom"},
		{Method: http.MethodPost, URL: "https://repo.example/q"},
	} {
		if _, err := b.Do(ctx, r); err == nil || err.Error() != first.Error() {
			t.Fatalf("%s %s: %v, want %v", r.Method, r.URL, err, first)
		}
	}
	if n := refused.calls.Load(); n != 1 {
		t.Fatalf("%d requests, want 1", n)
	}
	// Another port, another route, and no memo each ask.
	a.Do(ctx, Request{URL: "https://repo.example:8443/m2/a.pom"})
	a.Do(WithRoute(ctx, "proxy=corp"), Request{URL: "https://repo.example/m2/a.pom"})
	a.Do(context.Background(), Request{URL: "https://repo.example/m2/a.pom"})
	a.Do(WithMemo(context.Background(), NewMemo()), Request{URL: "https://repo.example/m2/a.pom"})
	if n := refused.calls.Load(); n != 5 {
		t.Fatalf("%d requests, want 5", n)
	}
}

// Only a failure to connect to the host itself marks it dead: not a
// timeout, a temporary DNS failure, or a proxy that refused.
func TestMemoDeadHostOnlyOnConnectFailure(t *testing.T) {
	for name, d := range map[string]*refusingDoer{
		"no such host":     {err: &net.DNSError{Err: "no such host", Name: "repo.example", IsNotFound: true}},
		"unreachable":      {err: &os.SyscallError{Syscall: "connect", Err: syscall.EHOSTUNREACH}},
		"dns timeout":      {err: &net.DNSError{Err: "i/o timeout", Name: "repo.example", IsTimeout: true}},
		"dns temporary":    {err: &net.DNSError{Err: "server misbehaving", Name: "repo.example", IsTemporary: true}},
		"proxy refused":    {op: "proxyconnect", err: &os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED}},
		"connection reset": {err: &os.SyscallError{Syscall: "read", Err: syscall.ECONNRESET}},
	} {
		ctx := WithMemo(context.Background(), NewMemo())
		c := New(Options{HTTP: d, MaxAttempts: 1})
		for range 2 {
			c.Do(ctx, Request{URL: "https://repo.example/x"})
		}
		want := int32(2)
		if name == "no such host" || name == "unreachable" {
			want = 1
		}
		if n := d.calls.Load(); n != want {
			t.Errorf("%s: %d requests, want %d", name, n, want)
		}
	}
}

// A redirect to a host that cannot be reached leaves the host asked for
// standing.
func TestMemoDeadHostNotFromARedirect(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Redirect(w, r, "http://127.0.0.1:1/elsewhere", http.StatusFound)
	}))
	defer srv.Close()
	ctx := WithMemo(context.Background(), NewMemo())
	c := New(Options{HTTP: srv.Client(), MaxAttempts: 1})
	for range 2 {
		if _, err := c.Do(ctx, Request{URL: srv.URL + "/a"}); err == nil {
			t.Fatal("no error")
		}
	}
	if hits.Load() != 2 {
		t.Fatalf("%d requests, want 2", hits.Load())
	}
}

// Requests waiting for a slot of a host another finds dead fail at once
// when they get it, without asking.
func TestMemoDeadHostReleasesWaiters(t *testing.T) {
	synctest.Test(t, testMemoDeadHost)
}

func testMemoDeadHost(t *testing.T) {
	release := make(chan struct{})
	d := &blockingRefuser{release: release}
	ctx := WithMemo(context.Background(), NewMemo())
	c := New(Options{HTTP: d, MaxInFlightPerHost: 1})
	var wg sync.WaitGroup
	errs := make([]error, 6)
	for i := range errs {
		wg.Go(func() { _, errs[i] = c.Do(ctx, Request{URL: fmt.Sprintf("https://repo.example/%d", i)}) })
	}
	synctest.Wait() // one asks, the rest wait for its slot
	close(release)
	wg.Wait()
	if n := d.calls.Load(); n != 1 {
		t.Fatalf("%d requests, want 1", n)
	}
	for i, err := range errs {
		if err == nil || err.Error() != errs[0].Error() {
			t.Fatalf("request %d: %v, want %v", i, err, errs[0])
		}
	}
}

type blockingRefuser struct {
	calls   atomic.Int32
	release chan struct{}
}

func (d *blockingRefuser) Do(req *http.Request) (*http.Response, error) {
	d.calls.Add(1)
	<-d.release
	return nil, &url.Error{Op: "Get", URL: req.URL.String(), Err: &net.OpError{Op: "dial", Net: "tcp", Err: &os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED}}}
}

// When the request others wait for fails with an answer not kept, the
// others ask at the same time, as they would without a Memo, by a Client
// or a MemoTransport.
func TestMemoWaitersAskTogetherAfterAFailure(t *testing.T) {
	synctest.Test(t, testMemoWaitersAskTogether)
}

func testMemoWaitersAskTogether(t *testing.T) {
	var hits, active, peak atomic.Int32
	release := make(chan struct{})
	client := memhttp.Client(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			<-release
		} else {
			n := active.Add(1)
			for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
			}
			time.Sleep(50 * time.Millisecond)
			active.Add(-1)
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	const waiters = 4
	for _, viaTransport := range []bool{false, true} {
		hits.Store(0)
		peak.Store(0)
		release = make(chan struct{})
		ctx := WithMemo(context.Background(), NewMemo())
		c := New(Options{HTTP: client, MaxAttempts: 1})
		hc := &http.Client{Transport: MemoTransport(client.Transport)}
		var wg sync.WaitGroup
		for range waiters + 1 {
			wg.Go(func() {
				if !viaTransport {
					c.Do(ctx, Request{URL: "https://registry.example/x"})
					return
				}
				req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://registry.example/x", nil)
				if resp, err := hc.Do(req); err == nil {
					resp.Body.Close()
				}
			})
		}
		synctest.Wait() // one asks, the rest wait for it
		close(release)
		wg.Wait()
		if hits.Load() != waiters+1 || peak.Load() != waiters {
			t.Errorf("transport %v: %d requests, %d at once; want %d, %d at once", viaTransport, hits.Load(), peak.Load(), waiters+1, waiters)
		}
	}
}

// An archive, such as a .nupkg, is kept as received: deflate would not
// make it smaller.
func TestMemoKeepsAnArchiveWithoutDeflating(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	f, _ := zw.CreateHeader(&zip.FileHeader{Name: "lib/a.dll", Method: zip.Store})
	f.Write(bytes.Repeat([]byte("x"), 64<<10))
	zw.Close()
	body := buf.Bytes()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Write(body)
	}))
	defer srv.Close()
	ctx := WithMemo(context.Background(), NewMemo())
	transport := &http.Client{Transport: MemoTransport(http.DefaultTransport)}
	for range 2 {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/a.1.0.0.nupkg", nil)
		resp, err := transport.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if !bytes.Equal(got, body) {
			t.Fatalf("%d bytes, want %d", len(got), len(body))
		}
	}
	m := MemoFrom(ctx)
	m.packs.Wait()
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.entries {
		if e.packed {
			t.Fatal("archive deflated")
		}
	}
	if hits.Load() != 1 || m.size != int64(len(body)) {
		t.Fatalf("%d requests, %d bytes kept; want 1, %d", hits.Load(), m.size, len(body))
	}
}
