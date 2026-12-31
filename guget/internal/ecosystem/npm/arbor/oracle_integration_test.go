//go:build integration

package arbor

import (
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

// TestRecordScenariosWithNpm runs real npm (npm 11 in a node:24 container,
// through podman) on each scenario against a fake registry, and records
// the lockfiles it writes under testdata. Set GUGET_ORACLE_RECORD=1 to
// record, and GUGET_ORACLE_NPM_IMAGE to use the npm of another image
// (npm 12.2.3 writes the same lockfiles); the unit tests compare the
// builder with what was recorded.
func TestRecordScenariosWithNpm(t *testing.T) {
	if os.Getenv("GUGET_ORACLE_RECORD") == "" {
		t.Skip("set GUGET_ORACLE_RECORD=1 to record npm's lockfiles")
	}
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skip("podman is not installed")
	}
	only := os.Getenv("GUGET_ORACLE_ONLY")
	for _, sc := range scenarios {
		if only != "" && !strings.Contains(sc.name, only) {
			continue
		}
		t.Run(sc.name, func(t *testing.T) { recordScenario(t, sc) })
	}
}

// serveRegistry serves reg over HTTP on the loopback interface, which a
// container on the host network reaches too.
func serveRegistry(t *testing.T, reg *fakeRegistry) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String() + "/"
	reg.base = base
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, err := url.PathUnescape(strings.TrimPrefix(r.URL.EscapedPath(), "/"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		doc := reg.document(name)
		if doc == nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		json.NewEncoder(w).Encode(doc)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return base
}

func writeProject(t *testing.T, dir, pkg string, workspaces map[string]string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(pkg), 0o644); err != nil {
		t.Fatal(err)
	}
	for ws, data := range workspaces {
		if err := os.MkdirAll(filepath.Join(dir, ws), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ws, "package.json"), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

var npmRuns atomic.Int64

func runNpm(t *testing.T, dir, registry string, args ...string) (string, bool) {
	t.Helper()
	image := os.Getenv("GUGET_ORACLE_NPM_IMAGE")
	if image == "" {
		image = "docker.io/library/node:24-alpine"
	}
	name := fmt.Sprintf("guget-npm-oracle-%d-%d", os.Getpid(), npmRuns.Add(1))
	defer exec.Command("podman", "rm", "--force", "--ignore", name).Run()
	argv := []string{"run", "--rm", "--pull=never", "--name", name, "--network=host", "-v", dir + ":/w:Z", "-w", "/w",
		"-e", "npm_config_update_notifier=false", image, "npm"}
	argv = append(argv, args...)
	argv = append(argv, "--package-lock-only", "--ignore-scripts", "--no-audit", "--no-fund",
		"--registry", registry, "--cache", "/tmp/npm-cache", "--prefer-online")
	out, err := exec.Command("podman", argv...).CombinedOutput()
	return string(out), err == nil
}

func recordScenario(t *testing.T, sc scenario) {
	reg := newFakeRegistry("", sc.registry...)
	registry := serveRegistry(t, reg)
	dir := t.TempDir()
	writeProject(t, dir, sc.pkg, sc.workspaces)
	first := []string{"install"}
	if sc.lockfileVersion != 0 {
		first = append(first, "--lockfile-version", strconv.Itoa(sc.lockfileVersion))
	}
	out, ok := runNpm(t, dir, registry, first...)
	if !ok {
		t.Fatalf("npm install at stage 0:\n%s", out)
	}
	golden := filepath.Join("testdata", sc.name)
	os.RemoveAll(golden)
	if err := os.MkdirAll(golden, 0o755); err != nil {
		t.Fatal(err)
	}
	copyLock := func(to string) {
		data, err := os.ReadFile(filepath.Join(dir, "package-lock.json"))
		if err != nil {
			t.Fatal(err)
		}
		// The registry's address changes from run to run.
		data = []byte(strings.ReplaceAll(string(data), registry, "http://registry.test/"))
		if err := os.WriteFile(filepath.Join(golden, to), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	copyLock("lock0.json")
	reg.stage = 1
	after := sc.after
	if after == "" {
		after = sc.pkg
	}
	args := []string{"install"}
	if sc.install == nil {
		writeProject(t, dir, after, sc.afterWorkspace)
	}
	var dirs []string
	for _, dir := range slices.Sorted(maps.Keys(sc.install)) {
		dirs, args = append(dirs, dir), append([]string{"install"}, sc.install[dir]...)
	}
	for _, dir := range dirs {
		// npm installs the same packages in every directory named.
		if dir == "" && len(dirs) > 1 {
			args = append(args, "--include-workspace-root")
		} else if dir != "" {
			args = append(args, "-w", dir)
		}
	}
	if len(sc.update) > 0 {
		args = append([]string{"update"}, sc.update...)
		args = append(args, "--no-save")
	}
	if sc.strict {
		args = append(args, "--strict-peer-deps")
	}
	if sc.reinstall != nil {
		if out, ok := runNpm(t, dir, registry, args...); ok || !strings.Contains(out, "ERESOLVE") {
			t.Fatalf("npm does not refuse the edit over the old lockfile:\n%s", out)
		}
		writeProject(t, dir, sc.pkg, sc.workspaces)
		for _, ws := range slices.Sorted(maps.Keys(sc.reinstall)) {
			rm := append([]string{"uninstall"}, sc.reinstall[ws]...)
			if ws != "" {
				rm = append(rm, "-w", ws)
			}
			if out, ok := runNpm(t, dir, registry, rm...); !ok {
				t.Fatalf("npm uninstall:\n%s", out)
			}
		}
		writeProject(t, dir, after, sc.workspaces)
		writeProject(t, dir, after, sc.afterWorkspace)
	}
	out, ok = runNpm(t, dir, registry, args...)
	if !ok {
		if err := os.WriteFile(filepath.Join(golden, "error.txt"), []byte(out), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	copyLock("lock1.json")
	if sc.install == nil {
		return
	}
	// after is what npm saved.
	saved := map[string]string{"": after}
	maps.Copy(saved, sc.workspaces)
	maps.Copy(saved, sc.afterWorkspace)
	for ws, want := range saved {
		got, err := os.ReadFile(filepath.Join(dir, ws, "package.json"))
		if err != nil {
			t.Fatal(err)
		}
		var g, w any
		if json.Unmarshal(got, &g) != nil || json.Unmarshal([]byte(want), &w) != nil || !reflect.DeepEqual(g, w) {
			t.Errorf("npm leaves %s/package.json as\n%s\nthe scenario has\n%s", ws, got, want)
		}
	}
}
