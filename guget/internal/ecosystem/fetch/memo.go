package fetch

import (
	"bytes"
	"compress/flate"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/timing"
)

// Memo keeps the answers of one command, so a request it sends again, with
// the same method, URL, headers, credential, and body, is answered from
// memory instead of the network. A command that runs others inside it
// (update without a package runs an update per package) carries one Memo
// in its context: each inner command still starts with caches of its own,
// as when run alone, and asks the network only once. It keeps successes
// and 404 Not Found or 410 Gone, which a registry repeats for the length
// of a command; any other failure is not kept, so a later request asks
// again. It also keeps the hosts a Client could not connect to (dead).
// Safe for concurrent use.
type Memo struct {
	mu      sync.Mutex
	entries map[[sha256.Size]byte]memoEntry
	size    int64
	values  map[string]any
	// inflight holds the keys whose request is on its way; a request for
	// one waits for it rather than asking too.
	inflight map[[sha256.Size]byte]chan struct{}
	// dead holds, by route and origin, the failure to connect that a
	// later request there fails with at once.
	dead map[string]*Error
	// packs are the entries being deflated (packLater).
	packs sync.WaitGroup
}

type memoEntry struct {
	status int
	header http.Header
	// err is a Client's answer for a 404 or 410.
	err *Error
	// body is the answer's body, deflated when packed; size is its length
	// as received.
	body   []byte
	packed bool
	size   int
}

// flateWriters are deflate writers to reuse: each holds a large window.
var flateWriters = sync.Pool{New: func() any {
	w, _ := flate.NewWriter(nil, flate.BestSpeed)
	return w
}}

// pack makes e's body the Memo's own copy, deflated when that is smaller:
// registry answers are mostly JSON, which deflates to a fraction.
func (e *memoEntry) pack() {
	e.size = len(e.body)
	if len(e.body) >= 1<<10 {
		var buf bytes.Buffer
		w := flateWriters.Get().(*flate.Writer)
		w.Reset(&buf)
		_, err := w.Write(e.body)
		if err == nil {
			err = w.Close()
		}
		flateWriters.Put(w)
		if err == nil && buf.Len() < len(e.body) {
			// Only the deflated bytes stay, not the buffer's spare room.
			e.body, e.packed = bytes.Clone(buf.Bytes()), true
			return
		}
	}
	e.body = bytes.Clone(e.body)
}

// compressed reports whether body is a zip or gzip archive, such as a
// .nupkg, .jar or .crate, which deflate would not make smaller.
func compressed(body []byte) bool {
	return bytes.HasPrefix(body, []byte("PK\x03\x04")) || bytes.HasPrefix(body, []byte{0x1f, 0x8b})
}

// packSlots bounds the entries deflated at once.
var packSlots = make(chan struct{}, 2)

