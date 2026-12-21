//go:build integration

package pypi

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// TestRealWorldLockWrite writes the lockfile of the project in
// GUGET_REALWORLD_DIR against the live PyPI, as an edit would: the
// manifest (GUGET_REALWORLD_MANIFEST, else pyproject.toml) becomes
// GUGET_REALWORLD_AFTER (a file) when set, and the moves in
// GUGET_REALWORLD_MOVES ("name==version" Refresh moves, "name=version"
// pins, comma-separated). The lockfile is written in place.
func TestRealWorldLockWrite(t *testing.T) {
	dir := os.Getenv("GUGET_REALWORLD_DIR")
	if dir == "" {
		t.Skip("set GUGET_REALWORLD_DIR")
	}
	lockName := os.Getenv("GUGET_REALWORLD_LOCK")
	input := os.Getenv("GUGET_REALWORLD_MANIFEST")
	if input == "" {
		input = "pyproject.toml"
	}
	manifest := filepath.Join(dir, input)
	a := New(Options{Env: func(string) string { return "" }, Home: filepath.Join(dir, ".nohome"), SystemConfigDir: filepath.Join(dir, ".noetc"), GOOS: "linux"})
	if _, warnings := a.Load(dir, []string{manifest}); len(warnings) > 0 {
		t.Logf("warnings: %v", warnings)
	}
	var changes []edit.Change
	if after := os.Getenv("GUGET_REALWORLD_AFTER"); after != "" {
		before, _ := os.ReadFile(manifest)
		data, err := os.ReadFile(after)
		if err != nil {
			t.Fatal(err)
		}
		c, err := edit.NewChange(manifest, before, data)
		if err != nil {
			t.Fatal(err)
		}
		changes = append(changes, c)
	}
	var moves []ecosystem.LockMove
	for _, m := range strings.Split(os.Getenv("GUGET_REALWORLD_MOVES"), ",") {
		if name, v, ok := strings.Cut(m, "=="); ok {
			moves = append(moves, ecosystem.LockMove{Name: name, Version: v, Refresh: true})
		} else if name, v, ok := strings.Cut(m, "="); ok {
			moves = append(moves, ecosystem.LockMove{Name: name, Version: v})
		}
	}
	start := time.Now()
	change, held, ok, why, err := a.WriteLock(context.Background(), filepath.Join(dir, lockName), changes, moves)
	t.Logf("took %v held=%v ok=%v why=%q err=%v", time.Since(start), held, ok, why, err)
	if !ok || err != nil {
		t.FailNow()
	}
	if change.Path != "" {
		os.WriteFile(change.Path, change.After, 0o644)
	}
}
