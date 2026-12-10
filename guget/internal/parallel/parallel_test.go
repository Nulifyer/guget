package parallel

import (
	"sync/atomic"
	"testing"
)

func TestForCallsEveryIndexOnce(t *testing.T) {
	for _, n := range []int{0, 1, 2, 7, 100} {
		calls := make([]atomic.Int32, n)
		For(n, func(i int) { calls[i].Add(1) })
		for i := range calls {
			if got := calls[i].Load(); got != 1 {
				t.Fatalf("n=%d: index %d called %d times", n, i, got)
			}
		}
	}
}

func TestForRunsAtMostMaxWorkersAtOnce(t *testing.T) {
	var running, peak atomic.Int32
	release := make(chan struct{})
	started := make(chan struct{}, 64)
	done := make(chan struct{})
	go func() {
		For(64, func(int) {
			now := running.Add(1)
			for {
				old := peak.Load()
				if now <= old || peak.CompareAndSwap(old, now) {
					break
				}
			}
			started <- struct{}{}
			<-release
			running.Add(-1)
		})
		close(done)
	}()
	<-started
	close(release)
	<-done
	if got := peak.Load(); got > maxWorkers {
		t.Fatalf("%d calls ran at once, want at most %d", got, maxWorkers)
	}
}
