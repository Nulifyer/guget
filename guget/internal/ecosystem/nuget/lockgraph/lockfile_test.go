package lockgraph

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every lock file restore wrote for the nuget package's scenarios reads
// and writes back byte for byte.
func TestLockfileRoundTrip(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "testdata", "lockwrite", "*", "*.lock[0-9].json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no recorded lock files: %v", err)
	}
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		lock, err := Parse(data)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		if got := string(lock.Marshal("\n")); got != string(data) {
			t.Errorf("%s written back differs:\n%s", path, got)
		}
	}
}

func TestParseRefusesOtherVersions(t *testing.T) {
	for _, data := range []string{`{"version": 3, "dependencies": {}}`, `[]`, `{"version": 1, "dependencies": {"net8.0": {"A": {"type": "Direct", "extra": 1}}}}`} {
		if _, err := Parse([]byte(data)); err == nil {
			t.Errorf("Parse(%s) took it", data)
		}
	}
}

func TestMarshalEscapesAsNewtonsoft(t *testing.T) {
	lock := &Lockfile{Version: 1, Targets: []Target{{Name: "net8.0", Entries: []Entry{{ID: `A"<b>'&`, Type: TypeDirect, Requested: "[1.0.0, )", Resolved: "1.0.0"}}}}}
	if got := string(lock.Marshal("\n")); !strings.Contains(got, `"A\"<b>'&": {`) {
		t.Errorf("escaped as\n%s", got)
	}
}
