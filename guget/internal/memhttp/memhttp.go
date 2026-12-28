// Package memhttp answers HTTP requests from a handler in memory, for tests
// that run in a testing/synctest bubble: a real socket would keep the
// bubble's clock from moving and synctest.Wait from returning.
package memhttp

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
)

// Transport answers each request with handler, on the caller's goroutine.
// A request whose context ends while handler runs fails with the cause, as
// one over a network does.
func Transport(handler http.HandlerFunc) http.RoundTripper { return transport(handler) }

// Client is an http.Client over Transport(handler).
func Client(handler http.HandlerFunc) *http.Client {
	return &http.Client{Transport: Transport(handler)}
}

var hosts atomic.Int64

// Host is a base URL no other call returns. Code that keeps a channel per
// host for the life of the process needs a new one in each bubble: a
// bubble's channels cannot be used outside it.
func Host() string { return fmt.Sprintf("https://host%d.example", hosts.Add(1)) }

type transport http.HandlerFunc

func (t transport) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	t(w, r)
	if r.Context().Err() != nil {
		return nil, context.Cause(r.Context())
	}
	resp := w.Result()
	resp.Request = r
	return resp, nil
}
