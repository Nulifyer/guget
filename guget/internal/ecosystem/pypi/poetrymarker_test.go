package pypi

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// poetryMarkerCase is a marker expression, as in pdmMarkerCase, or two
// version ranges and a version, and what Poetry makes of them.
type poetryMarkerCase struct {
	Expr    any      `json:"e,omitempty"`
	A       string   `json:"a,omitempty"`
	B       string   `json:"b,omitempty"`
	Version string   `json:"v,omitempty"`
	Result  []string `json:"r,omitempty"`
}

var poetryMarkerFile = filepath.Join("testdata", "lockwrite", "poetry-markers.jsonl")

func (l *poetryLogic) eval(e any) *poetryMarker {
	if s, ok := e.(string); ok {
		return l.parse(s)
	}
	list := e.([]any)
	if list[0] == "and" {
		return l.and(l.eval(list[1]), l.eval(list[2]))
	}
	return l.or(l.eval(list[1]), l.eval(list[2]))
}

func pyBool(b bool) string {
	if b {
		return "True"
	}
	return "False"
}

// TestPoetryMarkers combines markers and version ranges as Poetry did
// (TestRecordPoetryMarkers).
func TestPoetryMarkers(t *testing.T) {
	f, err := os.Open(poetryMarkerFile)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	scan := bufio.NewScanner(f)
	scan.Buffer(nil, 1<<20)
	n, unread, wrong := 0, map[string]int{}, 0
	for scan.Scan() {
		var c poetryMarkerCase
		if err := json.Unmarshal(scan.Bytes(), &c); err != nil {
			t.Fatal(err)
		}
		n++
		var got []string
		why := readLock(func() {
			if c.A != "" {
				a, b := parsePoetrySpec(c.A, false), parsePoetrySpec(c.B, false)
				v, _ := ParseVersion(c.Version)
				out := []poetrySpec{a, b, a.and(b), a.or(b), a.not(b)}
				for _, s := range out {
					got = append(got, s.String())
				}
				for _, s := range out {
					got = append(got, pyBool(s.allows(v)))
				}
				got = append(got, pyBool(a.allowsAll(b)), pyBool(a.allowsAny(b)), pyBool(a.capped()))
				return
			}
			l := newPoetryLogic()
			m := l.eval(c.Expr)
			got = []string{m.String(), l.python(m).String(), l.exclude(m, "extra").String(), l.within(m, parsePoetrySpec(">=3.9,<4.0", false)).String(), l.pythonOf(m).String(), strings.Join(l.extrasOf(m), ",")}
		})
		if why != "" {
			unread[why]++
			continue
		}
		if !slices.Equal(got, c.Result) {
			if wrong++; wrong < 12 {
				t.Errorf("%s\n got %s", scan.Bytes(), fmt.Sprintf("%q", got))
			}
		}
	}
	t.Logf("%d cases, %d different, not read %v", n, wrong, unread)
	if n < 1000 || len(unread) > n/20 {
		t.Error("too few are read")
	}
}
