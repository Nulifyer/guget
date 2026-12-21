//go:build integration

package pypi

import (
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestRecordUVMarkers runs random expressions through uv's marker crate
// and records what it prints in testdata/uvmarkers.txt. GUGET_MARKER_PROBE
// names a command that runs the probe built from
// testdata/lockwrite/markerprobe against uv 0.14.0's crates.
func TestRecordUVMarkers(t *testing.T) {
	probe := os.Getenv("GUGET_MARKER_PROBE")
	if probe == "" {
		t.Skip("set GUGET_MARKER_PROBE to record uv's markers")
	}
	r := rand.New(rand.NewSource(1))
	exprs := append([]string(nil), fixedMarkerExprs...)
	for range 3000 {
		exprs = append(exprs, randomSexpr(r, 4))
	}
	for range 400 {
		exprs = append(exprs, randomSexpr(r, 6))
	}
	var in strings.Builder
	for _, e := range exprs {
		in.WriteString("show " + e + "\n")
	}
	cmd := exec.Command(probe)
	cmd.Stdin = strings.NewReader(in.String())
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(lines) != len(exprs) {
		t.Fatalf("%d answers for %d expressions", len(lines), len(exprs))
	}
	var b strings.Builder
	b.WriteString("# expression\tuv 0.14.0\n")
	for i, e := range exprs {
		b.WriteString(e + "\t" + lines[i] + "\n")
	}
	if err := os.WriteFile(filepath.Join("testdata", "uvmarkers.txt"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}
