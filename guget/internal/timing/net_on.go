//go:build profile

package timing

// The network modes of GUGET_TIMING_NET:
//
//	record:DIR  send requests and save each answer in DIR, with how long
//	            it took to the first byte and to the last
//	replay:DIR  answer from DIR alone; a request DIR has no answer for
//	            fails and is counted (stats net.replay.miss)
//
// GUGET_TIMING_LATENCY=none answers a replay at once; the default,
// recorded, waits as long as the recording did, so the shape of the wait
// stays and only the network's noise goes.
//
// An answer is keyed by method, URL without credentials, Accept, Range and
// a digest of the body. DIR keeps no request header and no credential:
// the URL is stored redacted, Set-Cookie and authentication headers of the
// answer are dropped, and URLs in the others, such as a redirect's
// Location, are redacted too. DIR does keep answers' bodies as they came,
// so a request that carries a credential (an Authorization or other secret
// header, userinfo, or a secret query value) is sent but not saved, and
// counted (stats net.record.refused): record against public registries.
// While replaying, a connection that a request
// not going through Doer or Transport tries to open fails, so a replay
// never reaches the network.

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime/trace"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nulifyer/guget/internal/logging"
)

const (
	netLive int32 = iota
	netRecord
	netReplay
)

var netState struct {
	mode    atomic.Int32
	dir     string
	latency bool
	hits    atomic.Int64
	misses  atomic.Int64
	stored  atomic.Int64
	refused atomic.Int64
	blocked atomic.Int64
}

func setupNet(spec string) (stop func()) {
	mode, dir, _ := strings.Cut(spec, ":")
	switch mode {
	case "":
		return func() {}
	case "record":
		if err := os.MkdirAll(dir, 0o755); err != nil {
			fmt.Fprintln(os.Stderr, "timing:", err)
			return func() {}
		}
		netState.dir = dir
		netState.mode.Store(netRecord)
	case "replay":
		netState.dir = dir
		netState.latency = os.Getenv("GUGET_TIMING_LATENCY") != "none"
		netState.mode.Store(netReplay)
		unblock := blockDials()
		defer func() { stop = chain(stop, unblock) }()
	default:
		fmt.Fprintf(os.Stderr, "timing: GUGET_TIMING_NET %q: want record:DIR or replay:DIR\n", spec)
		return func() {}
	}
	return func() {
		if n := netState.refused.Load(); n > 0 {
			fmt.Fprintf(os.Stderr, "timing: record: %d requests carried credentials and were not saved\n", n)
		}
		if n := netState.misses.Load() + netState.blocked.Load(); n > 0 {
			fmt.Fprintf(os.Stderr, "timing: replay: %d requests had no recording\n", n)
		}
	}
}

func netStats() map[string]int64 {
	return map[string]int64{
		"net.replay.hit": netState.hits.Load(), "net.replay.miss": netState.misses.Load(),
		"net.replay.blocked": netState.blocked.Load(), "net.record.stored": netState.stored.Load(),
		"net.record.refused": netState.refused.Load(),
	}
}

var errBlocked = errors.New("guget timing replay: network blocked")

// blockDials makes every connection http.DefaultTransport and its later
// clones open fail: a request that reaches one went around Doer and
// Transport. It returns what undoes it.
func blockDials() (undo func()) {
	t, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return func() {}
	}
	dial, dialTLS, proxy := t.DialContext, t.DialTLSContext, t.Proxy
	t.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		netState.blocked.Add(1)
		return nil, errBlocked
	}
	t.DialTLSContext = nil
	t.Proxy = nil
	return func() {
		t.DialContext, t.DialTLSContext, t.Proxy = dial, dialTLS, proxy
		t.CloseIdleConnections()
	}
}

func chain(a, b func()) func() { return func() { a(); b() } }

// Doer returns d timing each request it sends.
func Doer(d HTTPDoer) HTTPDoer {
	if d == nil {
		return nil
	}
	return doer{d}
}

type doer struct{ next HTTPDoer }

func (d doer) Do(req *http.Request) (*http.Response, error) { return roundTrip(req, d.next.Do) }

// Transport returns rt timing each request; nil stands for
// http.DefaultTransport.
func Transport(rt http.RoundTripper) http.RoundTripper { return transport{rt} }

type transport struct{ next http.RoundTripper }

func (t transport) RoundTrip(req *http.Request) (*http.Response, error) {
	next := t.next
	if next == nil {
		next = http.DefaultTransport
	}
	return roundTrip(req, next.RoundTrip)
}

