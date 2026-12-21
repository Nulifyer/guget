package fetch

import (
	"context"
	"sync"
	"time"

	"github.com/nulifyer/guget/internal/timing"
)

// Cache keeps values loaded per key for a TTL. Callers asking for the same
// key while it loads share that one load. A failed load is not kept, so the
// next caller loads again, unless Keep says the error is a definitive answer
// (an index's "no such project"). A load cancelled by its own caller's
// context is never kept and never handed to a waiter whose context is still
// live: that waiter loads again itself.
//
// Key a cache of fetched documents with Key, so that a document fetched with
// one credential is never served to a request made with another.
type Cache[V any] struct {
	// TTL is how long a loaded value is reused; zero or less keeps it for
	// the life of the cache.
	TTL time.Duration
	// Now is the clock; nil uses time.Now. Tests move it to expire entries.
	Now func() time.Time
	// Keep reports whether a failed load's error is kept like a value; nil
	// keeps none.
	Keep func(error) bool

	mu      sync.Mutex
	entries map[string]*entry[V]
}

type entry[V any] struct {
	done  chan struct{}
	value V
	err   error
	at    time.Time
}

// NewCache returns a cache whose values live for ttl.
func NewCache[V any](ttl time.Duration) *Cache[V] {
	return &Cache[V]{TTL: ttl}
}

func (c *Cache[V]) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Cache[V]) fresh(e *entry[V]) bool {
	return c.TTL <= 0 || c.now().Sub(e.at) < c.TTL
}

// Get returns the value for key, loading it when there is none or it has
// expired. load receives the expired value, when one loaded successfully
// before, so it can revalidate (If-None-Match) instead of fetching again.
func (c *Cache[V]) Get(ctx context.Context, key string, load func(ctx context.Context, stale *V) (V, error)) (V, error) {
	var zero V
	for {
		c.mu.Lock()
		if c.entries == nil {
			c.entries = map[string]*entry[V]{}
		}
		var stale *V
		if e, ok := c.entries[key]; ok {
			select {
			case <-e.done:
				if c.fresh(e) {
					c.mu.Unlock()
					return e.value, e.err
				}
				if e.err == nil {
					v := e.value
					stale = &v
				}
			default:
				c.mu.Unlock()
				_, wait := timing.Start(ctx, timing.Ecosystem, "lookup.wait", key)
				select {
				case <-e.done:
					wait.End()
				case <-ctx.Done():
					wait.End()
					return zero, ctx.Err()
				}
				// The load this caller waited on may have been cancelled by
				// its own caller's context; that says nothing about this one.
				if e.err != nil && IsContext(e.err) && ctx.Err() == nil {
					continue
				}
				return e.value, e.err
			}
		}
		e := &entry[V]{done: make(chan struct{})}
		c.entries[key] = e
		c.mu.Unlock()
		return c.run(ctx, key, e, stale, load)
	}
}

func (c *Cache[V]) run(ctx context.Context, key string, e *entry[V], stale *V, load func(context.Context, *V) (V, error)) (v V, err error) {
	finished := false
	defer func() {
		if !finished {
			// load panicked: release the waiters with an error and forget
			// the entry before the panic continues.
			err = errPanicked
		}
		c.mu.Lock()
		e.value, e.err, e.at = v, err, c.now()
		if err != nil && (IsContext(err) || c.Keep == nil || !c.Keep(err)) && c.entries[key] == e {
			delete(c.entries, key)
		}
		c.mu.Unlock()
		close(e.done)
	}()
	ctx, sp := timing.Start(ctx, timing.Ecosystem, "lookup", key)
	v, err = load(ctx, stale)
	sp.End()
	finished = true
	return v, err
}

var errPanicked = &Error{Reason: "fetch panicked"}

// Peek returns a value already loaded for key, however old, without
// loading or waiting.
func (c *Cache[V]) Peek(key string) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.entries[key]; ok {
		select {
		case <-e.done:
			if e.err == nil {
				return e.value, true
			}
		default:
		}
	}
	var zero V
	return zero, false
}

// Reset forgets every value. Loads in flight finish for their callers but
// are not kept.
func (c *Cache[V]) Reset() {
	c.mu.Lock()
	c.entries = nil
	c.mu.Unlock()
}

// Get fetches r through client and decodes the response, caching the
// decoded value in cache under Key(r). A failed fetch or decode is not kept
// unless cache.Keep says so.
func Get[V any](ctx context.Context, client *Client, cache *Cache[V], r Request, decode func(*Response) (V, error)) (V, error) {
	return cache.Get(ctx, Key(r), func(ctx context.Context, _ *V) (V, error) {
		resp, err := client.Do(ctx, r)
		if err != nil {
			var zero V
			return zero, err
		}
		return decode(resp)
	})
}
