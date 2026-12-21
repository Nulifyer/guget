//go:build integration

package pnpmlock

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestRecordScenariosWithPnpm runs real pnpm 10, 11 and 12 (in podman) on
// each scenario against a fake registry, and records what they write under
// testdata/scenarios. Set GUGET_ORACLE_RECORD=1 to record, GUGET_ORACLE_ONLY
// to parts of scenario names (comma-separated) to record only those, and
// GUGET_ORACLE_MAJORS to a comma-separated list of majors to record; the
// unit tests compare the writer with what was recorded.
func TestRecordScenariosWithPnpm(t *testing.T) {
	if os.Getenv("GUGET_ORACLE_RECORD") == "" {
		t.Skip("set GUGET_ORACLE_RECORD=1 to record pnpm's lockfiles")
	}
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skip("podman is not installed")
	}
	only := os.Getenv("GUGET_ORACLE_ONLY")
	for _, sc := range scenarios {
		if only != "" && !slices.ContainsFunc(strings.Split(only, ","), func(part string) bool { return strings.Contains(sc.name, part) }) {
			continue
		}
		for _, major := range majorsOf(sc) {
			if m := os.Getenv("GUGET_ORACLE_MAJORS"); m != "" && !slices.Contains(strings.Split(m, ","), strconv.Itoa(major)) {
				continue
			}
			t.Run(sc.name+"/"+strconv.Itoa(major), func(t *testing.T) {
				t.Parallel()
				recordScenario(t, sc, major)
			})
		}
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
		if err != nil || strings.Contains(name, "/-/") {
			http.NotFound(w, r)
			return
		}
		// pnpm asks for the abbreviated document unless it needs the
		// full one.
		doc := reg.document(name, !strings.Contains(r.Header.Get("Accept"), "install-v1"))
		if doc == nil && (name == "pnpm" || strings.HasPrefix(name, "@pnpm/")) {
			// pnpm itself, which pnpm records when the project pins it.
			proxyNpmjs(w, r, name)
			return
		}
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

// proxyNpmjs answers with npmjs's document of name.
func proxyNpmjs(w http.ResponseWriter, r *http.Request, name string) {
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, "https://registry.npmjs.org/"+strings.Replace(url.PathEscape(name), "%40", "@", 1), nil)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	req.Header.Set("Accept", r.Header.Get("Accept"))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, resp.Body)
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for path, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if content == "" {
			os.Remove(full)
			continue
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func runPnpm(t *testing.T, dir, registry, version string, args ...string) (string, bool) {
	t.Helper()
	argv := []string{"run", "--rm", "--network=host", "-v", dir + ":/w:Z", "-v", "guget-pnpm-corepack:/corepack",
		"-e", "COREPACK_HOME=/corepack", "-e", "COREPACK_ENABLE_DOWNLOAD_PROMPT=0", "-e", "COREPACK_ENABLE_STRICT=0",
		"-w", "/w", "docker.io/library/node:24-alpine", "corepack", "pnpm@" + version}
	argv = append(argv, args...)
	argv = append(argv, "--lockfile-only", "--ignore-scripts", "--registry="+registry, "--store-dir=/tmp/store")
	if !strings.HasPrefix(version, "12.") {
		// pnpm 12 before 12.20 has no --cache-dir; the container's own
		// cache is thrown away with it.
		argv = append(argv, "--cache-dir=/tmp/cache")
	}
	out, err := exec.Command("podman", argv...).CombinedOutput()
	return string(out), err == nil
}

func recordScenario(t *testing.T, sc scenario, major int) {
	reg := newFakeRegistry("", sc.registry...)
	registry := serveRegistry(t, reg)
	dir := t.TempDir()
	writeFiles(t, dir, sc.filesAt(sc.files, major))
	out, ok := runPnpm(t, dir, registry, sc.pnpmVersion(major), "install")
	if !ok {
		t.Fatalf("pnpm install at stage 0:\n%s", out)
	}
	golden := filepath.Join("testdata", "scenarios", sc.name)
	if err := os.MkdirAll(golden, 0o755); err != nil {
		t.Fatal(err)
	}
	m := strconv.Itoa(major)
	for _, f := range []string{"lock0.", "lock1.", "files1.", "error."} {
		matches, _ := filepath.Glob(filepath.Join(golden, f+m+".*"))
		for _, old := range matches {
			os.Remove(old)
		}
	}
	copyLock := func(to string) {
		data, err := os.ReadFile(filepath.Join(dir, "pnpm-lock.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		data = []byte(strings.ReplaceAll(string(data), registry, "http://registry.test/"))
		if err := os.WriteFile(filepath.Join(golden, to), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	copyLock("lock0." + m + ".yaml")
	reg.stage = 1
	writeFiles(t, dir, sc.filesAt(sc.after, major))
	cmd := sc.command
	if cmd == nil {
		cmd = []string{"install"}
	}
	out, ok = runPnpm(t, dir, registry, sc.pnpmVersion(major), cmd...)
	if !ok {
		if err := os.WriteFile(filepath.Join(golden, "error."+m+".txt"), []byte(out), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	copyLock("lock1." + m + ".yaml")
	// The manifests as pnpm left them, which the writer reads.
	files := map[string]string{}
	filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() && info.Name() == "node_modules" {
			return filepath.SkipDir
		}
		if base := info.Name(); base == "package.json" || base == "pnpm-workspace.yaml" || base == ".npmrc" {
			rel, _ := filepath.Rel(dir, path)
			data, _ := os.ReadFile(path)
			files[filepath.ToSlash(rel)] = string(data)
		}
		return nil
	})
	data, _ := json.MarshalIndent(files, "", "  ")
	if err := os.WriteFile(filepath.Join(golden, "files1."+m+".json"), append(data, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}
