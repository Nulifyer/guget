package bunlock

import "testing"

// The name hashes bun.lockb stores for these packages
// (../testdata/bunlockb).
func TestNameHashMatchesBunLockb(t *testing.T) {
	for name, want := range map[string]uint64{
		"a":                       7635334639050086112,
		"ms":                      5228634868375925924,
		"debug":                   14324291119347696526,
		"has-flag":                14617373831546330259,
		"is-number":               17443668381655379754,
		"loose-envify":            3112622411417245442,
		"supports-color":          8283007902753735493,
		"@sindresorhus/is":        5259205820544858727,
		"is-fullwidth-code-point": 11413228031333986220,
	} {
		if got := nameHash(name); got != want {
			t.Errorf("nameHash(%q) = %d, want %d", name, got, want)
		}
	}
}
