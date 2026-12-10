// Package parallel runs independent pieces of work at the same time.
//
// Reading many small files is mostly waiting: on Windows each open costs
// a few hundred microseconds, so a workspace of thirty projects spends
// most of a reload waiting on files one at a time.
package parallel

import (
	"runtime"
	"sync"
)

// maxWorkers caps the goroutines For starts, so a large workspace does not
// open hundreds of files at once.
const maxWorkers = 8

// For calls fn(i) for every i in [0, n), several at a time, and returns
// once all have returned. fn must be safe to call concurrently; callers
// keep results in index order by writing to slot i of a slice.
func For(n int, fn func(i int)) {
	workers := min(n, runtime.GOMAXPROCS(0), maxWorkers)
	if workers <= 1 {
		for i := range n {
			fn(i)
		}
		return
	}
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		next int
	)
	take := func() (int, bool) {
		mu.Lock()
		defer mu.Unlock()
		if next >= n {
			return 0, false
		}
		next++
		return next - 1, true
	}
	for range workers {
		wg.Go(func() {
			for i, ok := take(); ok; i, ok = take() {
				fn(i)
			}
		})
	}
	wg.Wait()
}