func roundTrip(req *http.Request, next func(*http.Request) (*http.Response, error)) (*http.Response, error) {
	mode := netState.mode.Load()
	r := rec.Load()
	if mode == netLive && r == nil {
		return next(req)
	}
	var sp Span
	if r != nil {
		inFlight.Add(1)
		sp = Span{r.begin(req.Context(), HTTP, req.Method, req.URL.Host+req.URL.Path)}
		sp.Str("host", req.URL.Host)
		if v := req.Header.Get("Range"); v != "" {
			sp.Str("range", v)
		}
		if v := req.Header.Get("Accept"); v != "" {
			sp.Str("accept", v)
		}
		if trace.IsEnabled() {
			_, sp.s.task = trace.NewTask(req.Context(), "http/"+req.Method)
		}
	}
	start := time.Now()
	var resp *http.Response
	var err error
	var ttfb time.Duration
	switch mode {
	case netReplay:
		resp, err = replay(req)
		sp.Str("net", "replay")
	case netRecord:
		resp, ttfb, err = record(req, next, start)
		sp.Str("net", "record")
	default:
		resp, err = next(req)
	}
	if sp.s == nil {
		return resp, err
	}
	if ttfb == 0 {
		ttfb = time.Since(start)
	}
	sp.Int("ttfb_us", ttfb.Microseconds())
	if err != nil {
		sp.Str("err", errText(err))
		endRequest(sp)
		return resp, err
	}
	sp.Int("status", int64(resp.StatusCode))
	if resp.Body == nil || resp.Body == http.NoBody {
		sp.Int("bytes", 0)
		endRequest(sp)
		return resp, nil
	}
	resp.Body = &timedBody{rc: resp.Body, sp: sp}
	return resp, nil
}

// inFlight counts the requests sent and not yet answered in full.
var inFlight atomic.Int64

// InFlight is how many requests are on their way, while spans record.
func InFlight() int64 { return inFlight.Load() }

func endRequest(sp Span) {
	inFlight.Add(-1)
	sp.End()
}

// errText is err without what a URL might carry.
func errText(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return logging.RedactURL(err.Error())
}

// timedBody ends its request's span at the body's end or close.
type timedBody struct {
	rc    io.ReadCloser
	sp    Span
	n     int64
	ended atomic.Bool
}

func (b *timedBody) Read(p []byte) (int, error) {
	n, err := b.rc.Read(p)
	b.n += int64(n)
	if err != nil {
		b.end()
	}
	return n, err
}

func (b *timedBody) Close() error {
	err := b.rc.Close()
	b.end()
	return err
}

func (b *timedBody) end() {
	if b.ended.Swap(true) {
		return
	}
	b.sp.Int("bytes", b.n)
	endRequest(b.sp)
}

// MemoHit records a request a per-command memo answered without the
// network, after waiting since start for one in flight.
func MemoHit(ctx context.Context, method, rawURL string, start Instant) {
	if rec.Load() == nil {
		return
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		u = &url.URL{Host: "?"}
	}
	MemoHitURL(ctx, method, u, start)
}

// MemoHitURL is MemoHit for a parsed URL.
func MemoHitURL(ctx context.Context, method string, u *url.URL, start Instant) {
	r := rec.Load()
	if r == nil {
		return
	}
	sp := Span{r.begin(ctx, HTTP, method, u.Host+u.Path)}
	if !start.t.IsZero() {
		sp.s.start = start.t.Sub(r.start)
	}
	sp.Str("host", u.Host)
	sp.Int("memo", 1)
	sp.End()
}

// stored is the meta file of one saved answer.
type stored struct {
	Method string      `json:"method"`
	URL    string      `json:"url"`
	Status int         `json:"status,omitempty"`
	Header http.Header `json:"header,omitempty"`
	Err    string      `json:"err,omitempty"`
	TTFBUS int64       `json:"ttfb_us"`
	DurUS  int64       `json:"dur_us"`
	Bytes  int         `json:"bytes"`
}

// redactedURL is u without user information, its secret query values
// replaced.
func redactedURL(u *url.URL) string {
	c := *u
	c.User = nil
	return logging.RedactURL(c.String())
}

