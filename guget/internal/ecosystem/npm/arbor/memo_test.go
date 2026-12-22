package arbor

import (
	"fmt"
	"testing"
)

func TestMemoStaysBounded(t *testing.T) {
	var m memo[string, int]
	calls := 0
	for i := range 3 * maxMemo {
		m.get(fmt.Sprint(i), func() int { calls++; return i })
	}
	n := 0
	m.m.Range(func(any, any) bool { n++; return true })
	if n > maxMemo {
		t.Errorf("%d entries kept, want at most %d", n, maxMemo)
	}
	calls = 0
	if v := m.get("x", func() int { calls++; return 7 }); v != 7 || m.get("x", func() int { calls++; return 8 }) != 7 || calls != 1 {
		t.Errorf("get(x) = %d after %d computes, want 7 once", v, calls)
	}
}

func TestRangeCachesAreMemos(t *testing.T) {
	loose, specs := looseRanges.n.Load(), parsedSpecs.n.Load()
	looseRange("^1.2.3-memo-test")
	parseSpec("memo-test", "^1.2.3")
	if looseRanges.n.Load() == loose || parsedSpecs.n.Load() == specs {
		t.Error("the range caches do not count what they keep")
	}
}
