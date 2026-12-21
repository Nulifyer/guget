//go:build !profile

package timing

import (
	"context"
	"net/http"
	"net/url"
)

// Enabled reports whether this build records spans.
const Enabled = false

// Span is a span being timed. The zero Span does nothing.
type Span struct{}

// Instant is a moment Since and MemoHit time from.
type Instant struct{}

// Start begins a span under the one ctx carries, or under the command
// when it carries none, and returns ctx carrying the new span.
func Start(ctx context.Context, kind Kind, name, detail string) (context.Context, Span) {
	return ctx, Span{}
}

// Begin is Start for code without a context.
func Begin(kind Kind, name, detail string) Span { return Span{} }

// Child begins a span under sp, for code without a context.
func (Span) Child(kind Kind, name, detail string) Span { return Span{} }

// End ends the span. Ending twice keeps the first end.
func (Span) End() {}

// Int and Str add an attribute.
func (Span) Int(key string, v int64) {}
func (Span) Str(key, v string)       {}

// Mark records a moment, such as the first frame drawn.
func Mark(kind Kind, name, detail string) {}

// Now is the current moment.
func Now() Instant { return Instant{} }

// Since records a span from start until now.
func Since(kind Kind, name, detail string, start Instant) {}

// MemoHit records a request a per-command memo answered without the
// network, after waiting since start for one in flight.
func MemoHit(ctx context.Context, method, rawURL string, start Instant) {}

// MemoHitURL is MemoHit for a parsed URL.
func MemoHitURL(ctx context.Context, method string, u *url.URL, start Instant) {}

// Doer returns d timing each request it sends.
func Doer(d HTTPDoer) HTTPDoer { return d }

// Transport returns rt timing each request; nil stands for
// http.DefaultTransport.
func Transport(rt http.RoundTripper) http.RoundTripper { return rt }

// Setup starts recording as the environment asks and returns what stops
// it, writing what was recorded.
func Setup() (stop func()) { return func() {} }
