package arbor

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"

	"github.com/nulifyer/guget/internal/ecosystem/npm/locktest"
)

// RecordedLocks are npm's lockfile scenarios.
func RecordedLocks(handler func(func(name string) []byte) http.Handler) []locktest.Recorded {
	var out []locktest.Recorded
	for _, sc := range scenarios {
		if sc.install != nil || sc.strict {
			continue // an estimate knows neither the version picked nor strict-peer-deps
		}
		read := func(name string) string {
			data, _ := os.ReadFile(filepath.Join("testdata", sc.name, name))
			return string(data)
		}
		rec := locktest.Recorded{Name: sc.name, Lockfile: "package-lock.json", Fresh: read("lock0.json"),
			Before: map[string]string{"package.json": sc.pkg},
			Handler: func(stage int) http.Handler {
				reg := newFakeRegistry("http://registry.test/", sc.registry...)
				reg.stage = stage
				return handler(func(name string) []byte {
					doc := reg.document(name)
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
		for dir, text := range sc.workspaces {
			rec.Before[path.Join(dir, "package.json")] = text
		}
		rec.After = maps.Clone(rec.Before)
		if sc.after != "" {
			rec.After["package.json"] = sc.after
		}
		for dir, text := range sc.afterWorkspace {
			rec.After[path.Join(dir, "package.json")] = text
		}
		if len(sc.update) == 0 {
			rec.Next = read("lock1.json")
		}
		out = append(out, rec)
	}
	return out
}
