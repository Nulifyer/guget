package main

import (
	"testing"
	"time"
)

// A file copied shortly before a load has a baseline, so the watcher does
// not reload for it; one the load may have read too early has none.
func TestWrittenDuring(t *testing.T) {
	started := time.Unix(1_700_000_000, 500_000_000)
	for _, test := range []struct {
		name   string
		offset time.Duration
		want   bool
	}{
		{"after the start", time.Millisecond, true},
		{"within a clock step", -5 * time.Millisecond, true},
		{"copied just before", -200 * time.Millisecond, false},
		{"whole seconds, this second", -500 * time.Millisecond, true},
		{"stamped by another clock", 5 * time.Hour, false},
		{"whole seconds, long ago", -5500 * time.Millisecond, false},
	} {
		if got := writtenDuring(started.Add(test.offset).UnixNano(), started, started.Add(time.Second)); got != test.want {
			t.Errorf("%s: %v, want %v", test.name, got, test.want)
		}
	}
}
