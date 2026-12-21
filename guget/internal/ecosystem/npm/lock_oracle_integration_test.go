//go:build integration

package npm

import (
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The tools the yarn and deno scenarios are recorded from, in podman
// containers on the host network, against the fake registry on loopback.
const (
	oracleNode = "docker.io/library/node:24-alpine"
	oracleDeno = "docker.io/denoland/deno:2.9.9"
	oracleYarn = "yarn@1.22.22"
)

// TestRecordLockScenarios runs the real tool on each scenario and records
// the lockfiles it writes under testdata/locks/<tool>/<scenario>: lock0
// after the first install, lock1 after the change, or error.txt when the
// tool refused it. Set GUGET_ORACLE_RECORD=1 to record, and
// GUGET_ORACLE_ONLY to pick scenarios by name.
func TestRecordLockScenarios(t *testing.T) {
	if os.Getenv("GUGET_ORACLE_RECORD") == "" {
		t.Skip("set GUGET_ORACLE_RECORD=1 to record the tools' lockfiles")
	}
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skip("podman is not installed")
	}
	only := os.Getenv("GUGET_ORACLE_ONLY")
	for tool, scs := range lockScenarioSets {
		for _, sc := range scs {
			if only != "" && !strings.Contains(tool+"/"+sc.name, only) {
				continue
			}
			t.Run(tool+"/"+sc.name, func(t *testing.T) { recordLockScenario(t, tool, sc) })
		}
	}
}

func serveFakeNpm(t *testing.T, reg *fakeNpm) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String() + "/"
	reg.base = base
	srv := &http.Server{Handler: reg}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return base
}

// runTool runs the tool's command for stage in dir.
func runTool(t *testing.T, tool, dir, registry string, sc lockScenario, stage int) (string, bool) {
	t.Helper()
	cache := filepath.Join(os.TempDir(), "guget-oracle-corepack")
	os.MkdirAll(cache, 0o755)
	argv := []string{"run", "--rm", "--network=host", "-v", dir + ":/w:Z", "-w", "/w"}
	var cmd []string
	kind := tool
	if strings.HasPrefix(tool, "berry") {
		kind = "berry"
	}
	switch kind {
	case "yarn1":
		argv = append(argv, "-v", cache+":/root/.cache/node/corepack:Z", "-e", "COREPACK_ENABLE_DOWNLOAD_PROMPT=0", "-e", "COREPACK_ENABLE_STRICT=0", oracleNode)
		cmd = []string{"corepack", oracleYarn, "install", "--ignore-scripts", "--non-interactive", "--no-progress", "--registry", registry}
	case "berry":
		argv = append(argv, "-v", cache+":/root/.cache/node/corepack:Z", "-e", "COREPACK_ENABLE_DOWNLOAD_PROMPT=0", "-e", "COREPACK_ENABLE_STRICT=0",
			"-e", "YARN_ENABLE_TELEMETRY=0", "-e", "YARN_NPM_REGISTRY_SERVER="+strings.TrimSuffix(registry, "/"),
			"-e", "YARN_UNSAFE_HTTP_WHITELIST=127.0.0.1", "-e", "YARN_ENABLE_GLOBAL_CACHE=0", "-e", "YARN_CACHE_FOLDER=/tmp/yarn-cache", oracleNode)
		cmd = []string{"corepack", "yarn@" + berryVersions[tool]}
		if stage == 1 && len(sc.up) > 0 {
			cmd = append(append(cmd, "up", "-R"), sc.up...)
		} else {
			cmd = append(cmd, "install")
		}
		cmd = append(cmd, "--mode=update-lockfile")
	case "deno":
		argv = append(argv, "-e", "NPM_CONFIG_REGISTRY="+registry, "-e", "DENO_NO_UPDATE_CHECK=1", oracleDeno)
		cmd = []string{"deno", "install"}
	}
	out, err := exec.Command("podman", append(argv, cmd...)...).CombinedOutput()
	return string(out), err == nil
}

func recordLockScenario(t *testing.T, tool string, sc lockScenario) {
	reg := newFakeNpm("", sc.registry...)
	registry := serveFakeNpm(t, reg)
	dir := t.TempDir()
	writeScenarioFiles(t, dir, sc.files)
	golden := filepath.Join("testdata", "locks", tool, sc.name)
	os.RemoveAll(golden)
	if err := os.MkdirAll(golden, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, ok := sc.files[sc.lockName()]; ok {
		// A scenario that starts from a lockfile of its own.
	} else if out, ok := runTool(t, tool, dir, registry, sc, 0); !ok {
		t.Fatalf("%s at stage 0:\n%s", tool, out)
	}
	copyLock := func(to string) {
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(sc.lockName())))
		if err != nil {
			t.Fatal(err)
		}
		// The registry's address changes from run to run.
		data = []byte(strings.ReplaceAll(string(data), registry, fakeRegistryURL))
		if err := os.WriteFile(filepath.Join(golden, to), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if sc.edit0 != nil {
		path := filepath.Join(dir, filepath.FromSlash(sc.lockName()))
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(sc.edit0(string(data))), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	copyLock("lock0")
	reg.setStage(1)
	writeScenarioFiles(t, dir, sc.after)
	out, ok := runTool(t, tool, dir, registry, sc, 1)
	if !ok {
		if err := os.WriteFile(filepath.Join(golden, "error.txt"), []byte(strings.ReplaceAll(out, registry, fakeRegistryURL)), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	copyLock("lock1")
}
