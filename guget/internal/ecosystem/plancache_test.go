package ecosystem

import (
	"context"
	"errors"
	"sync"
	"testing"
)

// Under one plan cache each key is computed once, a failure included, and
// calls at the same time wait for the first; without one, every call
// computes.
func TestPlanCachedComputesEachKeyOncePerCache(t *testing.T) {
	calls := map[string]int{}
	var mu sync.Mutex
	compute := func(key string, err error) func() (string, error) {
		return func() (string, error) {
			mu.Lock()
			calls[key]++
			mu.Unlock()
			return "answer " + key, err
		}
	}
	ctx := WithPlanCache(context.Background())
	if WithPlanCache(ctx) != ctx {
		t.Fatal("a nested plan cache replaced the outer one")
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got, err := PlanCached(ctx, "a", compute("a", nil)); got != "answer a" || err != nil {
				t.Errorf("got %q, %v", got, err)
			}
		}()
	}
	wg.Wait()
	failed := errors.New("no")
	for range 2 {
		if _, err := PlanCached(ctx, "b", compute("b", failed)); err != failed {
			t.Fatalf("err %v", err)
		}
	}
	for range 2 {
		PlanCached(context.Background(), "c", compute("c", nil))
	}
	if calls["a"] != 1 || calls["b"] != 1 || calls["c"] != 2 {
		t.Fatalf("calls %v", calls)
	}
	// A new cache computes again.
	PlanCached(WithPlanCache(context.Background()), "a", compute("a", nil))
	if calls["a"] != 2 {
		t.Fatalf("calls %v", calls)
	}
}
