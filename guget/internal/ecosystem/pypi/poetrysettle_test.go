package pypi

import "testing"

// The texts are poetry-core's for create_from_pep_508: 1.4 to 2.2 write a
// version as published, 2.3 and 2.4 normalize it, 2.5 drops .dev0 too.
func TestPoetryRangeByVersion(t *testing.T) {
	v1, v22, v24, v25 := &poetryLockFile{v1: true, minor: 8}, &poetryLockFile{minor: 2}, &poetryLockFile{minor: 4}, &poetryLockFile{minor: 5}
	for _, tc := range []struct {
		l          *poetryLockFile
		spec, want string
	}{
		{v1, "<2.0a.0,>=1.12.36", ">=1.12.36,<2.0a.0"},
		{v22, "<2.0a.0,>=1.12.36", ">=1.12.36,<2.0a.0"},
		{v24, "<2.0a.0,>=1.12.36", ">=1.12.36,<2.0a0"},
		{v25, "<2.0a.0,>=1.12.36", ">=1.12.36,<2.0a0"},
		{v22, "<3.0.0dev,>=1.0", ">=1.0,<3.0.0dev"},
		{v24, "<3.0.0dev,>=1.0", ">=1.0,<3.0.0.dev0"},
		{v25, "<3.0.0dev,>=1.0", ">=1.0,<3.0.0"},
		{v25, "<3.0.0dev1,>=1", ">=1,<3.0.0.dev1"},
		{v25, "!=1.5.7,>=1.5.6", ">=1.5.6,!=1.5.7"},
		{v24, "!=1.5.7,>=1.5.6", ""},
		{v25, "==1.0", "1.0"},
		{v25, "~=1.0", ""},
	} {
		got, ok := tc.l.dependencyRange(tc.spec)
		if !ok {
			got = ""
		}
		if got != tc.want {
			t.Errorf("v1=%v 2.%d %s: %q, want %q", tc.l.v1, tc.l.minor, tc.spec, got, tc.want)
		}
	}
}
