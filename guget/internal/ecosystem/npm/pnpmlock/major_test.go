package pnpmlock

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// Only pnpm 9 to 12 are compared with pnpm, and pnpm 9 and 12 only from
// the oldest release compared; another is left to it.
func TestBuildLeavesOtherMajors(t *testing.T) {
	for _, c := range []struct {
		major   int
		version string
		why     string
	}{
		{8, "8.15.9", "pnpm 8 is not covered"},
		{9, "9.0.0-rc.0", "pnpm 9.0.0-rc.0 is not covered (pnpm 9 only from 9.0.0)"},
		{13, "13.0.0", "pnpm 13 is not covered"},
		{12, "12.14.0", "pnpm 12.14.0 is not covered (pnpm 12 only from 12.15.0)"},
	} {
		_, err := Build(context.Background(), nil, Input{Lockfile: []byte("lockfileVersion: '9.0'\n"), Major: c.major, Version: c.version})
		if !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), c.why) {
			t.Errorf("pnpm %d %s: %v", c.major, c.version, err)
		}
	}
}

// A pnpm 9 or 12 newer than the newest compared, or one the project does
// not pin exactly, is written as the newest compared.
func TestBuildWritesNewerAndUnpinnedReleases(t *testing.T) {
	for _, c := range []struct {
		major   int
		version string
	}{{9, "9.16.0"}, {9, ""}, {9, "latest"}, {12, "12.31.0"}, {12, "12.99.3"}, {12, ""}} {
		if why := pnpm9Covered(c.version) + pnpm12Covered(c.version); why != "" {
			t.Errorf("pnpm %d %q: %s", c.major, c.version, why)
		}
		in := Input{Lockfile: []byte("lockfileVersion: '9.0'\n"), Major: c.major, Version: c.version,
			Catalogs: map[string]map[string]string{"default": {"a": "^1.0.0"}}}
		if _, err := Build(context.Background(), nil, in); err != nil && strings.Contains(err.Error(), "covered") {
			t.Errorf("pnpm %d %q: %v", c.major, c.version, err)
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
