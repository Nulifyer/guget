package pnpmlock

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRoundTrip reads lockfiles pnpm 10 and 11 wrote for real projects and
// writes them again: the bytes must not change.
func TestRoundTrip(t *testing.T) {
	files, _ := filepath.Glob("testdata/roundtrip/*.yaml")
	if len(files) == 0 {
		t.Fatal("no lockfiles under testdata/roundtrip")
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			data, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			n, err := Parse(data)
			if err != nil {
				t.Fatal(err)
			}
			Sort(n)
			out, err := Write(n)
			if err != nil {
				t.Fatal(err)
			}
			if string(out) != string(data) {
				t.Errorf("round trip differs:\n%s", firstDiff(string(data), string(out)))
			}
		})
	}
}

func firstDiff(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := 0; i < len(w) || i < len(g); i++ {
		var a, b string
		if i < len(w) {
			a = w[i]
		}
		if i < len(g) {
			b = g[i]
		}
		if a != b {
			lo := max(0, i-3)
			return "line " + itoa(i+1) + ":\nwant: " + strings.Join(w[lo:min(len(w), i+3)], "\n      ") + "\ngot:  " + strings.Join(g[lo:min(len(g), i+3)], "\n      ")
		}
	}
	return ""
}

func itoa(i int) string {
	s := ""
	for i > 0 || s == "" {
		s = string(rune('0'+i%10)) + s
		i /= 10
	}
	return s
}
