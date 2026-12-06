package npm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readOutput(t *testing.T, file string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "peers", file))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
}

// npm's real output, as captured in testdata/peers, says which peer
// dependency it overrode to update the lockfile.
func TestPeerWarningsReadNPMsOutput(t *testing.T) {
	for _, tc := range []struct{ file, want string }{
		{"npm-11.21.3-overriding.txt", "npm warns: @tanstack/react-query needs peer react@^18.0.0 (+1 more)"},
		{"npm-11.21.3-clean.txt", ""},
	} {
		got, how, _ := strings.Cut(peerWarnings(readOutput(t, tc.file)), "; ")
		if got != tc.want || (got == "") != (how == "") {
			t.Errorf("%s: %q; %q, want %q", tc.file, got, how, tc.want)
		}
	}
}

// npm 6 worded it differently, and so does npm ls.
func TestPeerWarningsReadOlderWordings(t *testing.T) {
	for _, tc := range []struct {
		line, want string
	}{
		{"npm WARN @tanstack/react-query@5.24.1 requires a peer of react@^18.0.0 but none is installed. You must install peer dependencies yourself.", "npm warns: @tanstack/react-query needs peer react@^18.0.0"},
		{"npm WARN peer dep missing: react@^18.0.0, required by @tanstack/react-query@5.24.1", "npm warns: @tanstack/react-query needs peer react@^18.0.0"},
		// Other warnings are no peer warnings.
		{`npm warn Unknown env config "store-dir". This will stop working in the next major version of npm.`, ""},
		{"npm warn deprecated inflight@1.0.6: This module is not supported", ""},
	} {
		got, _, _ := strings.Cut(peerWarnings([]string{tc.line}), "; ")
		if got != tc.want {
			t.Errorf("%q: %q, want %q", tc.line, got, tc.want)
		}
	}
}
