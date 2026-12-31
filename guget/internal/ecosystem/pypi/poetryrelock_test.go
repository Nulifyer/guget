package pypi

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The oracle has Poetry 2.5 alone, so a lockfile of an earlier Poetry 2 is
// left when an edit adds or drops packages, and is written as before when old
// entries only move.
func TestPoetryRelockOfEarlierPoetry2(t *testing.T) {
	scenarios := poetryScenarios()
	for name, refuse := range map[string]string{
		"add a package that brings in others":     "brotli is not locked, and Poetry 2.3 is not one guget adds packages for",
		"remove a package that brought in others": "brotli is no longer required, and Poetry 2.3 is not one guget drops packages for",
		"remove a dependency":                     "",
		"move that changes requirements":          "typing-extensions is no longer required, and Poetry 2.3 is not one guget drops packages for",
		"stale companions of one edit":            "",
		"stale entry below a new range":           "",
	} {
		t.Run(name, func(t *testing.T) {
			sc := scenarios[slices.IndexFunc(scenarios, func(sc lockScenario) bool { return sc.name == name })]
			sc.refuse = refuse
			read := func(file string) []byte {
				data, err := os.ReadFile(filepath.Join(lockGolden("poetry", name), file))
				if err != nil {
					t.Fatal(err)
				}
				return []byte(strings.Replace(string(data), "Poetry 2.5.3", "Poetry 2.3.1", 1))
			}
			replayFixedLock(t, "poetry.lock", sc, read("lock0"), read("lock1"), nil)
		})
	}
}

// Poetry reads a version's metadata from a wheel for any Python first.
func TestPoetryWheels(t *testing.T) {
	v, _ := ParseVersion("1.0")
	page := &projectPage{}
	for _, name := range []string{"a-1.0.tar.gz", "a-1.0-cp312-cp312-win32.whl", "a-1.0-cp313-cp313-win32.whl", "a-1.0-py2-none-any.whl", "a-1.0-py3-none-any.whl", "a-1.0-py2.py3-none-any.whl"} {
		page.files = append(page.files, distFile{filename: name, url: "https://example.test/" + name, version: "1.0"})
	}
	both, any2, any3, first, sdist := poetryWheels(page, v)
	for i, f := range []*distFile{sdist, first, any2, any3, both} {
		if want := page.files[[]int{0, 1, 3, 4, 5}[i]].filename; f == nil || f.filename != want {
			t.Errorf("%d: %v, want %s", i, f, want)
		}
	}
}
