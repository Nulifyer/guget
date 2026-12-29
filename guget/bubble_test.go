package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// bubble is f run in a testing/synctest bubble: its clock stands still while
// any goroutine works and jumps to the next timer once all of them wait, so
// the UI's ticks, a retry's pause, and settle's quiet time take no time. The
// clock starts at the present, for what compares it with a file's time.
//
// A real socket would keep the clock from moving: serveHTTP's servers, which
// the shared fakes use, answer in memory there. f cannot call t.Run.
func bubble(f func(*testing.T)) func(*testing.T) {
	return func(t *testing.T) {
		now := time.Now()
		synctest.Test(t, func(t *testing.T) {
			bubbled.Store(true)
			defer bubbled.Store(false)
			time.Sleep(time.Until(now))
			f(t)
		})
	}
}

// bubbled is whether a bubble runs. Tests that use one run one at a time.
var bubbled atomic.Bool

// serveHTTP is httptest.NewServer, whose connections are in memory in a
// bubble. Guget's clients reach it by its URL as they do a real one.
func serveHTTP(handler http.Handler) *httptest.Server {
	if !bubbled.Load() {
		return httptest.NewServer(handler)
	}
	l := &memListener{conns: make(chan net.Conn), closed: make(chan struct{}),
		// No two servers share an address: guget keeps channels per host,
		// and one made in a bubble cannot be used in another.
		addr: fmt.Sprintf("127.0.0.1:%d", 10000+memPorts.Add(1))}
	memListeners.Store(l.addr, l)
	srv := &httptest.Server{Listener: l, Config: &http.Server{Handler: handler}}
	srv.Start()
	return srv
}

var (
	memPorts     atomic.Int64
	memListeners sync.Map // address to *memListener
)

type memListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
	addr   string
}

func (l *memListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *memListener) Close() error {
	l.once.Do(func() { memListeners.Delete(l.addr); close(l.closed) })
	return nil
}

func (l *memListener) Addr() net.Addr { return memAddr(l.addr) }

func (l *memListener) dial(ctx context.Context) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.conns <- server:
		return client, nil
	case <-l.closed:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

type memAddr string

func (memAddr) Network() string  { return "tcp" }
func (a memAddr) String() string { return string(a) }

// Every HTTP client clones or uses http.DefaultTransport.
func init() {
	transport := http.DefaultTransport.(*http.Transport)
	dial := transport.DialContext
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if l, ok := memListeners.Load(addr); ok {
			return l.(*memListener).dial(ctx)
		}
		conn, err := dial(ctx, network, addr)
		if err == nil && bubbled.Load() {
			conn.Close()
			return nil, fmt.Errorf("%s is a real server: a bubble's clock would never move; start it with serveHTTP in the bubble", addr)
		}
		return conn, err
	}
}
