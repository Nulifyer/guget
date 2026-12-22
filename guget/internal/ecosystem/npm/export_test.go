package npm

import (
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm/locktest"
)

// RecordedLocks are yarn's and deno's lockfile scenarios.
func RecordedLocks() []locktest.Recorded {
	var out []locktest.Recorded
	for tool, scs := range lockScenarioSets {
		for _, sc := range scs {
			golden := filepath.Join("testdata", "locks", tool, sc.name)
			lock0, err := os.ReadFile(filepath.Join(golden, "lock0"))
			if _, own := sc.files[sc.lockName()]; err != nil || own {
				continue // not recorded, or not the tool's lockfile
			}
			before := maps.Clone(sc.files)
			after := maps.Clone(before)
			for name, content := range sc.after {
				if after[name] = content; content == "" {
					delete(after, name)
				}
			}
			rec := locktest.Recorded{Name: tool + "/" + sc.name, Before: before, After: after, Lockfile: sc.lockName(),
				Manager: map[string]string{"yarn1": "yarn@1.22.22", "deno": "deno@2.9.0", "deno-2.2": "deno@2.2.0"}[tool], Fresh: string(lock0),
				Handler: func(stage int) http.Handler {
					r := newFakeNpm(fakeRegistryURL, sc.registry...)
					r.setStage(stage)
					return r
				}}
			if !slices.ContainsFunc(sc.moves, func(m ecosystem.LockMove) bool { return m.Refresh }) {
				lock1, _ := os.ReadFile(filepath.Join(golden, "lock1"))
				rec.Next = string(lock1)
			}
			out = append(out, rec)
		}
	}
	slices.SortFunc(out, func(a, b locktest.Recorded) int { return strings.Compare(a.Name, b.Name) })
	return out
}
