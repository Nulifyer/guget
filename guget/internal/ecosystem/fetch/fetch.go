// Package fetch is the HTTP transport every ecosystem adapter shares to talk
// to registries, indexes, proxies, CDNs, and OSV. It sends guget's
// User-Agent, bounds each attempt with a timeout when the caller's context
// has none, retries rate limits, server errors, and transient network
// failures with capped backoff, limits response sizes, and reports failures
// as "host: reason" without credentials or the full URL.
//
// A rate limit is recognised however the server words it: a 429, or a 403
// or 503 that carries Retry-After, an exhausted RateLimit-Remaining header,
// or a body that says so. Once a host has limited one request, the client
// holds every other request to that host until the wait is over, rather
// than letting them run into the same limit. Within a command whose context
// carries a Memo, a host the client could not connect to fails the
// command's later requests to it at once, with the same error.
//
// Cache adds a TTL cache in front of a fetch that shares one load among
// concurrent callers and never keeps a failure, so the next caller asks
// again.
//
// Adapters keep everything registry-specific: where credentials come from
// (.npmrc, credentials.toml, pip.conf, .netrc), what a 404 means, and how a
// document is parsed. They pass a credential to a request as an
// Authorization header value; the client never logs it, never puts it in an
// error, and keys caches by a salted digest of it rather than the value.
package fetch

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/timing"
)

// Defaults for Options fields left zero.
const (
	DefaultTimeout       = 20 * time.Second
	DefaultMaxAttempts   = 3
	DefaultBaseDelay     = 250 * time.Millisecond
	DefaultMaxDelay      = 4 * time.Second
	DefaultMaxRetryAfter = 10 * time.Second
	DefaultMaxBody       = 32 << 20
	// rateLimitDelay is the first wait after a rate limit that names no
	// Retry-After; it doubles per retry, up to MaxRetryAfter.
	rateLimitDelay = time.Second
)

// Options configures a Client. The zero value is usable.
type Options struct {
	// HTTP sends each attempt; nil uses a shared *http.Client, which
	// decompresses gzip. Tests pass an httptest server's client.
	HTTP ecosystem.HTTPDoer
	// Timeout is how long an attempt may go without progress: no response
	// headers, or no body bytes, for that long fails the attempt. A slow
	// download that keeps arriving is not cut off, and a stalled registry
	// fails its request rather than the caller's whole deadline.
	Timeout time.Duration
	// MaxAttempts is how many times a retryable request is sent in all;
	// 1 disables retries.
	MaxAttempts int
	// BaseDelay is the first backoff; each retry doubles it, up to MaxDelay,
	// and a random part of it is dropped so clients spread out.
	BaseDelay, MaxDelay time.Duration
	// MaxRetryAfter caps how long a server's Retry-After is honoured.
	MaxRetryAfter time.Duration
	// MaxBody bounds a response body; a larger one is an error, not a
	// truncated document. Request.MaxBody overrides it per request.
	MaxBody int64
	// MaxInFlight bounds attempts in flight at once through this client;
	// 0 leaves them unbounded. Backoff waits do not hold a slot.
	MaxInFlight int
	// MaxInFlightPerHost bounds attempts in flight at once to each host
	// (host:port as the URL names it, before redirects), apart from those
	// to others; 0 leaves them unbounded.
	MaxInFlightPerHost int
}

// Client sends requests to registries. It is safe for concurrent use.
type Client struct {
	http          ecosystem.HTTPDoer
	timeout       time.Duration
	maxAttempts   int
	baseDelay     time.Duration
	maxDelay      time.Duration
	maxRetryAfter time.Duration
	maxBody       int64
	sem           chan struct{}
	perHost       int
	// wait sleeps between attempts; tests replace it.
	wait func(ctx context.Context, d time.Duration) error

	mu sync.Mutex
	// holds are the hosts that rate-limited a request, with when the wait
	// ends and the error that started it.
	holds map[string]hold
	// hostSems are the slots of each host, when perHost bounds them.
	hostSems map[string]chan struct{}
}

type hold struct {
	until time.Time
	err   *Error
}

var defaultHTTP = &http.Client{}

