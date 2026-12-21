package pnpmlock

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// Only pnpm 10 to 12 are compared with pnpm, and pnpm 12 only for the
// releases compared; another is left to it.
func TestBuildLeavesOtherMajors(t *testing.T) {
	for _, c := range []struct {
		major   int
		version string
		why     string
	}{
		{9, "9.15.9", "pnpm 9 is not covered"},
		{13, "13.0.0", "pnpm 13 is not covered"},
		{12, "", "pnpm 12 is covered only when the project pins its exact version"},
		{12, "12.14.0", "pnpm 12.14.0 is not covered (pnpm 12 only from 12.15.0)"},
		{12, "12.31.0", "pnpm 12.31.0 is newer than guget compared with (12.30.1)"},
	} {
		_, err := Build(context.Background(), nil, Input{Lockfile: []byte("lockfileVersion: '9.0'\n"), Major: c.major, Version: c.version})
		if !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), c.why) {
			t.Errorf("pnpm %d %s: %v", c.major, c.version, err)
		}
	}
}
