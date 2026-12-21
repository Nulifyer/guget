package fetch

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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
			w.WriteHeader(http.StatusNotFound)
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
	// A failure is not kept.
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

// MemoTransport keeps a GET's 200 for the command whose context carries a
// Memo, and leaves other answers and other requests to the network.
func TestMemoTransportKeepsOK(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path == "/missing" {
			w.WriteHeader(http.StatusNotFound)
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
	get(ctx, "/missing", "")
	get(ctx, "/missing", "")
	get(context.Background(), "/a", "")
	if hits.Load() != 5 {
		t.Fatalf("%d requests, want 5", hits.Load())
	}
}

// Requests for one URL at the same time share the first one's answer;
// when it fails, each other asks for itself.
func TestMemoSharesARequestInFlight(t *testing.T) {
	var hits atomic.Int32
	release := make(chan struct{})
	fail := atomic.Bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			<-release
		}
		if fail.Load() {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	for _, failing := range []bool{false, true} {
		hits.Store(0)
		fail.Store(failing)
		release = make(chan struct{})
		ctx := WithMemo(context.Background(), NewMemo())
		c := New(Options{HTTP: srv.Client()})
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() { c.Do(ctx, Request{URL: srv.URL + "/x"}) })
		}
		for hits.Load() == 0 {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(20 * time.Millisecond)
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
	if m.size >= int64(len(body)) {
		t.Fatalf("kept %d bytes for two bodies of %d: not deflated", m.size, len(body))
	}
}
