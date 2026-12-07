//go:build integration

package npm

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestBunLockbOracle compares guget's own reading of each bun.lockb with
// what `bun bun.lockb` prints for it: the testdata fixtures, and any
// files GUGET_BUN_LOCKBS lists (separated by the OS path-list separator),
// such as an old lockfile from a project's history:
//
//	git -C midday show c95b1f929:bun.lockb > /some/dir/bun.lockb
//
// bun runs with a temporary HOME and cache; printing reads nothing else.
func TestBunLockbOracle(t *testing.T) {
	if _, err := exec.LookPath("bun"); err != nil {
		t.Skip("bun is not on PATH")
	}
	files := []string{
		filepath.Join("testdata", "bunlockb", "bun.lockb"),
		filepath.Join("testdata", "bunlockb-two", "bun.lockb"),
	}
	if extra := os.Getenv("GUGET_BUN_LOCKBS"); extra != "" {
		files = append(files, filepath.SplitList(extra)...)
	}
	for _, file := range files {
		t.Run(filepath.Base(filepath.Dir(file)), func(t *testing.T) {
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			// bun prints a lockfile named bun.lockb in its directory.
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "bun.lockb"), data, 0o644); err != nil {
				t.Fatal(err)
			}
			home := t.TempDir()
			cmd := exec.Command("bun", "bun.lockb")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "HOME="+home, "BUN_INSTALL_CACHE_DIR="+filepath.Join(home, "cache"), "XDG_CACHE_HOME="+filepath.Join(home, "xdg"))
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("bun bun.lockb: %v", err)
			}
			l, err := parseBunLockb(data)
			if err != nil {
				t.Fatal(err)
			}
			got, want := l.yarnEntries(), parseYarnClassicEntries(out)
			compareYarnEntries(t, got, want)
			t.Logf("%s: format %d, %d packages, %d requests agree", file, data[len(bunLockbHeader)], len(l.packages), len(want))
			if !strings.Contains(string(out), "# yarn lockfile v1") {
				t.Errorf("bun printed %.200q", out)
			}
		})
	}
}
