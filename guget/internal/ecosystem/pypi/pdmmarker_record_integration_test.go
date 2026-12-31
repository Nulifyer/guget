//go:build integration

package pypi

import (
	"encoding/json"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const pdmMarkerScript = `import json, sys, functools, gc, signal
from pdm.models.markers import get_marker, EnvSpec
from pdm.models.specifiers import PySpecSet
caches = [f for f in gc.get_objects() if isinstance(f, functools._lru_cache_wrapper)]
def ev(e):
    if isinstance(e, str):
        return get_marker(e)
    a, b = ev(e[1]), ev(e[2])
    return a & b if e[0] == "and" else a | b
def late(*_):
    raise TimeoutError
signal.signal(signal.SIGALRM, late)
spec = EnvSpec.from_spec(">=3.9")
for line in open("/w/in"):
    for c in caches:
        c.cache_clear()
    e = json.loads(line)
    signal.setitimer(signal.ITIMER_REAL, 0.5)
    try:
        m = ev(e)
        print(json.dumps({"e": e, "r": str(m), "p": str(m.split_pyspec()[1]._logic), "m": m.matches(spec), "x": str(m.evaluate_extras(["a"]))}))
    except Exception as err:
        print(repr(err), line, file=sys.stderr)
`

// TestRecordPDMMarkers runs random markers through PDM and records what it
// makes of them, for TestPDMMarkers. Those that differ with Python's hash
// seed are left out.
func TestRecordPDMMarkers(t *testing.T) {
	oracleTool(t)
	r := rand.New(rand.NewSource(1))
	var in strings.Builder
	for range 2500 {
		line, _ := json.Marshal(randomPDMMarker(r, 2))
		in.Write(append(line, '\n'))
	}
	dir := t.TempDir()
	putFile(t, filepath.Join(dir, "in"), in.String())
	putFile(t, filepath.Join(dir, "run.py"), pdmMarkerScript)
	var runs [2][]string
	for i, seed := range []string{"1", "2"} {
		out, err := inOracle(dir, []string{"PYTHONHASHSEED=" + seed}, "sh", "-c", `$(head -1 $(command -v pdm) | sed 's/^#!//') /w/run.py >/w/out 2>/w/err; tail -3 /w/err`)
		if err != nil {
			t.Fatal(out)
		}
		t.Log(out)
		data, err := os.ReadFile(filepath.Join(dir, "out"))
		if err != nil {
			t.Fatal(err)
		}
		runs[i] = strings.SplitAfter(string(data), "\n")
	}
	again := map[string]bool{}
	for _, line := range runs[1] {
		again[line] = true
	}
	var kept strings.Builder
	for _, line := range runs[0] {
		if again[line] {
			kept.WriteString(line)
		} else {
			t.Logf("depends on the hash seed, or takes long: %s", line)
		}
	}
	putFile(t, pdmMarkerFile, kept.String())
}
