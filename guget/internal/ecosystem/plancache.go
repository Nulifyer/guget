package ecosystem

import (
	"context"
	"sync"
)

// planCacheKey is the context key of a plan cache.
type planCacheKey struct{}

// planCache holds the answers PlanCached computed under one context.
type planCache struct {
	mu      sync.Mutex
	entries map[string]*planEntry
}

type planEntry struct {
	once  sync.Once
	value any
	err   error
}

// WithPlanCache returns ctx with a cache the plans made under it share.
// An adapter keeps there what it learns about a project that the plans
// themselves do not change, such as NuGet's MSBuild evaluation of a
// project file, so a batch of plans for one project (T's fix plan for each
// vulnerable transitive package) evaluates the project once, not once per
// plan. A plan writes nothing, so what it read stays true until the
// batch ends; the cache ends with ctx's caller, and a later batch starts
// a new one.
func WithPlanCache(ctx context.Context) context.Context {
	if _, ok := ctx.Value(planCacheKey{}).(*planCache); ok {
		return ctx
	}
	return context.WithValue(ctx, planCacheKey{}, &planCache{entries: map[string]*planEntry{}})
}

// PlanCached is compute's answer for key, computed once for every call
// under the same WithPlanCache context, failures included; calls for one
// key at the same time wait for the first. Without a plan cache in ctx,
// compute runs every time.
func PlanCached[T any](ctx context.Context, key string, compute func() (T, error)) (T, error) {
	cache, ok := ctx.Value(planCacheKey{}).(*planCache)
	if !ok {
		return compute()
	}
	cache.mu.Lock()
	entry := cache.entries[key]
	if entry == nil {
		entry = &planEntry{}
		cache.entries[key] = entry
	}
	cache.mu.Unlock()
	entry.once.Do(func() { entry.value, entry.err = compute() })
	value, _ := entry.value.(T)
	return value, entry.err
}
