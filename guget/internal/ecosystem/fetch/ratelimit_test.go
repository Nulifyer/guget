package fetch

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A rate limit is recognised whatever status carries it, is retried with
// waits of a second and more, and reads as a rate limit.
func TestRateLimitsAreRecognisedAndRetried(t *testing.T) {
	for _, test := range []struct {
		name    string
		code    int
		header  map[string]string
		body    string
		limited bool
	}{
		{"429", 429, nil, "", true},
		{"403 with Retry-After", 403, map[string]string{"Retry-After": "2"}, "", true},
		{"403 with nothing left", 403, map[string]string{"X-RateLimit-Remaining": "0"}, "", true},
		{"403 that says so", 403, nil, "<h1>Rate limit exceeded</h1>", true},
		{"503 that says so", 503, nil, "Too Many Requests, slow down", true},
		{"plain 403", 403, nil, "<h1>Forbidden</h1>", false},
		{"403 that names a package", 403, nil, "Access to /simple/django-ratelimit/ and asyncio-throttle denied", false},
		{"401 that mentions a limit", 401, nil, "rate limit", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				for k, v := range test.header {
					w.Header().Set(k, v)
				}
				w.WriteHeader(test.code)
				io.WriteString(w, test.body)
			}))
			defer srv.Close()
			c, waits := fastClient(t, Options{HTTP: srv.Client(), MaxAttempts: 3})
			_, err := c.Do(context.Background(), Request{URL: srv.URL})
			if IsRateLimited(err) != test.limited {
				t.Fatalf("IsRateLimited(%v) = %v", err, !test.limited)
			}
			if !test.limited {
				if calls.Load() != 1 {
					t.Errorf("calls = %d, want 1", calls.Load())
				}
				return
			}
			if calls.Load() != 3 {
				t.Errorf("calls = %d, want 3", calls.Load())
			}
			if _, ok := test.header["Retry-After"]; !ok {
				if len(*waits) != 2 || (*waits)[0] < time.Second || (*waits)[1] < 2*time.Second {
					t.Errorf("waits %v, want 1s and 2s at least", *waits)
				}
			}
			if !strings.Contains(err.Error(), "429 Too Many Requests") && !strings.HasSuffix(err.Error(), "(rate limited)") {
				t.Errorf("err = %q", err)
			}
		})
	}
}

// Once a host rate-limits one request, other requests to it wait for the
// limit to pass instead of running into it; other hosts are not held.
func TestRateLimitHoldsTheHost(t *testing.T) {
	var limited atomic.Bool
	limited.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if limited.Swap(false) {
			w.Header().Set("Retry-After", "5")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		io.WriteString(w, "ok")
	}))
	defer srv.Close()
	c, waits := fastClient(t, Options{HTTP: srv.Client(), MaxRetryAfter: time.Minute})
	if _, err := c.Do(context.Background(), Request{URL: srv.URL}); err != nil {
		t.Fatal(err)
	}
	if len(*waits) != 1 || (*waits)[0] != 5*time.Second {
		t.Fatalf("the limited request waited %v, want [5s]", *waits)
	}
	// The fake wait returns at once, so the hold is still on.
	if _, err := c.Do(context.Background(), Request{URL: srv.URL + "/other"}); err != nil {
		t.Fatal(err)
	}
	if len(*waits) != 2 || (*waits)[1] <= 4*time.Second || (*waits)[1] > 5*time.Second {
		t.Errorf("the next request to the host waited %v, want about 5s", (*waits)[1:])
	}
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") }))
	defer other.Close()
	if _, err := c.Do(context.Background(), Request{URL: other.URL}); err != nil {
		t.Fatal(err)
	}
	if len(*waits) != 2 {
		t.Errorf("a request to another host waited: %v", *waits)
	}
	// A caller whose deadline ends before the hold does gets the rate
	// limit at once, not a timeout.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := c.Do(ctx, Request{URL: srv.URL})
	if !IsRateLimited(err) || len(*waits) != 2 {
		t.Errorf("a short deadline: err %v, waits %v", err, *waits)
	}
}
