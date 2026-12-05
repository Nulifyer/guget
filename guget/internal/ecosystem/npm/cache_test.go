package npm

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// cacheRegistry serves left-pad; fail makes packument requests fail, and
// block holds them until it is closed.
type cacheRegistry struct {
	srv      *httptest.Server
	requests atomic.Int32
	fail     atomic.Bool
	mu       sync.Mutex
	block    chan struct{}
}

func newCacheRegistry(t *testing.T) *cacheRegistry {
	c := &cacheRegistry{}
	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			io.WriteString(w, `{}`)
			return
		}
		c.requests.Add(1)
		c.mu.Lock()
		block := c.block
		c.mu.Unlock()
		if block != nil {
			select {
			case <-block:
			case <-r.Context().Done():
				return
			}
		}
		if c.fail.Load() {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, `{"dist-tags":{"latest":"1.3.0"},"versions":{"1.3.0":{}}}`)
	}))
	t.Cleanup(c.srv.Close)
	return c
}

func leftPadProject(t *testing.T, a *Adapter) ecosystem.Project {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"package.json": `{"name":"app","dependencies":{"left-pad":"^1.0.0"}}`})
	return loadDir(t, a, root)["package.json"]
}

func TestCancelledAssessDoesNotPoisonCache(t *testing.T) {
	reg := newCacheRegistry(t)
	a := New(Options{Home: t.TempDir(), Env: envMap(map[string]string{"npm_config_registry": reg.srv.URL})})
	p := leftPadProject(t, a)

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if got := ecosystem.AssessAll(cancelled, a, []ecosystem.Project{p})[0][0]; got.Err == "" {
		t.Errorf("cancelled assess = %+v, want an error", got)
	}

	// Cancel a fetch while it is in flight, as a reload does.
	reg.mu.Lock()
	reg.block = make(chan struct{})
	reg.mu.Unlock()
	inflight, cancelInflight := context.WithCancel(context.Background())
	done := make(chan ecosystem.Assessment)
	go func() { done <- ecosystem.AssessAll(inflight, a, []ecosystem.Project{p})[0][0] }()
	for reg.requests.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	cancelInflight()
	if got := <-done; got.Err == "" {
		t.Errorf("in-flight cancelled assess = %+v, want an error", got)
	}
	reg.mu.Lock()
	close(reg.block)
	reg.block = nil
	reg.mu.Unlock()

	got := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})[0][0]
	if got.Err != "" || latestFor(got) != "1.3.0" {
		t.Errorf("fresh assess after cancelled ones = %+v", got)
	}
}

func TestPackumentFailureIsNotCachedAndSuccessExpires(t *testing.T) {
	reg := newCacheRegistry(t)
	a := New(Options{Home: t.TempDir(), Env: envMap(map[string]string{"npm_config_registry": reg.srv.URL})})
	p := leftPadProject(t, a)

	reg.fail.Store(true)
	if got := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})[0][0]; got.Err == "" {
		t.Fatalf("failing registry: %+v", got)
	}
	reg.fail.Store(false)
	if got := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})[0][0]; got.Err != "" || latestFor(got) != "1.3.0" {
		t.Errorf("after the registry recovered: %+v", got)
	}
	before := reg.requests.Load()
	ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})
	if n := reg.requests.Load(); n != before {
		t.Errorf("a fresh document was fetched again: %d requests, want %d", n, before)
	}
	a.client.docs.Now = func() time.Time { return time.Now().Add(docTTL + time.Second) }
	ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})
	if n := reg.requests.Load(); n != before+1 {
		t.Errorf("an expired document was not fetched again: %d requests, want %d", n, before+1)
	}
}

func TestLoadRereadsRegistryConfig(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"package.json": `{"name":"app","dependencies":{"left-pad":"^1.0.0"}}`,
		".npmrc":       "registry=https://first.example/\n",
	})
	a := New(Options{Home: t.TempDir(), Env: envMap(nil)})
	if src := loadDir(t, a, root)["package.json"].Dependencies[0].Source; src != "https://first.example/" {
		t.Fatalf("source = %s", src)
	}
	writeFiles(t, root, map[string]string{".npmrc": "registry=https://second.example/\n//second.example/:_authToken=new\n"})
	p := loadDir(t, a, root)["package.json"]
	if src := p.Dependencies[0].Source; src != "https://second.example/" {
		t.Errorf("source after editing .npmrc = %s", src)
	}
	if auth := a.client.projectConfig(p).authorization("https://second.example/"); auth != "Bearer new" {
		t.Errorf("token added mid-session not seen: %q", auth)
	}
}
