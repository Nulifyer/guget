package ecosystem_test

import (
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

func TestPendingAt(t *testing.T) {
	list := func(texts ...string) []string { return texts }
	for _, c := range []struct {
		name     string
		was, now []string
		at, want int
		gone     bool
		fails    bool
	}{
		{"unchanged", list("a", "b"), list("a", "b"), 1, 1, false, false},
		{"edited in place", list("a", "b"), list("a", "c"), 1, 1, false, false},
		{"another went", list("a", "b"), list("b"), 1, 0, false, false},
		{"it went", list("a", "b"), list("b"), 0, 0, true, false},
		{"all went", list("a"), nil, 0, 0, true, false},
		{"the earlier twin went", list("a", "a"), list("a"), 1, 0, false, false},
		{"it is the earlier twin", list("a", "a"), list("a"), 0, 0, true, false},
		{"one went, one changed", list("a", "b", "c"), list("b", "d"), 0, 0, false, true},
	} {
		at, gone, err := ecosystem.PendingAt(c.was, c.now, c.at)
		if (err != nil) != c.fails || err == nil && (gone != c.gone || !gone && at != c.want) {
			t.Errorf("%s: %d, %v, %v", c.name, at, gone, err)
		}
	}
}
