//go:build integration

package gomod

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// goOracleImage is the go command the go.sum scenarios are recorded with.
const goOracleImage = "docker.io/library/golang:1.27.5-bookworm"

// TestRecordGoSumScenarios runs go mod tidy (go 1.27.5 in a container,
// through podman) on each scenario against sumProxy, before and after
// guget's go.mod edit, and records what it writes under testdata/gosum.
// Set GUGET_ORACLE_RECORD=1 to record; TestGoSumScenarios replays it.
func TestRecordGoSumScenarios(t *testing.T) {
	if os.Getenv("GUGET_ORACLE_RECORD") == "" {
		t.Skip("set GUGET_ORACLE_RECORD=1 to record go mod tidy's go.sum files")
	}
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skip("podman is not installed")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: sumProxy{modules: sumUniverse()}}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	proxy := "http://" + ln.Addr().String()
	only := os.Getenv("GUGET_ORACLE_ONLY")
	for _, sc := range sumScenarios {
		if only != "" && !strings.Contains(sc.name, only) {
			continue
		}
		t.Run(sc.name, func(t *testing.T) {
			t.Parallel()
			recordSumScenario(t, sc, proxy)
		})
	}
}

// goTidy runs go mod tidy in dir, in a fresh module cache, against proxy.
func goTidy(t *testing.T, dir, proxy string) (string, error) {
	t.Helper()
	return goShell(t, dir, proxy, "go mod tidy")
}

// containers numbers goShell's.
var containers atomic.Int64

// goShell runs script with sh in dir, in a fresh module cache, against
// proxy.
func goShell(t *testing.T, dir, proxy, script string) (string, error) {
	t.Helper()
	name := fmt.Sprintf("guget-gomod-%d-%d", os.Getpid(), containers.Add(1))
	t.Cleanup(func() { exec.Command("podman", "stop", "--ignore", name).Run() })
	argv := []string{"run", "--rm", "--name=" + name, "--stop-timeout=1", "--pull=never", "--tmpfs=/tmp:exec", "--network=host", "-v", dir + ":/work:Z", "-w", "/work",
		"-e", "GOPROXY=" + proxy, "-e", "GOSUMDB=off", "-e", "GOFLAGS=-mod=mod", "-e", "GOTOOLCHAIN=local",
		"-e", "GONOSUMDB=", "-e", "GOPRIVATE=", "-e", "GOMODCACHE=/tmp/modcache", "-e", "GOCACHE=/tmp/gocache",
		goOracleImage, "sh", "-c", script}
	out, err := exec.Command("podman", argv...).CombinedOutput()
	return string(out), err
}

func recordSumScenario(t *testing.T, sc sumScenario, proxy string) {
	rec := filepath.Join("testdata", "gosum", sc.name)
	if err := os.RemoveAll(rec); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(rec, 0o755); err != nil {
		t.Fatal(err)
	}
	save := func(name, content string) {
		if err := os.WriteFile(filepath.Join(rec, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	writeFiles(t, dir, sc.project)
	if out, err := goTidy(t, dir, proxy); err != nil {
		t.Fatalf("first go mod tidy: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "go.sum")); err != nil {
		writeFiles(t, dir, map[string]string{"go.sum": ""})
	}
	if sc.sum != nil {
		writeFiles(t, dir, map[string]string{"go.sum": sc.sum(readFile(t, filepath.Join(dir, "go.sum")))})
	}
	if sc.mod != nil {
		writeFiles(t, dir, map[string]string{"go.mod": sc.mod(readFile(t, filepath.Join(dir, "go.mod")))})
	}
	for name, content := range sc.later {
		if content == "" {
			os.Remove(filepath.Join(dir, filepath.FromSlash(name)))
		} else {
			writeFiles(t, dir, map[string]string{name: content})
		}
	}
	save("before.mod", readFile(t, filepath.Join(dir, "go.mod")))
	save("before.sum", readFile(t, filepath.Join(dir, "go.sum")))
	if sc.goget != "" {
		get := copyDir(t, dir)
		gets := sc.goget
		if !sc.jointGet {
			gets = strings.ReplaceAll(gets, " ", " && go get ")
		}
		script := "go get " + gets
		if name, ok := strings.CutSuffix(gets, "@droprequire"); ok {
			script = "go mod edit -droprequire=" + name
		}
		if out, err := goShell(t, get, proxy, script+" && go mod tidy"); err != nil {
			save("goget-error.txt", out)
		}
		save("goget.mod", readFile(t, filepath.Join(get, "go.mod")))
		save("goget.sum", readFile(t, filepath.Join(get, "go.sum")))
	}

	a := sumTestAdapter(t, proxy)
	up := gugetEdit(t, a, sc, dir)
	for _, c := range up.Changes {
		if err := os.WriteFile(c.Path, c.After, 0o644); err != nil {
			t.Fatal(err)
		}
		if filepath.Base(c.Path) == "go.mod" {
			save("guget.mod", string(c.After))
		}
	}
	out, err := goTidy(t, dir, proxy)
	if err != nil {
		save("tidy-error.txt", out)
	}
	save("tidy.mod", readFile(t, filepath.Join(dir, "go.mod")))
	save("tidy.sum", readFile(t, filepath.Join(dir, "go.sum")))
}