// packLater deflates the entry kept under key, if it is still e.
func (m *Memo) packLater(key [sha256.Size]byte, e memoEntry) {
	defer m.packs.Done()
	packSlots <- struct{}{}
	raw := len(e.body)
	e.pack()
	<-packSlots
	if !e.packed {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if cur, ok := m.entries[key]; ok && !cur.packed && len(cur.body) == raw {
		m.entries[key] = e
		m.size += int64(len(e.body) - raw)
	}
}

// data is a copy of e's body as received.
func (e memoEntry) data() []byte {
	if !e.packed {
		return bytes.Clone(e.body)
	}
	out := bytes.NewBuffer(make([]byte, 0, e.size))
	r := flate.NewReader(bytes.NewReader(e.body))
	_, err := io.Copy(out, r)
	r.Close()
	if err != nil {
		// The Memo wrote it; it cannot be corrupt.
		panic("fetch: memo entry: " + err.Error())
	}
	return out.Bytes()
}

const (
	// memoBudget bounds the bytes a Memo keeps: each body counts as
	// received, and as deflated once packed. Past it, answers are no
	// longer kept and requests go to the network as before.
	memoBudget = 128 << 20
	// memoEntryLimit is the largest body a Memo keeps, as received.
	memoEntryLimit = 32 << 20
)

// NewMemo returns an empty Memo.
func NewMemo() *Memo {
	return &Memo{entries: map[[sha256.Size]byte]memoEntry{}, values: map[string]any{}, inflight: map[[sha256.Size]byte]chan struct{}{}, dead: map[string]*Error{}}
}

// keptStatus reports whether a Memo keeps an answer with this status.
func keptStatus(code int) bool {
	return code == http.StatusOK || code == http.StatusNotFound || code == http.StatusGone
}

// deadHost is the failure to connect to origin that m holds, or nil.
func (m *Memo) deadHost(origin string) *Error {
	if m == nil || origin == "" {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if e := m.dead[origin]; e != nil {
		copied := *e
		return &copied
	}
	return nil
}

// markDead keeps e as the answer for every later request to origin.
func (m *Memo) markDead(origin string, e *Error) {
	if m == nil || origin == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.dead[origin] == nil {
		copied := *e
		m.dead[origin] = &copied
	}
}

type routeContextKey struct{}

// WithRoute marks ctx's requests as sent along route, such as through a
// proxy only some requests use. A host one route could not connect to is
// not taken as dead on another; requests with no route share one.
func WithRoute(ctx context.Context, route string) context.Context {
	return context.WithValue(ctx, routeContextKey{}, route)
}

// origin is the route, scheme, and host:port that a failure to connect to
// rawURL is kept under, or empty when rawURL does not name one.
func origin(ctx context.Context, rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return ""
	}
	route, _ := ctx.Value(routeContextKey{}).(string)
	return route + "\x00" + strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
}

// Keep stores v under key, for an answer that is not one request's own,
// such as OSV's answer for one package version, which a batch query
// carries among others. The caller owns the key space and keeps no
// credential in a key. A value already kept stays.
func (m *Memo) Keep(key string, v any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.values[key]; !ok {
		m.values[key] = v
	}
}

// Kept is the value Keep stored under key.
func (m *Memo) Kept(key string) (any, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.values[key]
	return v, ok
}

type memoContextKey struct{}

// WithMemo returns ctx carrying m: requests sent with it, through a Client
// or a MemoTransport, are answered from m when it has the answer.
func WithMemo(ctx context.Context, m *Memo) context.Context {
	return context.WithValue(ctx, memoContextKey{}, m)
}

// MemoFrom returns the Memo ctx carries, or nil.
func MemoFrom(ctx context.Context) *Memo {
	m, _ := ctx.Value(memoContextKey{}).(*Memo)
	return m
}

// lookup is the answer kept for key, once a request in flight for it is
// done. Without one, the caller asks: it owns key until it calls finish,
// with the answer to keep or nil, and requests for key wait until then.
// When the owner's answer is not kept, those waiting all ask at once, as
// they would without a Memo; finish then keeps the first answer kept.
func (m *Memo) lookup(ctx context.Context, key [sha256.Size]byte) (e memoEntry, ok bool, finish func(*memoEntry)) {
	m.mu.Lock()
	if e, ok := m.entries[key]; ok {
		m.mu.Unlock()
		return e, true, nil
	}
	wait, busy := m.inflight[key]
	if !busy {
		done := make(chan struct{})
		m.inflight[key] = done
		m.mu.Unlock()
		return memoEntry{}, false, func(e *memoEntry) {
			m.keep(key, e, func() {
				delete(m.inflight, key)
				close(done)
			})
		}
	}
	m.mu.Unlock()
	select {
	case <-wait:
	case <-ctx.Done():
		return memoEntry{}, false, func(*memoEntry) {}
	}
	m.mu.Lock()
	e, ok = m.entries[key]
	m.mu.Unlock()
	if ok {
		return e, true, nil
	}
	return memoEntry{}, false, func(e *memoEntry) { m.keep(key, e, nil) }
}

// keep stores e under key when it is not nil, fits the limit and budget,
// and no answer is kept yet. locked, if not nil, runs before it unlocks.
func (m *Memo) keep(key [sha256.Size]byte, e *memoEntry, locked func()) {
	var kept *memoEntry
	m.mu.Lock()
	if _, have := m.entries[key]; !have && e != nil && len(e.body) <= memoEntryLimit && m.size+int64(len(e.body)) <= memoBudget {
		// Kept as received at once; deflated later, off the path of the
		// request and of those waiting for it.
		entry := memoEntry{status: e.status, header: e.header, err: e.err, body: bytes.Clone(e.body), size: len(e.body)}
		m.entries[key] = entry
		m.size += int64(len(entry.body))
		kept = &entry
	}
	if locked != nil {
		locked()
	}
	m.mu.Unlock()
	if kept != nil && len(kept.body) >= 1<<10 && !compressed(kept.body) {
		m.packs.Add(1)
		go m.packLater(key, *kept)
	}
}

// memoKey digests everything that may change an answer: the method, the
// URL as sent, every header (credentials included, so no two credentials
// share an answer, and none is kept in the key), the body, and parts of
// the request that decide what counts as an answer.
func memoKey(method, rawURL string, header http.Header, body []byte, extra ...string) [sha256.Size]byte {
	h := sha256.New()
	field := func(s string) {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(s)))
		h.Write(n[:])
		h.Write([]byte(s))
	}
	field(method)
	field(rawURL)
	names := make([]string, 0, len(header))
	for name := range header {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		field(http.CanonicalHeaderKey(name))
		field(strconv.Itoa(len(header[name])))
		for _, v := range header[name] {
			field(v)
		}
	}
	field(string(body))
	for _, s := range extra {
		field(s)
	}
	var key [sha256.Size]byte
	copy(key[:], h.Sum(nil))
	return key
}

