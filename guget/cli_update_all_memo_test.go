package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// update without PACKAGE runs an update per package, each loading the
// projects afresh with the run's adapters; the registry is asked for each
// document once in the run, and the result is what it was. The lockfiles,
// worked out at the same time, are each written once, in order.
func TestCLIUpdateAllAsksTheRegistryOnce(t *testing.T) {
	isolateEcosystemHome(t)
	made := 0
	cliEcosystemAdapters = func() []ecosystem.Adapter { made++; return newEcosystemAdapters() }
	t.Cleanup(func() { cliEcosystemAdapters = newEcosystemAdapters })
	var mu sync.Mutex
	asked := map[string]int{}
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			io.Copy(io.Discard, r.Body)
			io.WriteString(w, `{}`)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/")
		if name != "alpha" && name != "gamma" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		asked[name+" "+r.Header.Get("Accept")]++
		mu.Unlock()
		dist := func(v string) string {
			return fmt.Sprintf(`{"name":%q,"version":%q,"dist":{"tarball":"http://%s/%s/-/%s-%s.tgz","integrity":"sha512-%s"}}`, name, v, r.Host, name, name, v, v)
		}
		fmt.Fprintf(w, `{"name":%q,"dist-tags":{"latest":"2.0.0"},"versions":{"1.0.0":%s,"2.0.0":%s}}`, name, dist("1.0.0"), dist("2.0.0"))
	}))
	t.Cleanup(registry.Close)
	t.Setenv("npm_config_registry", registry.URL+"/")
	root := filepath.Join(t.TempDir(), "ws")
	for _, dir := range []string{"a", "b"} {
		mustWriteFile(t, filepath.Join(root, dir, "package.json"), "{\n  \"name\": \""+dir+"\",\n  \"dependencies\": {\"alpha\": \"^1.0.0\", \"gamma\": \"^1.0.0\"}\n}\n")
		mustWriteFile(t, filepath.Join(root, dir, "package-lock.json"), fmt.Sprintf(`{"name": %q, "lockfileVersion": 3, "requires": true, "packages": {"": {"name": %[1]q, "dependencies": {"alpha": "^1.0.0", "gamma": "^1.0.0"}}, "node_modules/alpha": {"version": "1.0.0", "resolved": "%[2]s/alpha/-/alpha-1.0.0.tgz"}, "node_modules/gamma": {"version": "1.0.0", "resolved": "%[2]s/gamma/-/gamma-1.0.0.tgz"}}}`, dir, registry.URL))
	}
	_, stdout, stderr := runHermetic(t, "update", "--all", "--project", root, "--format", "json")
	if doc := decodePlan(t, stdout); doc.Status != "changed" || len(doc.LockfilesBehind) != 0 {
		t.Fatalf("status %q, lockfilesBehind %+v: %s", doc.Status, doc.LockfilesBehind, stderr)
	}
	for _, dir := range []string{"a", "b"} {
		if got := readFile(t, filepath.Join(root, dir, "package.json")); !strings.Contains(got, `"alpha": "^2.0.0"`) || !strings.Contains(got, `"gamma": "^2.0.0"`) {
			t.Errorf("%s/package.json:\n%s", dir, got)
		}
		lock := filepath.Join(root, dir, "package-lock.json")
		if got := readFile(t, lock); !strings.Contains(got, "alpha-2.0.0.tgz") || !strings.Contains(got, "gamma-2.0.0.tgz") {
			t.Errorf("%s/package-lock.json:\n%s", dir, got)
		}
		if n := strings.Count(stderr, "changed "+lock); n != 1 {
			t.Errorf("%s/package-lock.json written %d times:\n%s", dir, n, stderr)
		}
	}
	if a, b := strings.Index(stderr, filepath.Join("a", "package-lock.json")), strings.Index(stderr, filepath.Join("b", "package-lock.json")); a < 0 || b < a {
		t.Errorf("lockfiles out of order:\n%s", stderr)
	}
	for key, n := range asked {
		if n != 1 {
			t.Errorf("%s asked %d times", key, n)
		}
	}
	if len(asked) == 0 {
		t.Fatal("the registry was not asked")
	}
	if made != 1 {
		t.Errorf("adapters made %d times, want once for the run", made)
	}
}
