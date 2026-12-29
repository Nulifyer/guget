package main

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/mod/sumdb"
	"golang.org/x/mod/sumdb/dirhash"
	"golang.org/x/mod/sumdb/note"
)

// goWorld is a proxy, and a checksum database at /db, for modules
// example.com/m0 and on, each at v1.0.0 and v1.1.0. With linked set, each
// of the first direct ones imports and requires an equal share of the
// others. With extra set they also require example.com/extra, which no
// package imports, so the graph has a module go.mod does not name.
type goWorld struct {
	modules, direct int
	linked, extra   bool
	delay           time.Duration

	db   http.Handler
	vkey string

	mu        sync.Mutex
	now, most map[string]int // requests by kind, running and at most
	count     map[string]int
}

func newGoWorld(t *testing.T, modules, direct int, linked, extra bool, delay time.Duration) (*goWorld, *httptest.Server) {
	w := &goWorld{modules: modules, direct: direct, linked: linked, extra: extra, delay: delay,
		now: map[string]int{}, most: map[string]int{}, count: map[string]int{}}
	skey, vkey, err := note.GenerateKey(rand.Reader, "sum.test")
	if err != nil {
		t.Fatal(err)
	}
	w.vkey = vkey
	w.db = http.StripPrefix("/db", sumdb.NewServer(sumdb.NewTestServer(skey, func(path, version string) ([]byte, error) {
		return []byte(w.sumLines(path, version)), nil
	})))
	srv := httptest.NewServer(w)
	t.Cleanup(srv.Close)
	return w, srv
}

func (w *goWorld) imports(mod string) []string {
	var out []string
	for i := w.direct; w.linked && i < w.modules; i++ {
		if mod == fmt.Sprintf("example.com/m%d", i%w.direct) {
			out = append(out, fmt.Sprintf("example.com/m%d", i))
		}
	}
	slices.Sort(out)
	return out
}

func (w *goWorld) files(mod string) map[string]string {
	name := pathBase(mod)
	goMod, source := "module "+mod+"\n\ngo 1.22\n", "package "+name+"\n"
	for _, imp := range w.imports(mod) {
		goMod += "\nrequire " + imp + " v1.0.0\n"
		source += "\nimport _ \"" + imp + "\"\n"
	}
	if w.extra && len(w.imports(mod)) > 0 {
		goMod += "\nrequire example.com/extra v1.0.0\n"
	}
	return map[string]string{"go.mod": goMod, name + ".go": source}
}

func pathBase(path string) string { return path[strings.LastIndex(path, "/")+1:] }

func (w *goWorld) hashes(mod, version string) (zipHash, modHash string) {
	files := w.files(mod)
	prefix := mod + "@" + version + "/"
	var names []string
	for name := range files {
		names = append(names, prefix+name)
	}
	open := func(name string) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(files[strings.TrimPrefix(name, prefix)])), nil
	}
	zipHash, _ = dirhash.Hash1(names, open)
	modHash, _ = dirhash.Hash1([]string{"go.mod"}, open)
	return zipHash, modHash
}

func (w *goWorld) sumLines(mod, version string) string {
	zipHash, modHash := w.hashes(mod, version)
	return fmt.Sprintf("%s %s %s\n%s %s/go.mod %s\n", mod, version, zipHash, mod, version, modHash)
}

func (w *goWorld) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	mod, file, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/@v/")
	kind := pathBase(file)
	switch {
	case strings.HasPrefix(r.URL.Path, "/db/lookup/"):
		kind = "sumdb lookup"
	case strings.HasPrefix(r.URL.Path, "/db/"):
		kind = "sumdb tree"
	case file != "list":
		kind = strings.TrimPrefix(filepath.Ext(file), ".")
	}
	w.mu.Lock()
	w.count[kind]++
	w.now[kind]++
	w.most[kind] = max(w.most[kind], w.now[kind])
	w.mu.Unlock()
	defer func() { w.mu.Lock(); w.now[kind]--; w.mu.Unlock() }()
	time.Sleep(w.delay)
	switch kind {
	case "list":
		fmt.Fprint(rw, "v1.0.0\nv1.1.0\n")
	case "mod":
		io.WriteString(rw, w.files(mod)["go.mod"])
	case "zip":
		var buf bytes.Buffer
		z := zip.NewWriter(&buf)
		for name, content := range w.files(mod) {
			f, _ := z.Create(mod + "@" + strings.TrimSuffix(file, ".zip") + "/" + name)
			io.WriteString(f, content)
		}
		z.Close()
		rw.Write(buf.Bytes())
	case "sumdb lookup", "sumdb tree":
		w.db.ServeHTTP(rw, r)
	default:
		http.NotFound(rw, r)
	}
}

