package pnpmlock

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// Only pnpm 9 to 12 are compared with pnpm, and pnpm 9 and 12 only for
// the releases compared; another is left to it.
func TestBuildLeavesOtherMajors(t *testing.T) {
	for _, c := range []struct {
		major   int
		version string
		why     string
	}{
		{8, "8.15.9", "pnpm 8 is not covered"},
		{9, "", "pnpm 9 is covered only when the project pins its exact version"},
		{9, "9.0.0-rc.0", "pnpm 9.0.0-rc.0 is not covered (pnpm 9 only from 9.0.0 to 9.15.9)"},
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

// pnpm 9 reads catalogs only from 9.5.0.
func TestBuildLeavesCatalogsBeforePnpm95(t *testing.T) {
	in := Input{Lockfile: []byte("lockfileVersion: '9.0'\n"), Major: 9, Version: "9.4.0",
		Catalogs: map[string]map[string]string{"default": {"a": "^1.0.0"}}}
	_, err := Build(context.Background(), nil, in)
	if !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "pnpm 9.4.0 reads no catalogs (pnpm 9 only from 9.5.0)") {
		t.Errorf("got %v", err)
	}
}