// New returns a Client; zero Options fields take the defaults.
func New(opts Options) *Client {
	c := &Client{
		http: opts.HTTP, timeout: opts.Timeout, maxAttempts: opts.MaxAttempts,
		baseDelay: opts.BaseDelay, maxDelay: opts.MaxDelay, maxRetryAfter: opts.MaxRetryAfter,
		maxBody: opts.MaxBody, perHost: opts.MaxInFlightPerHost, wait: sleep,
	}
	if c.http == nil {
		c.http = defaultHTTP
	}
	c.http = timing.Doer(c.http)
	if c.timeout <= 0 {
		c.timeout = DefaultTimeout
	}
	if c.maxAttempts <= 0 {
		c.maxAttempts = DefaultMaxAttempts
	}
	if c.baseDelay <= 0 {
		c.baseDelay = DefaultBaseDelay
	}
	if c.maxDelay <= 0 {
		c.maxDelay = DefaultMaxDelay
	}
	if c.maxRetryAfter <= 0 {
		c.maxRetryAfter = DefaultMaxRetryAfter
	}
	if c.maxBody <= 0 {
		c.maxBody = DefaultMaxBody
	}
	if opts.MaxInFlight > 0 {
		c.sem = make(chan struct{}, opts.MaxInFlight)
	}
	return c
}

// Request is one request to send.
type Request struct {
	// Method defaults to GET.
	Method string
	// URL may carry user:pass@ credentials, which net/http sends as basic
	// auth; they never appear in errors or cache keys.
	URL string
	// Header holds extra headers such as Accept, Content-Type, or
	// If-None-Match. User-Agent and Authorization are set by the client.
	Header http.Header
	Body   []byte
	// Auth is the Authorization header value, or empty.
	Auth string
	// Retry allows retrying a method that is not idempotent, for an
	// endpoint known to be a safe query (OSV's POST /v1/querybatch). GET,
	// HEAD, PUT, DELETE, and OPTIONS are always retried.
	Retry bool
	// MaxBody overrides the client's body limit.
	MaxBody int64
	// Partial marks a request for part of a body (a Range header): only
	// 206 Partial Content answers it. A server that ignores the range and
	// answers 200 with the whole body fails with ErrRangeIgnored, and that
	// body is not read.
	Partial bool
}

func (r Request) method() string {
	if r.Method == "" {
		return http.MethodGet
	}
	return r.Method
}

// Response is a successful (2xx) or not-modified (304) answer, read in full.
type Response struct {
	StatusCode int
	Header     http.Header
	Body       []byte
}

// BasicAuth is the Authorization header value for HTTP basic auth.
func BasicAuth(user, password string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))
}

// Do sends r, retrying when the failure is one a later attempt may not
// repeat. It returns the response for a 2xx or 304 status, an *Error for any
// other status or a failure to reach the server, or the context's error once
// ctx is done.
func (c *Client) Do(ctx context.Context, r Request) (*Response, error) {
	method := r.method()
	memo := MemoFrom(ctx)
	if memo != nil {
		limit := c.maxBody
		if r.MaxBody > 0 {
			limit = r.MaxBody
		}
		if key, ok := clientMemoKey(method, r, limit); ok {
			asked := timing.Now()
			e, ok, finish := memo.lookup(ctx, key)
			if ok {
				timing.MemoHit(ctx, method, r.URL, asked)
				return e.response()
			}
			resp, err := c.do(ctx, method, r)
			if err != nil {
				var fe *Error
				if errors.As(err, &fe) && IsNotFound(fe) {
					finish(&memoEntry{status: fe.StatusCode, err: fe})
				} else {
					finish(nil)
				}
				return nil, err
			}
			if len(resp.Body) > memoEntryLimit {
				finish(nil)
				return resp, nil
			}
			finish(&memoEntry{status: resp.StatusCode, header: resp.Header.Clone(), body: resp.Body})
			return resp, nil
		}
	}
	return c.do(ctx, method, r)
}

