package pypi

import (
	"bufio"
	"encoding/json"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
)

// pdmMarkerCase is a marker expression and what PDM makes of it: a text for
// a marker, or ["and"|"or", left, right].
type pdmMarkerCase struct {
	Expr any    `json:"e"`
	Text string `json:"r"`
	// Python is what the marker says of the Python version, and Matches
	// whether PDM counts it for a project on Python 3.9 or later.
	Python  string `json:"p"`
	Matches bool   `json:"m"`
	Plain   string `json:"x"` // with the extra "a" asked for
}

var pdmMarkerFile = filepath.Join("testdata", "lockwrite", "pdm-markers.jsonl")

func (l *pdmLogic) eval(e any) *pdmMarker {
	if s, ok := e.(string); ok {
		return l.parse(s)
	}
	list := e.([]any)
	if list[0] == "and" {
		return l.and(l.eval(list[1]), l.eval(list[2]))
	}
	return l.or(l.eval(list[1]), l.eval(list[2]))
}

// TestPDMMarkers combines markers as PDM did (TestRecordPDMMarkers).
func TestPDMMarkers(t *testing.T) {
	f, err := os.Open(pdmMarkerFile)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	scan := bufio.NewScanner(f)
	scan.Buffer(nil, 1<<20)
	n, unread, open := 0, 0, 0
	for scan.Scan() {
		var c pdmMarkerCase
		if err := json.Unmarshal(scan.Bytes(), &c); err != nil {
			t.Fatal(err)
		}
		n++
		var got pdmMarkerCase
		why := readLock(func() {
			l := newPDMLogic()
			m := l.eval(c.Expr)
			got.Text = m.String()
			got.Python = l.python(m).String()
			got.Plain = l.withExtras(m, []string{"a"}).String()
			got.Matches = c.Matches
			if readLock(func() { got.Matches = l.matches(m, parsePDMSpec(">=3.9")) }) != "" {
				open++
			}
		})
		if why != "" {
			unread++
			continue
		}
		if got.Text != c.Text || got.Python != c.Python || got.Matches != c.Matches || got.Plain != c.Plain {
			t.Errorf("%s\n got %q %q %v %q\nwant %q %q %v %q", scan.Bytes(), got.Text, got.Python, got.Matches, got.Plain, c.Text, c.Python, c.Matches, c.Plain)
		}
	}
	if t.Logf("%d markers, %d not read, %d count or not", n, unread, open); n < 1000 || unread > n/20 || open > n/4 {
		t.Error("too few are read")
	}
}

func randomPDMMarker(r *rand.Rand, depth int) any {
	if depth == 0 || r.Intn(4) == 0 {
		return randomMarkerText(r, 1)
	}
	return []any{[]string{"and", "or"}[r.Intn(2)], randomPDMMarker(r, depth-1), randomPDMMarker(r, depth-1)}
}

// randomMarkerText is a marker as a package writes it.
func randomMarkerText(r *rand.Rand, depth int) string {
	if depth > 0 && r.Intn(2) == 0 {
		op := []string{" and ", " or "}[r.Intn(2)]
		a, b := randomMarkerText(r, depth-1), randomMarkerText(r, depth-1)
		if r.Intn(2) == 0 {
			a = "(" + a + ")"
		}
		if r.Intn(2) == 0 {
			b = "(" + b + ")"
		}
		return a + op + b
	}
	pick := func(list ...string) string { return list[r.Intn(len(list))] }
	switch r.Intn(9) {
	case 0, 1, 2:
		return "python_version " + pick("<", ">=", "<", ">=", ">", "<=", "==", "!=") + ` "` + pick("3.8", "3.9", "3.10", "3.11", "3.12", "3") + `"`
	case 3:
		return "python_full_version " + pick("<", ">=", ">", "<=", "==", "!=") + ` "` + pick("3.9.1", "3.10.0", "3.11.0", "3.11.4", "3.12") + `"`
	case 4, 5:
		return "sys_platform " + pick("==", "==", "!=") + ` "` + pick("win32", "linux", "darwin", "cygwin") + `"`
	case 6:
		return pick("platform_system", "os_name", "platform_python_implementation", "platform_machine") + pick(" == ", " != ") + `"` + pick("Windows", "nt", "PyPy", "arm64") + `"`
	case 7:
		return `extra == "` + pick("a", "b") + `"`
	}
	return pick(`python_version in "3.9 3.10"`, `python_version not in "3.9, 3.11"`, `sys_platform in "win32 linux"`, `python_version == "3.10.*"`, `python_version ~= "3.9"`,
		`sys_platform not in "win32"`, `python_version >= "3.10.1"`)
}
