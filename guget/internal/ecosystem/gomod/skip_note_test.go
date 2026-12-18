package gomod

import (
	"strings"
	"testing"
)

// Each deliberate skip route gives reads as one, naming the setting and,
// where it lifts the skip, GUGET_GO_LIST=1; a failure does not.
func TestSkipNoteReadsTheDeliberateSkips(t *testing.T) {
	env := func(vars map[string]string) *goEnv {
		return &goEnv{lookup: func(key string) string { return vars[key] }}
	}
	for _, test := range []struct {
		name    string
		vars    map[string]string
		setting string
		optIn   bool
	}{
		{"goprivate", map[string]string{"GOPRIVATE": "corp.example", "GOPROXY": DefaultProxy}, "GOPRIVATE", true},
		{"gonoproxy", map[string]string{"GONOPROXY": "corp.example", "GOPROXY": DefaultProxy}, "GONOPROXY", true},
		{"direct only", map[string]string{"GOPROXY": "direct"}, "GOPROXY", true},
		{"off", map[string]string{"GOPROXY": "off"}, "GOPROXY=off", false},
	} {
		r := env(test.vars).route("corp.example/lib")
		note, ok := SkipNote(r.reason)
		if !ok || !strings.Contains(note, test.setting) || strings.Contains(note, DirectEnv+"=1") != test.optIn {
			t.Errorf("%s: SkipNote(%q) = %q, %v", test.name, r.reason, note, ok)
		}
		if note, ok := SkipNote("corp.example/lib: " + r.reason); !ok {
			t.Errorf("%s: a reason after the module path is not read: %q", test.name, note)
		}
	}
	for _, failure := range []string{"proxy.golang.org: 404 Not Found", "dial tcp: lookup proxy.golang.org: no such host", ""} {
		if note, ok := SkipNote(failure); ok {
			t.Errorf("SkipNote(%q) = %q, a failure read as a skip", failure, note)
		}
	}
}