// storeKey names the answer to req in the store.
func storeKey(req *http.Request) (string, error) {
	var body []byte
	if req.Body != nil && req.Body != http.NoBody {
		if req.GetBody == nil {
			data, err := io.ReadAll(req.Body)
			req.Body.Close()
			if err != nil {
				return "", err
			}
			req.Body = io.NopCloser(bytes.NewReader(data))
			req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil }
			body = data
		} else {
			rc, err := req.GetBody()
			if err != nil {
				return "", err
			}
			body, err = io.ReadAll(rc)
			rc.Close()
			if err != nil {
				return "", err
			}
		}
	}
	h := sha256.New()
	for _, part := range []string{req.Method, redactedURL(req.URL), req.Header.Get("Accept"), req.Header.Get("Range")} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	bodySum := sha256.Sum256(body)
	h.Write(bodySum[:])
	return hex.EncodeToString(h.Sum(nil)[:16]), nil
}

// keptHeader reports whether an answer's header may be stored.
func keptHeader(name string) bool {
	lower := strings.ToLower(name)
	return lower != "set-cookie" && !strings.Contains(lower, "auth") && !strings.Contains(lower, "token") && !strings.Contains(lower, "cookie")
}

// keptValue is an answer header's value as stored: a URL redacted as
// request URLs are, so a replayed redirect leads to the hop's own key, and
// any other value with its credentials hidden.
func keptValue(name, v string) string {
	if strings.EqualFold(name, "Location") || strings.EqualFold(name, "Content-Location") {
		if u, err := url.Parse(v); err == nil {
			return redactedURL(u)
		}
	}
	return logging.RedactCredentials(v)
}

// credentialed reports whether req carries a credential: a header named
// like one, userinfo, or a secret query value.
func credentialed(req *http.Request) bool {
	for name := range req.Header {
		if logging.SensitiveParam(name) || strings.Contains(strings.ToLower(name), "cookie") {
			return true
		}
	}
	if req.URL.User != nil {
		return true
	}
	raw := req.URL.String()
	return logging.RedactURL(raw) != raw
}

