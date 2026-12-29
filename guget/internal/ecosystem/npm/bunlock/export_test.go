package bunlock

import (
	"maps"
	"net/http"
	"path"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/npm/locktest"
)

// RecordedLocks are bun's lockfile scenarios.
func RecordedLocks(t *testing.T, handler func(func(name string) []byte) http.Handler) []locktest.Recorded {
	var out []locktest.Recorded
	for _, sc := range scenarios {
		if sc.add != nil {
			continue // an estimate does not know the version picked
		}
		files := func(pkg string, after bool) map[string]string {
			out := map[string]string{"package.json": pkg}
			maps.Copy(out, sc.files)
			for dir, text := range members(sc, after) {
				out[path.Join(dir, "package.json")] = string(text)
			}
			return out
		}
		var recs []recorded
		t.Run("read/"+sc.name, func(t *testing.T) { recs = recordings(t, sc) })
		for _, r := range recs {
			after := sc.after
			if after == "" {
				after = sc.pkg
			}
			out = append(out, locktest.Recorded{Name: sc.name + "/" + r.tag, Lockfile: "bun.lock", Manager: "bun@" + r.release + ".0",
				Before: files(sc.pkg, false), After: files(after, true), Fresh: r.lock0, Next: r.lock1, OnlyNext: sc.before != "" || r.from != "",
				Handler: func(stage int) http.Handler {
					reg := newFakeRegistry("http://registry.test/", sc.registry...)
					reg.stage = stage
					return handler(func(name string) []byte {
						doc := reg.document(name, true)
						if doc == nil {
							return nil
						}
						data, _ := jsonMarshal(doc)
						return data
					})
				}})
		}
	}
	return out
}
