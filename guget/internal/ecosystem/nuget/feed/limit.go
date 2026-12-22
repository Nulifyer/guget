package feed

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// maxSourceRequests bounds the requests in flight to one source, shared by
// every package and page fetch: a throttling or HTTP/1.1-only feed sees
// no more than this however many packages are asked at once.
const maxSourceRequests = 24

// maxRetryAfter caps how long a server's Retry-After is honoured.
const maxRetryAfter = 10 * time.Second

var sourceSlots sync.Map // source URL → chan struct{}

// slot waits for a request slot to the service's source; release gives it
// back.
func (s *NugetService) slot(ctx context.Context) (release func(), err error) {
	value, _ := sourceSlots.LoadOrStore(s.sourceURL, make(chan struct{}, maxSourceRequests))
	slots := value.(chan struct{})
	select {
	case slots <- struct{}{}:
		return func() { <-slots }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// retryAfter is the wait a 429 or 503 asks for, capped; ok is false when
// it asks for none that can be read.
func retryAfter(resp *http.Response) (time.Duration, bool) {
	if resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode != http.StatusServiceUnavailable {
		return 0, false
	}
	text := strings.TrimSpace(resp.Header.Get("Retry-After"))
	if text == "" {
		return 0, false
	}
	var wait time.Duration
	if secs, err := strconv.Atoi(text); err == nil {
		wait = time.Duration(secs) * time.Second
	} else if at, err := http.ParseTime(text); err == nil {
		wait = time.Until(at)
	} else {
		return 0, false
	}
	return min(max(wait, 0), maxRetryAfter), true
}