// clientMemoKey is the key of r as the client sends it, or ok false when
// r is not one a Memo answers: only a request a retry may repeat (GET,
// HEAD, or a query marked Retry) is.
func clientMemoKey(method string, r Request, limit int64) (key [sha256.Size]byte, ok bool) {
	if !r.Retry && method != http.MethodGet && method != http.MethodHead {
		return key, false
	}
	return memoKey(method, r.URL, r.Header, r.Body, "auth="+r.Auth, "partial="+strconv.FormatBool(r.Partial), "limit="+strconv.FormatInt(limit, 10)), true
}

func (e memoEntry) response() (*Response, error) {
	if e.err != nil {
		copied := *e.err
		return nil, &copied
	}
	return &Response{StatusCode: e.status, Header: e.header.Clone(), Body: e.data()}, nil
}

// MemoTransport is base answering a GET from the Memo the request's
// context carries, when it has a 200, 404, or 410 for it, and keeping each
// such answer it gets. Requests without a Memo go to base as they are.
func MemoTransport(base http.RoundTripper) http.RoundTripper {
	return memoTransport{base: base}
}

type memoTransport struct{ base http.RoundTripper }

func (t memoTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	m := MemoFrom(req.Context())
	if m == nil || req.Method != http.MethodGet || req.Body != nil && req.Body != http.NoBody {
		return t.base.RoundTrip(req)
	}
	key := memoKey(req.Method, req.URL.String(), req.Header, nil)
	asked := timing.Now()
	e, ok, finish := m.lookup(req.Context(), key)
	if ok {
		timing.MemoHitURL(req.Context(), req.Method, req.URL, asked)
		data := e.data()
		return &http.Response{
			Status: strconv.Itoa(e.status) + " " + http.StatusText(e.status), StatusCode: e.status,
			Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
			Header: e.header.Clone(), Body: io.NopCloser(bytes.NewReader(data)),
			ContentLength: int64(len(data)), Request: req,
		}, nil
	}
	resp, err := t.base.RoundTrip(req)
	if err != nil || !keptStatus(resp.StatusCode) || resp.ContentLength > memoEntryLimit {
		finish(nil)
		return resp, err
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, memoEntryLimit+1))
	if err != nil {
		finish(nil)
		resp.Body.Close()
		return nil, err
	}
	if len(data) > memoEntryLimit {
		// Too large to keep: hand on what was read and the rest.
		finish(nil)
		resp.Body = readCloser{io.MultiReader(bytes.NewReader(data), resp.Body), resp.Body}
		return resp, nil
	}
	resp.Body.Close()
	finish(&memoEntry{status: resp.StatusCode, header: resp.Header.Clone(), body: data})
	resp.Body = io.NopCloser(bytes.NewReader(data))
	resp.ContentLength = int64(len(data))
	return resp, nil
}

type readCloser struct {
	io.Reader
	io.Closer
}
