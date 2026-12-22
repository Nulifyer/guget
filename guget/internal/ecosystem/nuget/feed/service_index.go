package feed

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"sync"
	"time"

	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
)

// A source's service index is read by the metadata service, for its
// endpoints, and by the audit, for its VulnerabilityInfo resource. Both
// start on the first load, so each source's index is downloaded once and
// shared. A failed read is given to every caller that waited on it, and
// kept for the rest of a Run when the context carries one, so a source
// that does not answer costs one request timeout in a command or a load,
// not one for each reader. A later read without a Run asks again.
// ForgetServiceIndexes drops every index for an explicit reload.

// serviceIndexAge is how long a downloaded service index is reused: long
// enough for the reads one load starts together. The metadata services
// keep their endpoints for longer themselves, and the audit keeps the
// vulnerability data it reads.
const serviceIndexAge = time.Minute

// serviceIndexTimeout bounds one service index request, for every reader,
// so a silent source costs the same time whoever asks first.
const serviceIndexTimeout = 15 * time.Second

type sharedServiceIndex struct {
	mu      sync.Mutex
	index   *serviceIndex
	fetched time.Time
	loading *indexRead
}

// indexRead is one read in flight; err is set once done is closed.
type indexRead struct {
	done     chan struct{}
	err      error
	canceled bool
}

var serviceIndexes sync.Map // sourceKey → *sharedServiceIndex

// sourceKey names a source with its credentials and proxy, hashed so the
// key never holds a secret.
func sourceKey(source nugetconfig.Source) string {
	return fmt.Sprintf("%s\x00%s\x00%x\x00%s", source.Name, source.URL,
		sha256.Sum256([]byte(source.Username+"\x00"+source.Password+"\x00"+source.Proxy.Password)), source.Proxy.URL+"\x00"+source.Proxy.Bypass)
}

// ForgetServiceIndexes drops the shared service indexes, so the next read
// of each source downloads its index again.
func ForgetServiceIndexes() {
	serviceIndexes.Clear()
}

// readServiceIndex returns the source's service index, read with client
// once for every caller while it is fresh. A failed read is the answer of
// every caller that waited on it, and of every later caller in ctx's Run.
// When a read is canceled, a caller that waited on it reads the index
// itself.
func readServiceIndex(ctx context.Context, client *NugetService, key string) (serviceIndex, error) {
	run := runOf(ctx)
	if err := run.failure(key); err != nil {
		return serviceIndex{}, err
	}
	value, _ := serviceIndexes.LoadOrStore(key, &sharedServiceIndex{})
	shared := value.(*sharedServiceIndex)
	for {
		shared.mu.Lock()
		if shared.index != nil && time.Since(shared.fetched) < serviceIndexAge {
			index := *shared.index
			shared.mu.Unlock()
			return index, nil
		}
		if shared.loading == nil {
			read := &indexRead{done: make(chan struct{})}
			shared.loading = read
			shared.mu.Unlock()
			var index serviceIndex
			err := client.getJSONContext(ctx, client.sourceURL, &index)
			shared.mu.Lock()
			shared.loading = nil
			if err == nil {
				shared.index, shared.fetched = &index, time.Now()
			}
			read.err, read.canceled = err, err != nil && ctx.Err() != nil
			shared.mu.Unlock()
			close(read.done)
			if err != nil && !read.canceled {
				// The source failed, rather than the caller giving up.
				run.remember(key, err)
			}
			return index, err
		}
		read := shared.loading
		shared.mu.Unlock()
		select {
		case <-ctx.Done():
			return serviceIndex{}, ctx.Err()
		case <-read.done:
		}
		if read.err != nil && !read.canceled {
			run.remember(key, read.err)
			return serviceIndex{}, read.err
		}
	}
}

// Run is one command's view of its sources: the service index reads that
// failed, kept for the whole command, and the sources whose requests the
// command's context cut off. WithRun attaches one to a context.
type Run struct {
	mu      sync.Mutex
	failed  map[string]error // sourceKey → the failed read
	cutOff  []string         // source names, in the order they were cut off
	waiting map[string]int   // source name → requests in flight
}

type runKey struct{}

// WithRun returns ctx carrying a Run, and the Run: ctx's own when it
// carries one already, so a load inside a command is part of its run.
func WithRun(ctx context.Context) (context.Context, *Run) {
	if run := runOf(ctx); run != nil {
		return ctx, run
	}
	run := &Run{failed: map[string]error{}, waiting: map[string]int{}}
	return context.WithValue(ctx, runKey{}, run), run
}

// RunOf is ctx's Run, or nil.
func RunOf(ctx context.Context) *Run { return runOf(ctx) }

func runOf(ctx context.Context) *Run {
	run, _ := ctx.Value(runKey{}).(*Run)
	return run
}

func (r *Run) failure(key string) error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.failed[key]
}

func (r *Run) remember(key string, err error) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.failed[key] = err
	r.mu.Unlock()
}

// begin and end bracket one request to the named source; end records the
// source as cut off when ctx ended the request.
func (r *Run) begin(source string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.waiting[source]++
	r.mu.Unlock()
}

func (r *Run) end(ctx context.Context, source string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.waiting[source]--
	if r.waiting[source] <= 0 {
		delete(r.waiting, source)
	}
	if ctx.Err() != nil && !slices.Contains(r.cutOff, source) {
		r.cutOff = append(r.cutOff, source)
	}
}

// Waiting names the sources the run was still waiting for: those with a
// request in flight, then those whose requests its context cut off.
func (r *Run) Waiting() []string {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var names []string
	for name := range r.waiting {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range r.cutOff {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

// SourceKey names the service's source with its credentials and proxy,
// hashed: equal for services made for the same source.
func (s *NugetService) SourceKey() string {
	switch {
	case s.key != "":
		return s.key
	case s.deferred != nil:
		return sourceKey(s.deferred.source)
	}
	return s.sourceName + "\x00" + s.sourceURL
}
