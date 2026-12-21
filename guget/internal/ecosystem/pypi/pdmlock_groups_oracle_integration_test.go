//go:build integration

package pypi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRecordPDMGroupLock runs PDM on each scenario as TestRecordPDMLock
// does, the first lock with the scenario's group options.
func TestRecordPDMGroupLock(t *testing.T) {
	oracleTool(t)
	only := os.Getenv("GUGET_ORACLE_ONLY")
	for _, sc := range pdmGroupScenarios() {
		if only != "" && !strings.Contains(sc.name, only) {
			continue
		}
		t.Run(sc.name, func(t *testing.T) {
			x := &lockIndex{stages: sc.stages}
			serveFixedIndex(t, x)
			env := []string{"PDM_CHECK_UPDATE=false", "PDM_CACHE_DIR=/tmp/pdm-cache", "PDM_IGNORE_SAVED_PYTHON=1"}
			dir := t.TempDir()
			putFile(t, filepath.Join(dir, "pyproject.toml"), sc.manifest)
			if out, err := inOracle(dir, env, append([]string{"pdm", "lock"}, sc.lockArgs...)...); err != nil {
				t.Fatalf("pdm lock: %v\n%s", err, out)
			}
			golden := lockGolden("pdm", sc.name)
			os.RemoveAll(golden)
			keep := func(to string) {
				data, err := os.ReadFile(filepath.Join(dir, "pdm.lock"))
				if err != nil {
					t.Fatal(err)
				}
				putFile(t, filepath.Join(golden, to), string(data))
			}
			keep("lock0")
			x.setStage(1)
			argv := []string{"pdm", "lock", "--update-reuse"}
			if sc.after != "" {
				putFile(t, filepath.Join(dir, "pyproject.toml"), sc.after)
			} else {
				argv = []string{"pdm", "update"}
				for _, m := range sc.moves {
					argv = append(argv, m.Name)
				}
				argv = append(argv, "--no-sync")
			}
			out, err := inOracle(dir, env, argv...)
			t.Logf("%v: %s", argv, out)
			if err != nil {
				putFile(t, filepath.Join(golden, "error.txt"), out)
				return
			}
			keep("lock1")
		})
	}
}
