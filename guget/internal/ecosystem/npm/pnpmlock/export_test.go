package pnpmlock

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/npm/locktest"
)

// RecordedLocks are pnpm's lockfile scenarios.
func RecordedLocks(t *testing.T, handler func(func(name string) []byte) http.Handler) []locktest.Recorded {
	var out []locktest.Recorded
	for _, sc := range scenarios {
		for _, major := range majorsOf(sc) {
			m := strconv.Itoa(major)
			read := func(name string) string {
				data, _ := os.ReadFile(filepath.Join("testdata", "scenarios", sc.name, name))
				return string(data)
			}
			rec := locktest.Recorded{Name: sc.name + "/" + m, Lockfile: "pnpm-lock.yaml", Manager: "pnpm@" + sc.pnpmVersion(major),
				Before: sc.filesAt(sc.files, major), After: stage1Files(t, sc, major), Fresh: read("lock0." + m + ".yaml"),
				Handler: func(stage int) http.Handler {
					reg := newFakeRegistry("http://registry.test/", sc.registry...)
					reg.stage = stage
					return handler(func(name string) []byte {
						doc := reg.document(name, true)
						if doc == nil {
							return nil
						}
						data, _ := json.Marshal(doc)
						return data
					})
				}}
			if rec.Fresh == "" {
				continue
			}
			if sc.command == nil && read("error."+m+".txt") == "" {
				rec.Next = read("lock1." + m + ".yaml")
			}
			out = append(out, rec)
		}
	}
	return out
}
