//go:build integration

package bunlock

import (
	"errors"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// bunImages are the bun releases the scenarios are recorded with. The
// first writes testdata/<scenario>; each other one must write the same
// bytes.
var bunImages = []string{"docker.io/oven/bun:1.4.5-alpine", "docker.io/oven/bun:1.3.14-alpine", "docker.io/oven/bun:1.5.0-alpine"}

// TestRecordScenariosWithBun runs real bun (in containers, through
// podman) on each scenario against a fake registry, and records the
// bun.lock it writes under testdata. Set GUGET_ORACLE_RECORD=1 to record;
// the unit tests compare the builder with what was recorded.
func TestRecordScenariosWithBun(t *testing.T) {
	if os.Getenv("GUGET_ORACLE_RECORD") == "" {
		t.Skip("set GUGET_ORACLE_RECORD=1 to record bun's lockfiles")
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
		// bun asks for the abbreviated document with install-v1.
		doc := reg.document(name, !strings.Contains(r.Header.Get("Accept"), "install-v1"))
		if doc == nil {
			http.NotFound(w, r)
			return
		}
		data, err := jsonMarshal(doc)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(data)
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

// bunHangs is runBun's output for a bun that never finishes, as bun 1.3 does
// on some projects with peers out of range.
const bunHangs = "bun hangs"

func runBun(t *testing.T, image, dir, registry string, args ...string) (string, bool) {
	t.Helper()
	if len(args) == 0 {
		args = []string{"install"}
	}
	argv := []string{"run", "--rm", "--pull=never", "--network=host", "-v", dir + ":/w:Z", "-w", "/w",
		"-e", "BUN_CONFIG_REGISTRY=" + registry, "-e", "BUN_INSTALL_CACHE_DIR=/tmp/bun-cache",
		"-e", "NO_COLOR=1", image, "sh", "-c", `timeout 20 bun "$@"; exit $?`, "sh"}
	argv = append(append(argv, args...), "--lockfile-only", "--no-progress")
	out, err := exec.Command("podman", argv...).CombinedOutput()
	var exit *exec.ExitError
	if errors.As(err, &exit) && (exit.ExitCode() == 124 || exit.ExitCode() == 143) {
		return bunHangs, false
	}
	return string(out), err == nil
}

// record runs the scenario's two stages, the first with image0 and the
// second with image1, and returns the two lockfiles (the second empty,
// with bun's output, when bun failed).
func record(t *testing.T, sc scenario, image0, image1 string) (lock0, lock1, failed string) {
	reg := newFakeRegistry("", sc.registry...)
	registry := serveRegistry(t, reg)
	dir := t.TempDir()
	for path, data := range sc.files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, path)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, path), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if sc.before != "" {
		writeProject(t, dir, sc.before, sc.workspaces)
		if out, ok := runBun(t, image0, dir, registry); !ok {
			t.Fatalf("%s: bun install before stage 0:\n%s", image0, out)
		}
	}
	writeProject(t, dir, sc.pkg, sc.workspaces)
	out, ok := runBun(t, image0, dir, registry)
	if !ok {
		t.Fatalf("%s: bun install at stage 0:\n%s", image0, out)
	}
	read := func() string {
		data, err := os.ReadFile(filepath.Join(dir, "bun.lock"))
		if err != nil {
			t.Fatal(err)
		}
		// The registry's address changes from run to run.
		return strings.ReplaceAll(string(data), registry, "http://registry.test/")
	}
	lock0 = read()
	if sc.noConfigVersion {
		lock0 = strings.Replace(lock0, "  \"configVersion\": 1,\n", "", 1)
		data := strings.ReplaceAll(lock0, "http://registry.test/", registry)
		if err := os.WriteFile(filepath.Join(dir, "bun.lock"), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	reg.stage = 1
	after := sc.after
	if after == "" {
		after = sc.pkg
	}
	for _, path := range slices.Sorted(maps.Keys(sc.add)) {
		args := append([]string{"add", "--cwd", "/w/" + path}, sc.add[path]...)
		if sc.catalogAdd != "" {
			writeProject(t, dir, sc.catalogAdd, nil)
			args = nil
		}
		if out, ok := runBun(t, image1, dir, registry, args...); !ok {
			return lock0, "", out
		}
	}
	writeProject(t, dir, sc.pkg, sc.workspaces)
	writeProject(t, dir, after, sc.afterWorkspace)
	added := ""
	if sc.add != nil {
		// bun add writes the version for a range, and guget the range.
		added = strings.ReplaceAll(read(), "http://registry.test/", registry)
		for _, specs := range sc.add {
			for _, spec := range specs {
				name, version, _ := strings.Cut(spec, "@")
				added = strings.ReplaceAll(added, "\""+name+"\": \""+version+"\"", "\""+name+"\": \"^"+version+"\"")
			}
		}
		if err := os.WriteFile(filepath.Join(dir, "bun.lock"), []byte(added), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, ok := runBun(t, image1, dir, registry, "install", "--frozen-lockfile"); !ok {
			t.Errorf("%s: bun install --frozen-lockfile:\n%s", image1, out)
		}
	}
	out, ok = runBun(t, image1, dir, registry)
	if !ok {
		return lock0, "", out
	}
	lock1 = read()
	if want := strings.ReplaceAll(added, registry, "http://registry.test/"); sc.add != nil && lock1 != want {
		t.Errorf("%s: bun install changes the lockfile bun add wrote:\n%s", image1, lineDiff(want, lock1))
	}
	return lock0, lock1, ""
}

func recordScenario(t *testing.T, sc scenario) {
	golden := filepath.Join("testdata", sc.name)
	os.RemoveAll(golden)
	if err := os.MkdirAll(golden, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, data string) {
		if err := os.WriteFile(filepath.Join(golden, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var first [3]string
	for i, image := range bunImages {
		lock0, lock1, failed := record(t, sc, image, image)
		if i == 0 {
			first = [3]string{lock0, lock1, failed}
			write("lock0.txt", lock0)
			if failed != "" {
				write("error.txt", failed)
			} else {
				write("lock1.txt", lock1)
			}
			continue
		}
		// Another release: record only what differs.
		tag := image[strings.LastIndex(image, ":")+1:]
		if failed == bunHangs {
			t.Logf("%s hangs, nothing recorded", tag)
			continue
		}
		if lock0 != first[0] {
			write("lock0."+tag+".txt", lock0)
			t.Logf("%s writes stage 0 differently", tag)
		}
		if lock1 != first[1] || (failed == "") != (first[2] == "") {
			if failed != "" {
				write("error."+tag+".txt", failed)
			} else {
				write("lock1."+tag+".txt", lock1)
			}
			t.Logf("%s writes stage 1 differently", tag)
		}
		// An older release's lockfile, then the newest release: a
		// project that upgraded bun.
		if lock0 != first[0] {
			_, cross, failed := record(t, sc, image, bunImages[0])
			if failed != "" {
				write("error.cross-"+tag+".txt", failed)
			} else {
				write("lock1.cross-"+tag+".txt", cross)
			}
		}
	}
}
