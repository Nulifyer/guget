package pypi

import (
	"testing"
)

// TestArraysRoundTrip checks that both array models (uv's toml_edit and
// Poetry's tomlkit) give back exactly the text they read, so an edit
// changes only what it means to.
func TestArraysRoundTrip(t *testing.T) {
	arrays := []string{
		`[]`,
		`[ ]`,
		`["a"]`,
		`["a", "b"]`,
		`["a","b",]`,
		"[\n    \"a\",\n    \"b\",\n]",
		"[\n  # leading\n  \"rich>=13\",\n\n  \"zope\", # zz\n  \"idna\" ,  # after\n]",
		"[ # open\n\t\"a\" # no comma\n]",
		"['single', \"double\", '''multi''']",
		"[\r\n    \"a\",\r\n]",
	}
	for _, raw := range arrays {
		te, err := parseTEArray(raw)
		if err != nil {
			t.Errorf("parseTEArray(%q): %v", raw, err)
		} else if got := te.render(); got != raw {
			t.Errorf("toml_edit round trip of %q gave %q", raw, got)
		}
		tk, err := parseTKArray(raw)
		if err != nil {
			t.Errorf("parseTKArray(%q): %v", raw, err)
		} else if got := tk.render(); got != raw {
			t.Errorf("tomlkit round trip of %q gave %q", raw, got)
		}
	}
	for _, bad := range []string{`["a"`, `"a"]`} {
		if _, err := parseTEArray(bad); err == nil {
			t.Errorf("parseTEArray(%q) succeeded", bad)
		}
	}
}