func (c *Client) do(ctx context.Context, method string, r Request) (*Response, error) {
	attempts := c.maxAttempts
	if !r.Retry && !idempotent(method) {
		attempts = 1
	}
	host := Host(r.URL)
	memo, at := MemoFrom(ctx), ""
	if memo != nil {
		at = origin(ctx, r.URL)
	}
	waited := false
	for attempt := 1; ; attempt++ {
		if e := memo.deadHost(at); e != nil {
			return nil, e
		}
		// A request that has just waited out the limit itself goes ahead;
		// the others wait for the host's limit to pass.
		if !waited {
			if err := c.awaitHold(ctx, host); err != nil {
				return nil, err
			}
		}
		waited = false
		resp, err := c.once(ctx, method, r, memo, at)
		if err == nil {
			return resp, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var fe *Error
		if !errors.As(err, &fe) {
			return nil, err
		}
		delay := c.backoff(attempt)
		switch {
		case fe.retryAfter >= 0:
			delay = min(fe.retryAfter, c.maxRetryAfter)
		case fe.RateLimited:
			delay = min(max(delay, rateLimitDelay<<(attempt-1)), c.maxRetryAfter)
		}
		if fe.RateLimited {
			c.holdHost(host, delay, fe)
		}
		if attempt >= attempts || !fe.retryable {
			return nil, err
		}
		// A retry the caller's deadline would cut short only turns this
		// request's error into a timeout of the whole operation.
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < delay+c.timeout/2 {
			return nil, err
		}
		_, backoff := timing.Start(ctx, timing.Phase, "http.backoff", host)
		err = c.wait(ctx, delay)
		backoff.End()
		if err != nil {
			return nil, err
		}
		waited = fe.RateLimited
	}
}

// holdHost holds requests to host for d after it rate-limited one.
func (c *Client) holdHost(host string, d time.Duration, fe *Error) {
	until := time.Now().Add(d)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.holds == nil {
		c.holds = map[string]hold{}
	}
	if until.After(c.holds[host].until) {
		c.holds[host] = hold{until: until, err: fe}
	}
}

// awaitHold waits until host's rate limit has passed. When the caller's
// deadline ends first, it returns the rate limit at once rather than
// timing out on it.
func (c *Client) awaitHold(ctx context.Context, host string) error {
	c.mu.Lock()
	h, ok := c.holds[host]
	c.mu.Unlock()
	if !ok {
		return nil
	}
	left := time.Until(h.until)
	if left <= 0 {
		return nil
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < left+c.timeout/2 {
		e := *h.err
		return &e
	}
	_, held := timing.Start(ctx, timing.Phase, "http.backoff", host)
	defer held.End()
	return c.wait(ctx, left)
}

// hostSem is the slots of host, or nil when hosts are not bounded apart.
func (c *Client) hostSem(host string) chan struct{} {
	if c.perHost <= 0 {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	sem := c.hostSems[host]
	if sem == nil {
		if c.hostSems == nil {
			c.hostSems = map[string]chan struct{}{}
		}
		sem = make(chan struct{}, c.perHost)
		c.hostSems[host] = sem
	}
	return sem
}

// acquire takes a slot of sem, timed as http.slot; nil takes none.
func acquire(ctx context.Context, sem chan struct{}) error {
	if sem == nil {
		return nil
	}
	_, slot := timing.Start(ctx, timing.Phase, "http.slot", "")
	defer slot.End()
	select {
	case sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// once sends one attempt. A request that waited for a slot while another
// found its host dead (memo, at) fails as that one did.
func (c *Client) once(ctx context.Context, method string, r Request, memo *Memo, at string) (_ *Response, err error) {
	if sem := c.hostSem(Host(r.URL)); sem != nil {
		if err := acquire(ctx, sem); err != nil {
			return nil, err
		}
		defer func() { <-sem }()
	}
	if err := acquire(ctx, c.sem); err != nil {
		return nil, err
	}
	if c.sem != nil {
		defer func() { <-c.sem }()
	}
	if e := memo.deadHost(at); e != nil {
		return nil, e
	}
	// Before the slot is free: the next request must find the host dead.
	defer func() {
		if fe := (*Error)(nil); errors.As(err, &fe) && fe.unreachable {
			memo.markDead(at, fe)
		}
	}()
	// The watchdog cancels the attempt after c.timeout without progress;
	// response headers and each body read reset it.
	attemptCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	watchdog := time.AfterFunc(c.timeout, func() { cancel(errStalled) })
	defer watchdog.Stop()
	var body io.Reader
	if r.Body != nil {
		body = bytes.NewReader(r.Body)
	}
	req, err := http.NewRequestWithContext(attemptCtx, method, r.URL, body)
	if err != nil {
		return nil, &Error{Host: Host(r.URL), Reason: "invalid request URL " + Redact(r.URL)}
	}
	for name, values := range r.Header {
		for _, v := range values {
			req.Header.Add(name, v)
		}
	}
	req.Header.Set("User-Agent", ecosystem.UserAgent)
	if r.Auth != "" {
		req.Header.Set("Authorization", r.Auth)
	}
	host := req.URL.Host
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, c.transportError(host, r, attemptCtx, err)
	}
	defer resp.Body.Close()
	watchdog.Reset(c.timeout)
	if resp.StatusCode/100 != 2 && resp.StatusCode != http.StatusNotModified {
		// The start of the body may say why; it is read for that only and
		// never shown, since an error page can echo the request.
		start, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		io.Copy(io.Discard, io.LimitReader(resp.Body, 60<<10))
		limited := rateLimited(resp.StatusCode, resp.Header, start)
		return nil, &Error{
			Host: host, StatusCode: resp.StatusCode, Reason: statusText(resp), RateLimited: limited,
			retryable: limited || retryableStatus(resp.StatusCode), retryAfter: retryAfter(resp.Header.Get("Retry-After")),
		}
	}
	if r.Partial && resp.StatusCode != http.StatusPartialContent {
		// Closing the body unread drops the connection rather than
		// downloading what the range was meant to spare.
		return nil, &Error{Host: host, StatusCode: resp.StatusCode, Reason: "range requests not supported", err: ErrRangeIgnored, retryAfter: -1}
	}
	limit := c.maxBody
	if r.MaxBody > 0 {
		limit = r.MaxBody
	}
	data, err := io.ReadAll(io.LimitReader(progress{resp.Body, func() { watchdog.Reset(c.timeout) }}, limit+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, c.transportError(host, r, attemptCtx, err)
	}
	if int64(len(data)) > limit {
		return nil, &Error{Host: host, Reason: "response larger than " + formatSize(limit), retryAfter: -1}
	}
	return &Response{StatusCode: resp.StatusCode, Header: resp.Header, Body: data}, nil
}

// ErrRangeIgnored is the error of a Partial request the server answered
// with something other than the range asked for.
var ErrRangeIgnored = errors.New("range ignored")

// errStalled ends an attempt that made no progress for the client's timeout.
var errStalled = errors.New("stalled")

// progress calls advance on every read that returns data.
type progress struct {
	r       io.Reader
	advance func()
}

func (p progress) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		p.advance()
	}
	return n, err
}

// transportError describes a failure to get an answer, without the URL or
// any credential the request carried.
func (c *Client) transportError(host string, r Request, attemptCtx context.Context, err error) *Error {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	e := &Error{Host: host, err: err, retryAfter: -1}
	switch {
	case errors.Is(context.Cause(attemptCtx), errStalled):
		e.Reason, e.retryable = "no response for "+c.timeout.String(), true
	default:
		e.Reason, e.retryable = scrub(err.Error(), r), transient(err)
		// Only the host asked for, not one a redirect led to.
		e.unreachable = !e.retryable && connectFailure(err) && (ue == nil || Host(ue.URL) == Host(r.URL))
	}
	return e
}

// connectFailure reports whether err is a failure to connect to the host
// itself, not through a proxy: its name does not resolve, or it refuses or
// cannot be routed to. A timeout or a temporary DNS failure is not one.
func connectFailure(err error) bool {
	var op *net.OpError
	if !errors.As(err, &op) || op.Op != "dial" {
		return false
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return dns.IsNotFound && !dns.IsTimeout && !dns.IsTemporary
	}
	return !op.Timeout()
}

// Error is a request that got no usable answer: a status other than 2xx or
// 304, or a failure to reach the server. Its text names the host and the
// reason, never the full URL or a credential.
type Error struct {
	Host string
	// StatusCode is the HTTP status, or 0 when no answer arrived.
	StatusCode int
	// Reason is the status ("503 Service Unavailable") or what went wrong
	// ("connection refused").
	Reason string
	// RateLimited marks an answer that limits how often guget may ask,
	// whatever its status.
	RateLimited bool

	err        error
	retryable  bool
	retryAfter time.Duration // -1 when the server did not say
	// unreachable marks a failure to connect to Host (connectFailure).
	unreachable bool
}

func (e *Error) Error() string {
	if e.Host == "" {
		return e.Detail()
	}
	return e.Host + ": " + e.Detail()
}

// Detail is the error without the host: the reason, marked "(rate
// limited)" when the status alone does not say so.
func (e *Error) Detail() string {
	if e.RateLimited && e.StatusCode != http.StatusTooManyRequests {
		return e.Reason + " (rate limited)"
	}
	return e.Reason
}

// IsRateLimited reports whether the server answered err's request with a
// rate limit.
func IsRateLimited(err error) bool {
	var fe *Error
	return errors.As(err, &fe) && fe.RateLimited
}

func (e *Error) Unwrap() error { return e.err }

// StatusCode is err's HTTP status, or 0 when err carries none.
func StatusCode(err error) int {
	var fe *Error
	if errors.As(err, &fe) {
		return fe.StatusCode
	}
	return 0
}

// IsNotFound reports whether the server answered 404 Not Found or 410 Gone.
func IsNotFound(err error) bool {
	code := StatusCode(err)
	return code == http.StatusNotFound || code == http.StatusGone
}

// IsContext reports whether err is a cancelled or expired context.
func IsContext(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func statusText(resp *http.Response) string {
	if resp.Status != "" {
		return resp.Status
	}
	return strconv.Itoa(resp.StatusCode) + " " + http.StatusText(resp.StatusCode)
}

func idempotent(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPut, http.MethodDelete, http.MethodOptions:
		return true
	}
	return false
}

// retryableStatus is a status a later attempt may not repeat: rate limits,
// timeouts, and server errors other than the permanent ones.
func retryableStatus(code int) bool {
	switch code {
	case http.StatusRequestTimeout, http.StatusTooManyRequests:
		return true
	case http.StatusNotImplemented, http.StatusHTTPVersionNotSupported:
		return false
	}
	return code >= 500 && code <= 599
}

// rateLimited reports whether an error answer is a rate limit. 429 always
// is. Some servers and the proxies in front of them answer 403 or 503
// instead; those count when they carry Retry-After (403 only), say no
// requests remain, or say so in the body.
func rateLimited(code int, h http.Header, body []byte) bool {
	switch code {
	case http.StatusTooManyRequests:
		return true
	case http.StatusForbidden, http.StatusServiceUnavailable:
	default:
		return false
	}
	if code == http.StatusForbidden && h.Get("Retry-After") != "" {
		return true
	}
	for _, name := range []string{"X-RateLimit-Remaining", "RateLimit-Remaining", "X-Rate-Limit-Remaining"} {
		if strings.TrimSpace(h.Get(name)) == "0" {
			return true
		}
	}
	// Only phrases with a space count: a package name or URL path the page
	// echoes has none, so a refusal of django-ratelimit or
	// asyncio-throttle is not read as a rate limit.
	lower := strings.ToLower(string(body))
	for _, sign := range []string{"rate limit", "too many requests", "reduce your request rate", "rate exceeded", "been throttled", "was throttled", "were throttled", "is throttled"} {
		if strings.Contains(lower, sign) {
			return true
		}
	}
	return false
}

// transient reports whether a network error is worth another attempt: a
// timeout or a connection the other side dropped. A refused connection or
// an unknown host is not.
func transient(err error) bool {
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	return errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNABORTED) ||
		errors.Is(err, syscall.EPIPE) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF)
}

// retryAfter reads a Retry-After header, in seconds or as an HTTP date; it
// is -1 when absent or unreadable and never negative otherwise.
func retryAfter(h string) time.Duration {
	h = strings.TrimSpace(h)
	if h == "" {
		return -1
	}
	if secs, err := strconv.Atoi(h); err == nil {
		return max(0, time.Duration(secs)*time.Second)
	}
	if at, err := http.ParseTime(h); err == nil {
		return max(0, time.Until(at))
	}
	return -1
}

// backoff is the wait before retry n (1-based): BaseDelay doubled per retry,
// capped at MaxDelay, with up to half of it dropped at random.
func (c *Client) backoff(n int) time.Duration {
	d := c.baseDelay
	for i := 1; i < n && d < c.maxDelay; i++ {
		d *= 2
	}
	d = min(d, c.maxDelay)
	half := d / 2
	if half <= 0 {
		return d
	}
	return half + rand.N(half+1)
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func formatSize(n int64) string {
	if n >= 1<<20 && n%(1<<20) == 0 {
		return fmt.Sprintf("%d MB", n>>20)
	}
	return fmt.Sprintf("%d bytes", n)
}
