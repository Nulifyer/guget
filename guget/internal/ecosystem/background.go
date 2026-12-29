package ecosystem

import (
	"context"
	"sync"
)

type backgroundKey struct{}

// WithBackground marks ctx for reads nobody waits for. An adapter keeps their
// requests to a share of what it asks a source at once, so that the rest is
// free for what the user does.
func WithBackground(ctx context.Context) context.Context {
	return context.WithValue(ctx, backgroundKey{}, true)
}

// InBackground reports whether ctx was marked by WithBackground.
func InBackground(ctx context.Context) bool {
	marked, _ := ctx.Value(backgroundKey{}).(bool)
	return marked
}

// FailedReads remembers the packages the ReadForUpdate calls that share it
// could not read. None of them asks for one again, and each reports those it
// needs. A nil one remembers nothing.
type FailedReads struct {
	mu   sync.Mutex
	errs map[string]error
}

// Add records that the package key, in the adapter's own form, failed.
func (f *FailedReads) Add(key string, err error) {
	if f == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.errs == nil {
		f.errs = map[string]error{}
	}
	f.errs[key] = err
}

// Err is why key failed, or nil.
func (f *FailedReads) Err(key string) error {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.errs[key]
}

type failedReadsKey struct{}

// WithFailedReads has the ReadForUpdate calls given ctx share f.
func WithFailedReads(ctx context.Context, f *FailedReads) context.Context {
	return context.WithValue(ctx, failedReadsKey{}, f)
}

// FailedReadsOf is what WithFailedReads gave ctx, or nil.
func FailedReadsOf(ctx context.Context) *FailedReads {
	f, _ := ctx.Value(failedReadsKey{}).(*FailedReads)
	return f
}
