package pnpmlock

import (
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// Every entry has a range that can match and releases that can be compared:
// one that does not parse would be left out without a word.
func TestCompatEntries(t *testing.T) {
	if len(compatEntries()) == 0 {
		t.Fatal("no entries")
	}
	for name, entries := range compatEntries() {
		for _, e := range entries {
			if _, err := npmsemver.ParseRange(e.Range); err != nil {
				t.Errorf("%s: range %q: %v", name, e.Range, err)
			}
			for _, first := range []string{e.Pnpm, e.Yarn} {
				if _, ok := parseVersion(first); !ok && first != "" && first != "none" {
					t.Errorf("%s: release %q", name, first)
				}
			}
			if len(e.Dependencies)+len(e.OptionalDependencies)+len(e.PeerDependencies)+len(e.OptionalPeers) == 0 {
				t.Errorf("%s@%s adds nothing", name, e.Range)
			}
		}
	}
}

// An unpinned project may run a pnpm 11 from before an entry.
func TestCompatSinceUnpinned(t *testing.T) {
	m := &Manifest{Name: "notistack", Version: "3.0.1"}
	for _, c := range []struct {
		major   int
		version string
		adds    bool
		refused bool
	}{
		{10, "", false, false},
		{11, "", false, true},
		{12, "", true, false},
		{11, "11.29.1", true, false},
		{10, "10.34.10", false, false},
	} {
		got, err := Input{Major: c.major, Version: c.version}.extend(m)
		if (err != nil) != c.refused || err == nil && (len(got.Dependencies) > 0) != c.adds {
			t.Errorf("pnpm %d %q: %+v, %v", c.major, c.version, got, err)
		}
	}
	if len(m.Dependencies) > 0 {
		t.Error("the registry's manifest was changed")
	}
}
