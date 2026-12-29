//go:build integration

package cargo

import (
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// rustImage is the cargo the lockfile scenarios are recorded with.
const rustImage = "docker.io/library/rust:1.100.1-slim"

// TestRecordLockScenarios runs real cargo (in rustImage, through podman,
// on the host network) on each lockfile scenario against the scenario's
// registry, and records the lockfiles it writes under
// testdata/lockfiles. Set GUGET_ORACLE_RECORD=1 to record;
// TestLockScenarios compares WriteLock with what was recorded.
func TestRecordLockScenarios(t *testing.T) {
	if os.Getenv("GUGET_ORACLE_RECORD") == "" {
		t.Skip("set GUGET_ORACLE_RECORD=1 to record cargo's lockfiles")
	}
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skip("podman is not installed")
	}
	only := os.Getenv("GUGET_ORACLE_ONLY")
	for _, sc := range lockScenarios {
		if only != "" && !strings.Contains(sc.name, only) {
			continue
		}
		t.Run(sc.name, func(t *testing.T) { recordLockScenario(t, sc) })
	}
}

// runCargo runs cargo in the container with project at /work, in its
// folder sub, and home as CARGO_HOME.
func runCargo(t *testing.T, project, sub, home string, env []string, args ...string) (string, error) {
	t.Helper()
	argv := []string{"run", "--rm", "--network=host", "-v", project + ":/work:Z", "-v", home + ":/cargo-home:Z",
		"-e", "CARGO_HOME=/cargo-home", "-e", "CARGO_TERM_COLOR=never", "-w", path.Join("/work", sub)}
	for _, kv := range env {
		argv = append(argv, "-e", kv)
	}
	argv = append(argv, rustImage, "cargo")
	argv = append(argv, args...)
	out, err := exec.Command("podman", argv...).CombinedOutput()
	return string(out), err
}

func recordLockScenario(t *testing.T, sc lockScenario) {
	reg := serveLsRegistry(t, sc.crates, sc.alt)
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(reg.cargoConfig()), 0o644); err != nil {
		t.Fatal(err)
	}
	project := t.TempDir()
	writeLockTree(t, project, sc.files)
	if out, err := runCargo(t, project, sc.lockDir, home, sc.env, "generate-lockfile"); err != nil {
		t.Fatalf("cargo generate-lockfile: %v\n%s", err, out)
	}
	lockPath := filepath.Join(project, filepath.FromSlash(sc.lockDir), "Cargo.lock")
	lock0, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if sc.lock0 != nil {
		lock0 = []byte(sc.lock0(string(lock0)))
		if err := os.WriteFile(lockPath, lock0, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	reg.late.Store(true)
	writeLockTree(t, project, sc.edits)
	args := sc.cargo
	if args == nil {
		args = []string{"update", "--workspace"}
	}
	out, cerr := runCargo(t, project, sc.lockDir, home, append(slices.Clone(sc.env), sc.restoreEnv...), args...)
	var perr error
	if cerr == nil && sc.precise != nil {
		// A version picked: the edit's own resolution, then the pick. One
		// Cargo refuses leaves the lockfile the first command wrote.
		if out, perr = runCargo(t, project, sc.lockDir, home, sc.env, sc.precise...); perr != nil {
			t.Logf("cargo %s failed:\n%s", strings.Join(sc.precise, " "), out)
		}
		if (perr != nil) != (sc.held != "") {
			t.Errorf("cargo's refusal is %v, the scenario's held is %q", perr, sc.held)
		}
	}
	dir := filepath.Join("testdata", "lockfiles", sc.name)
	os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	place := func(b []byte) []byte { return []byte(strings.ReplaceAll(string(b), reg.base, registryPlaceholder)) }
	if err := os.WriteFile(filepath.Join(dir, "lock0"), place(lock0), 0o644); err != nil {
		t.Fatal(err)
	}
	if cerr != nil {
		t.Logf("cargo %s failed: %v\n%s", strings.Join(args, " "), cerr, out)
		os.WriteFile(filepath.Join(dir, "error.txt"), place([]byte(out)), 0o644)
		return
	}
	lock1, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "lock1"), place(lock1), 0o644); err != nil {
		t.Fatal(err)
	}
}
