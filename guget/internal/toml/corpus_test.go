package toml

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCorpus checks every TOML file under $GUGET_TOML_CORPUS (a directory of
// real repositories): each string Parse reports must be the value Decode
// reads at that path, and rewriting it with ReplaceString must leave a
// document that reads back the new value.
func TestCorpus(t *testing.T) {
	root := os.Getenv("GUGET_TOML_CORPUS")
	if root == "" {
		t.Skip()
	}
	files, values, rewrites := 0, 0, 0
	filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".toml") && !strings.HasSuffix(path, ".lock") {
			return nil
		}
		data, _ := os.ReadFile(path)
		var m map[string]any
		if Decode(data, &m) != nil {
			return nil // Cargo.lock v1 etc. are TOML; JSON locks are not
		}
		files++
		doc, err := Parse(data)
		if err != nil {
			t.Errorf("%s: Parse failed but Decode passed: %v", path, err)
			return nil
		}
		for _, v := range doc.Values {
			if v.Kind != String {
				continue
			}
			values++
			if got := lookup(m, v.Path); got != v.Text {
				t.Errorf("%s %v: Parse %q, Decode %v", path, v.Path, v.Text, got)
			}
			if rewrites < 20000 {
				out, err := ReplaceString(data, v, "9.9.9")
				if err != nil {
					t.Errorf("%s %v: %v", path, v.Path, err)
					continue
				}
				again, err := Parse(out)
				if err != nil {
					t.Errorf("%s %v: rewrite breaks the file: %v", path, v.Path, err)
					continue
				}
				if w, _ := again.Get(v.Path...); w.Text != "9.9.9" {
					t.Errorf("%s %v: rewrite reads %q", path, v.Path, w.Text)
				}
				rewrites++
			}
		}
		return nil
	})
	t.Logf("%d files, %d strings, %d rewrites", files, values, rewrites)
}

func lookup(m any, path []string) any {
	for _, seg := range path {
		if IsIndex(seg) {
			var i int
			for _, c := range seg[1 : len(seg)-1] {
				i = i*10 + int(c-'0')
			}
			list, ok := m.([]any)
			if !ok {
				if tables, ok := m.([]map[string]any); ok && i < len(tables) {
					m = tables[i]
					continue
				}
				return nil
			}
			if i >= len(list) {
				return nil
			}
			m = list[i]
			continue
		}
		table, ok := m.(map[string]any)
		if !ok {
			return nil
		}
		m = table[seg]
	}
	return m
}
