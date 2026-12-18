package gomod

import (
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// Search's versions are pkg.go.dev's. When GOPROXY does not start with
// the public proxy, the output says so, naming the proxy by host only.
func TestSearchNoteNamesAnotherProxy(t *testing.T) {
	for _, tc := range []struct{ goproxy, want string }{
		{"", ""},
		{DefaultProxy, ""},
		{"https://proxy.golang.org", ""},
		{"off", ""},
		{"direct", "versions from pkg.go.dev, not GOPROXY (direct)"},
		{"https://alice:s3cret@goproxy.corp.example/mod,direct", "versions from pkg.go.dev, not GOPROXY (goproxy.corp.example)"},
	} {
		a := New(Options{Env: envOf(map[string]string{"GOPROXY": tc.goproxy})})
		if got := a.SearchNote(ecosystem.Project{}); got != tc.want {
			t.Errorf("GOPROXY=%q: SearchNote = %q, want %q", tc.goproxy, got, tc.want)
		}
	}
}
