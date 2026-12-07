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
	// retry forgets a failed answer once its callers have it, so a later
	// batch asks again (a KeptPlanCache).
	retry bool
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
// under the same WithPlanCache context, failures included (a
// KeptPlanCache asks again after a failure); calls for one key at the
// same time wait for the first. Without a plan cache in ctx,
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
	if entry.err != nil && cache.retry {
		cache.mu.Lock()
		if cache.entries[key] == entry {
			delete(cache.entries, key)
		}
		cache.mu.Unlock()
	}
	value, _ := entry.value.(T)
	return value, entry.err
}

// KeptPlanCache is a plan cache its owner keeps across batches until the
// files may have changed: the TUI keeps one from a reload to the next
// write, so pressing u again on an update MSBuild evaluation refused, or
// updating another package of the same project, does not evaluate the
// project again. Its answers must be keyed by every input a change between
// batches could alter that the owner does not watch, as NuGet keys MSBuild
// evaluation by the project's input revisions. A failure is not kept: the
// next batch asks again.
type KeptPlanCache struct{ cache *planCache }

// NewKeptPlanCache returns an empty KeptPlanCache.
func NewKeptPlanCache() *KeptPlanCache {
	return &KeptPlanCache{&planCache{entries: map[string]*planEntry{}, retry: true}}
}

// WithKeptPlanCache returns ctx with kept as its plan cache, unless ctx
// has one already. A nil kept starts a cache for this batch alone.
func WithKeptPlanCache(ctx context.Context, kept *KeptPlanCache) context.Context {
	if _, ok := ctx.Value(planCacheKey{}).(*planCache); ok || kept == nil {
		return WithPlanCache(ctx)
	}
	return context.WithValue(ctx, planCacheKey{}, kept.cache)
}
