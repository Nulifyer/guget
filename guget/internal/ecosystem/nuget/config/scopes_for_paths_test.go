package config

import (
	"path/filepath"
	"slices"
	"testing"
)

// The scopes of many paths are each one's, wherever in the list it comes.
func TestScopesForPathsFindsEveryScope(t *testing.T) {
	path := func(name string) string { return filepath.Clean("/w/" + name) }
	m := &PackageSourceMapping{scopes: make([]sourceScope, 3),
		projects:  map[string]int{path("a"): 0, path("b"): 1, path("c"): 2},
		importers: map[string][]int{path("shared"): {0, 2}}}
	for _, tc := range []struct {
		paths []string
		want  []int
	}{
		{nil, []int{WorkspaceScope}},
		{[]string{"unknown"}, []int{WorkspaceScope}},
		{[]string{"a", "a", "unknown", "c"}, []int{0, 2}},
		{[]string{"shared", "a", "b"}, []int{0, 1, 2}},
		{[]string{"c", "b", "a", "c"}, []int{0, 1, 2}},
	} {
		var paths []string
		for _, name := range tc.paths {
			paths = append(paths, path(name))
		}
		if got := m.ScopesForPaths(paths...); !slices.Equal(got, tc.want) {
			t.Errorf("%v: scopes %v, want %v", tc.paths, got, tc.want)
		}
	}
	if got := (*PackageSourceMapping)(nil).ScopesForPaths(path("a")); !slices.Equal(got, []int{WorkspaceScope}) {
		t.Errorf("without a mapping: %v", got)
	}
}
