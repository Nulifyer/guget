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

const poetryMarkerScript = `import json, sys, functools, gc, signal
from poetry.core.version.markers import parse_marker
from poetry.core.constraints.version import parse_constraint, Version
from poetry.core.packages.utils.utils import get_python_constraint_from_marker
from poetry.core.packages.dependency import Dependency
caches = [f for f in gc.get_objects() if isinstance(f, functools._lru_cache_wrapper)]
def ev(e):
    if isinstance(e, str):
        return parse_marker(e)
    a, b = ev(e[1]), ev(e[2])
    return a.intersect(b) if e[0] == "and" else a.union(b)
def late(*_):
    raise TimeoutError
signal.signal(signal.SIGALRM, late)
python = parse_constraint(">=3.9,<4.0")
for line in open("/w/in"):
    for c in caches:
        c.cache_clear()
    e = json.loads(line)
    signal.setitimer(signal.ITIMER_REAL, 0.5)
    try:
        if "a" in e:
            a, b, v = parse_constraint(e["a"]), parse_constraint(e["b"]), Version.parse(e["v"])
            out = [a, b, a.intersect(b), a.union(b), a.difference(b)]
            e["r"] = [str(x) for x in out] + [str(x.allows(v)) for x in out] + [str(a.allows_all(b)), str(a.allows_any(b)), str(a.has_upper_bound())]
        else:
            m = ev(e["e"])
            d = Dependency("x", "*")
            d.marker = m
            e["r"] = [str(m), str(get_python_constraint_from_marker(m)), str(m.without_extras()), str(m.reduce_by_python_constraint(python)), str(d.python_constraint), ",".join(d.in_extras)]
        signal.setitimer(signal.ITIMER_REAL, 0)
        print(json.dumps(e))
    except Exception as err:
        print(repr(err), line, file=sys.stderr)
`

// TestRecordPoetryMarkers runs random markers and version ranges through
// Poetry and records what it makes of them, for TestPoetryMarkers.
func TestRecordPoetryMarkers(t *testing.T) {
	oracleTool(t)
	r := rand.New(rand.NewSource(1))
	var in strings.Builder
	add := func(c poetryMarkerCase) {
		line, _ := json.Marshal(c)
		in.Write(append(line, '\n'))
	}
	for range 2500 {
		add(poetryMarkerCase{Expr: randomPDMMarker(r, 2)})
	}
	for range 1500 {
		add(poetryMarkerCase{A: randomRange(r), B: randomRange(r), Version: randomVersion(r)})
	}
	dir := t.TempDir()
	putFile(t, filepath.Join(dir, "in"), in.String())
	putFile(t, filepath.Join(dir, "run.py"), poetryMarkerScript)
	out, err := inOracle(dir, nil, "sh", "-c", `$(head -1 $(command -v poetry) | sed 's/^#!//') /w/run.py >/w/out 2>/w/err; tail -3 /w/err`)
	if err != nil {
		t.Fatal(out)
	}
	t.Log(out)
	data, err := os.ReadFile(filepath.Join(dir, "out"))
	if err != nil {
		t.Fatal(err)
	}
	putFile(t, poetryMarkerFile, string(data))
}

func randomVersion(r *rand.Rand) string {
	list := []string{"1.0", "1", "1.2", "1.2.3", "2.0", "2.0.0", "2.1", "0.4", "0.0.3", "3", "1.2.post1", "2.0a1", "2.0rc1", "1.2.dev0", "2.1.dev3", "1.10"}
	return list[r.Intn(len(list))]
}

func randomRange(r *rand.Rand) string {
	one := func() string {
		ops := []string{">=", "<", ">=", "<", "!=", "==", "<=", ">", "~=", "^", "~", ""}
		switch op := ops[r.Intn(len(ops))]; {
		case (op == "==" || op == "!=") && r.Intn(2) == 0:
			return op + []string{"1.*", "1.2.*", "2.0.*", "0.*"}[r.Intn(4)]
		default:
			return op + randomVersion(r)
		}
	}
	text := one()
	for r.Intn(2) == 0 {
		text += []string{",", ",", " || "}[r.Intn(3)] + one()
	}
	return text
}
