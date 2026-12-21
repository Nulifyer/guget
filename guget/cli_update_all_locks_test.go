package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// allLockWorkspace is an npm project declaring alpha and gamma ^1.0.0,
// locked at 1.0.0, against a registry where both have 2.0.0. With
// gammaPeer, gamma 2.0.0 asks for alpha ^1.0.0 as a peer, so npm refuses
// the tree once both move.
func allLockWorkspace(t *testing.T, gammaPeer bool) (root, lock, before string) {
	t.Helper()
	isolateEcosystemHome(t)
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			io.Copy(io.Discard, r.Body)
			io.WriteString(w, `{}`)
			return
		}
		dist := func(name, v, extra string) string {
			return fmt.Sprintf(`{"name":%q,"version":%q%s,"dist":{"tarball":"http://%s/%s/-/%s-%s.tgz","integrity":"sha512-%s"}}`, name, v, extra, r.Host, name, name, v, v)
		}
		switch strings.TrimPrefix(r.URL.Path, "/") {
		case "alpha":
			fmt.Fprintf(w, `{"name":"alpha","dist-tags":{"latest":"2.0.0"},"versions":{"1.0.0":%s,"2.0.0":%s}}`, dist("alpha", "1.0.0", ""), dist("alpha", "2.0.0", ""))
		case "gamma":
			peer := ""
			if gammaPeer {
				peer = `,"peerDependencies":{"alpha":"^1.0.0"}`
			}
			fmt.Fprintf(w, `{"name":"gamma","dist-tags":{"latest":"2.0.0"},"versions":{"1.0.0":%s,"2.0.0":%s}}`, dist("gamma", "1.0.0", ""), dist("gamma", "2.0.0", peer))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(registry.Close)
	t.Setenv("npm_config_registry", registry.URL+"/")
	root = filepath.Join(t.TempDir(), "ws")
	mustWriteFile(t, filepath.Join(root, "package.json"), "{\n  \"name\": \"pair\",\n  \"dependencies\": {\"alpha\": \"^1.0.0\", \"gamma\": \"^1.0.0\"}\n}\n")
	lock = filepath.Join(root, "package-lock.json")
	before = fmt.Sprintf(`{"name": "pair", "lockfileVersion": 3, "requires": true, "packages": {"": {"name": "pair", "dependencies": {"alpha": "^1.0.0", "gamma": "^1.0.0"}}, "node_modules/alpha": {"version": "1.0.0", "resolved": "%[1]s/alpha/-/alpha-1.0.0.tgz"}, "node_modules/gamma": {"version": "1.0.0", "resolved": "%[1]s/gamma/-/gamma-1.0.0.tgz"}}}`, registry.URL)
	mustWriteFile(t, lock, before)
	return root, lock, before
}

// update without PACKAGE writes the lockfile once, with both moves, and
// leaves nothing behind.
func TestCLIUpdateAllWritesEachLockfileOnce(t *testing.T) {
	root, lock, before := allLockWorkspace(t, false)
	_, stdout, stderr := runHermetic(t, "update", "--all", "--project", root, "--dry-run", "--format", "json")
	if doc := decodePlan(t, stdout); len(doc.LockfilesBehind) != 0 || readFile(t, lock) != before {
		t.Fatalf("dry run: lockfilesBehind %+v: %s", doc.LockfilesBehind, stderr)
	}
	_, stdout, stderr = runHermetic(t, "update", "--all", "--project", root, "--format", "json")
	doc := decodePlan(t, stdout)
	if doc.Status != "changed" || len(doc.LockfilesBehind) != 0 {
		t.Fatalf("status %q, lockfilesBehind %+v: %s", doc.Status, doc.LockfilesBehind, stderr)
	}
	got := readFile(t, lock)
	for _, want := range []string{"alpha-2.0.0.tgz", "gamma-2.0.0.tgz", `"alpha": "^2.0.0"`, `"gamma": "^2.0.0"`} {
		if !strings.Contains(got, want) {
			t.Errorf("package-lock.json lacks %s:\n%s", want, got)
		}
	}
	if n := strings.Count(stderr, "changed "+lock); n != 1 {
		t.Errorf("package-lock.json written %d times:\n%s", n, stderr)
	}
}

// When the lockfile cannot take every update, it is left as it was, not
// half updated, behind with the reason.
func TestCLIUpdateAllLeavesALockfileItCannotWholeAsItWas(t *testing.T) {
	root, lock, before := allLockWorkspace(t, true)
	_, stdout, stderr := runHermetic(t, "update", "--all", "--project", root, "--dry-run", "--format", "json")
	if doc := decodePlan(t, stdout); len(doc.LockfilesBehind) != 1 || !strings.Contains(stderr, "package-lock.json is left to restore") {
		t.Errorf("dry run: lockfilesBehind %+v:\n%s", doc.LockfilesBehind, stderr)
	}
	_, stdout, stderr = runHermetic(t, "update", "--all", "--project", root, "--format", "json")
	doc := decodePlan(t, stdout)
	if got := readFile(t, lock); got != before {
		t.Errorf("package-lock.json changed:\n%s", got)
	}
	if len(doc.LockfilesBehind) != 1 || doc.LockfilesBehind[0].Lockfile != lock {
		t.Errorf("lockfilesBehind %+v", doc.LockfilesBehind)
	}
	if !strings.Contains(stderr, "package-lock.json is left to restore") {
		t.Errorf("no reason:\n%s", stderr)
	}
	manifest := readFile(t, filepath.Join(root, "package.json"))
	if !strings.Contains(manifest, `"alpha": "^2.0.0"`) || !strings.Contains(manifest, `"gamma": "^2.0.0"`) {
		t.Errorf("package.json:\n%s", manifest)
	}
}