// project is the go.mod as go mod tidy lays it out, main.go, and the
// complete go.sum of a module that requires every module at version.
func (w *goWorld) project(version string) map[string]string {
	var direct, indirect []string
	for i := range w.modules {
		if line := fmt.Sprintf("example.com/m%d %s", i, version); i < w.direct {
			direct = append(direct, line)
		} else {
			indirect = append(indirect, line+" // indirect")
		}
	}
	slices.Sort(direct)
	slices.Sort(indirect)
	goMod := "module example.com/app\n\ngo 1.22\n\nrequire (\n\t" + strings.Join(direct, "\n\t") + "\n)\n\nrequire (\n\t" + strings.Join(indirect, "\n\t") + "\n)\n"
	source := "package main\n"
	var sum []string
	for i := range w.modules {
		mod := fmt.Sprintf("example.com/m%d", i)
		sum = append(sum, strings.SplitAfter(strings.TrimSuffix(w.sumLines(mod, version), "\n"), "\n")...)
		if i < w.direct {
			source += "\nimport _ \"" + mod + "\"\n"
		}
	}
	for i := range sum {
		sum[i] = strings.TrimSuffix(sum[i], "\n")
	}
	slices.Sort(sum)
	return map[string]string{"go.mod": goMod, "main.go": source, "go.sum": strings.Join(sum, "\n") + "\n"}
}

// fillCache puts version of every module in the module cache as go mod
// download leaves it.
func (w *goWorld) fillCache(t *testing.T, cache, version string) {
	for i := range w.modules {
		mod := fmt.Sprintf("example.com/m%d", i)
		zipHash, _ := w.hashes(mod, version)
		download := filepath.Join(cache, "cache", "download", filepath.FromSlash(mod), "@v", version)
		mustWriteFile(t, download+".ziphash", zipHash)
		mustWriteFile(t, download+".mod", w.files(mod)["go.mod"])
		for name, content := range w.files(mod) {
			mustWriteFile(t, filepath.Join(cache, filepath.FromSlash(mod)+"@"+version, name), content)
		}
	}
}

// Logs what update --dry-run costs for a go.mod with 20 direct and 300
// indirect requirements, each with an update: the requests the proxy and
// the checksum database had, by kind, and how many of each ran at once,
// when they answer at once and after 20 ms (go test -v). Under the race
// detector it is 30 indirect ones. The bare project has no go.sum, an
// empty module cache, GOSUMDB=off, and modules that require nothing; the others have a complete go.sum,
// the old versions in the module cache, and a checksum database.
func TestIndirectUpdateTimes(t *testing.T) {
	if testing.Short() {
		t.Skip("asks for 320 modules")
	}
	modules := 320
	if underRace {
		modules = 50
	}
	for _, shape := range []string{"bare", "complete", "complete with a module go.mod does not name"} {
		for _, delay := range []time.Duration{0, 20 * time.Millisecond} {
			t.Run(fmt.Sprintf("%s after %v", shape, delay), func(t *testing.T) {
				world, srv := newGoWorld(t, modules, 20, shape != "bare", strings.HasSuffix(shape, "name"), delay)
				isolateEcosystemHome(t)
				cache, root := t.TempDir(), t.TempDir()
				gosumdb := "off"
				files := world.project("v1.0.0")
				if shape == "bare" {
					delete(files, "go.sum")
				} else {
					gosumdb = world.vkey + " " + srv.URL + "/db"
					world.fillCache(t, cache, "v1.0.0")
				}
				for name, value := range map[string]string{"GOPROXY": srv.URL, "GOSUMDB": gosumdb, "GOENV": "off", "GOMODCACHE": cache} {
					t.Setenv(name, value)
				}
				for name, content := range files {
					mustWriteFile(t, filepath.Join(root, name), content)
				}
				start := time.Now()
				code, stdout, stderr := runHermetic(t, "update", "--dry-run", "--project", root, "--format", "json")
				took := time.Since(start).Round(time.Millisecond)
				if code != ExitSuccess {
					t.Fatalf("exit %d\n%s", code, stderr)
				}
				plan := decodePlan(t, stdout)
				t.Logf("%d modules: %v, %d changes, warnings %q", modules, took, len(plan.Changes), plan.Warnings)
				for _, kind := range []string{"list", "mod", "info", "zip", "sumdb lookup", "sumdb tree"} {
					if world.count[kind] > 0 {
						t.Logf("  %s: %d requests, at most %d at once", kind, world.count[kind], world.most[kind])
					}
				}
			})
		}
	}
}