// record sends req and saves the answer. It reads the body first, so it
// returns when the headers came too. An answer to a request with a
// credential is not saved.
func record(req *http.Request, next func(*http.Request) (*http.Response, error), start time.Time) (*http.Response, time.Duration, error) {
	if credentialed(req) {
		netState.refused.Add(1)
		resp, err := next(req)
		return resp, time.Since(start), err
	}
	key, err := storeKey(req)
	if err != nil {
		return nil, 0, err
	}
	resp, err := next(req)
	ttfb := time.Since(start)
	entry := stored{Method: req.Method, URL: redactedURL(req.URL), TTFBUS: ttfb.Microseconds()}
	if err != nil {
		entry.Err = errText(err)
		entry.DurUS = entry.TTFBUS
		save(key, entry, nil)
		return nil, ttfb, err
	}
	data, readErr := io.ReadAll(resp.Body)
	resp.Body.Close()
	if readErr != nil {
		resp.Body = io.NopCloser(io.MultiReader(bytes.NewReader(data), errReader{readErr}))
		return resp, ttfb, nil
	}
	entry.DurUS = time.Since(start).Microseconds()
	entry.Status, entry.Bytes = resp.StatusCode, len(data)
	entry.Header = http.Header{}
	for name, values := range resp.Header {
		if keptHeader(name) {
			kept := make([]string, len(values))
			for i, v := range values {
				kept[i] = keptValue(name, v)
			}
			entry.Header[name] = kept
		}
	}
	// A conditional request's 304 does not replace the answer it confirms.
	if resp.StatusCode != http.StatusNotModified || !exists(key) {
		save(key, entry, data)
	}
	resp.Body = io.NopCloser(bytes.NewReader(data))
	return resp, ttfb, nil
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

func exists(key string) bool {
	_, err := os.Stat(filepath.Join(netState.dir, key+".json"))
	return err == nil
}

func save(key string, entry stored, body []byte) {
	write := func(name string, data []byte) error {
		path := filepath.Join(netState.dir, name)
		tmp, err := os.CreateTemp(netState.dir, ".tmp-*")
		if err != nil {
			return err
		}
		if _, err := tmp.Write(data); err != nil {
			tmp.Close()
			os.Remove(tmp.Name())
			return err
		}
		tmp.Close()
		return os.Rename(tmp.Name(), path)
	}
	var gz bytes.Buffer
	w, _ := gzip.NewWriterLevel(&gz, gzip.BestCompression)
	w.Write(body)
	w.Close()
	meta, _ := json.MarshalIndent(entry, "", " ")
	if err := write(key+".body.gz", gz.Bytes()); err != nil {
		fmt.Fprintln(os.Stderr, "timing: record:", err)
		return
	}
	if err := write(key+".json", meta); err != nil {
		fmt.Fprintln(os.Stderr, "timing: record:", err)
		return
	}
	netState.stored.Add(1)
}

func load(key string) (stored, []byte, bool) {
	var entry stored
	meta, err := os.ReadFile(filepath.Join(netState.dir, key+".json"))
	if err != nil || json.Unmarshal(meta, &entry) != nil {
		return entry, nil, false
	}
	f, err := os.Open(filepath.Join(netState.dir, key+".body.gz"))
	if err != nil {
		return entry, nil, false
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return entry, nil, false
	}
	body, err := io.ReadAll(zr)
	if err != nil {
		return entry, nil, false
	}
	return entry, body, true
}

// replayError is a recorded failure to reach a server.
type replayError struct{ msg string }

func (e replayError) Error() string { return e.msg }

// replayedError is a recorded failure as the transport returned it, with
// the same text: a name that did not resolve, or a refused connection, is
// a *net.OpError again, so that a caller that tells failures to connect
// apart sees one.
func replayedError(msg string) error {
	rest, ok := strings.CutPrefix(msg, "dial tcp")
	if !ok {
		return replayError{msg}
	}
	op := &net.OpError{Op: "dial", Net: "tcp"}
	if addr, after, ok := strings.Cut(strings.TrimPrefix(rest, " "), ": "); ok && strings.HasPrefix(rest, " ") {
		op.Addr, rest = replayAddr(addr), after
	} else if after, ok := strings.CutPrefix(rest, ": "); ok {
		rest = after
	} else {
		return replayError{msg}
	}
	if lookup, ok := strings.CutPrefix(rest, "lookup "); ok && strings.HasSuffix(lookup, ": no such host") {
		name, server, _ := strings.Cut(strings.TrimSuffix(lookup, ": no such host"), " on ")
		op.Err = &net.DNSError{Err: "no such host", Name: name, Server: server, IsNotFound: true}
	} else if rest == "connect: connection refused" {
		op.Err = os.NewSyscallError("connect", syscall.ECONNREFUSED)
	} else {
		return replayError{msg}
	}
	if op.Error() != msg {
		return replayError{msg}
	}
	return op
}

// replayAddr is the address a recorded failure names.
type replayAddr string

func (a replayAddr) Network() string { return "tcp" }
func (a replayAddr) String() string  { return string(a) }

func replay(req *http.Request) (*http.Response, error) {
	key, err := storeKey(req)
	if err != nil {
		return nil, err
	}
	entry, body, ok := load(key)
	if !ok {
		netState.misses.Add(1)
		return nil, fmt.Errorf("guget timing replay: no recording of %s %s", req.Method, redactedURL(req.URL))
	}
	netState.hits.Add(1)
	if netState.latency {
		if err := pause(req.Context(), time.Duration(entry.TTFBUS)*time.Microsecond); err != nil {
			return nil, err
		}
	}
	if entry.Err != "" {
		return nil, replayedError(entry.Err)
	}
	status := entry.Status
	header := entry.Header.Clone()
	if header == nil {
		header = http.Header{}
	}
	if tag := req.Header.Get("If-None-Match"); tag != "" && tag == header.Get("ETag") && status == http.StatusOK {
		status, body = http.StatusNotModified, nil
	}
	if header.Get("Content-Length") != "" {
		header.Set("Content-Length", strconv.Itoa(len(body)))
	}
	var rest time.Duration
	if netState.latency {
		rest = time.Duration(entry.DurUS-entry.TTFBUS) * time.Microsecond
	}
	return &http.Response{
		Status: strconv.Itoa(status) + " " + http.StatusText(status), StatusCode: status,
		Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1, Header: header,
		Body:          &slowBody{r: bytes.NewReader(body), ctx: req.Context(), wait: rest},
		ContentLength: int64(len(body)), Request: req,
	}, nil
}

// slowBody waits, before its first byte, the time the recorded body took
// to arrive after its first.
type slowBody struct {
	r    *bytes.Reader
	ctx  context.Context
	wait time.Duration
}

func (b *slowBody) Read(p []byte) (int, error) {
	if b.wait > 0 {
		d := b.wait
		b.wait = 0
		if err := pause(b.ctx, d); err != nil {
			return 0, err
		}
	}
	return b.r.Read(p)
}

func (b *slowBody) Close() error { return nil }

func pause(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
