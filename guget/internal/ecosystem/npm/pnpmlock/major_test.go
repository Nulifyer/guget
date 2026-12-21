package pnpmlock

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// Only pnpm 10 and 11 are compared with pnpm; another major is left to it.
func TestBuildLeavesOtherMajors(t *testing.T) {
	for _, major := range []int{9, 12} {
		_, err := Build(context.Background(), nil, Input{Lockfile: []byte("lockfileVersion: '9.0'\n"), Major: major})
		if !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "is not covered") {
			t.Errorf("pnpm %d: %v", major, err)
		}
	}
}
