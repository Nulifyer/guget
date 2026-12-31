package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// goWorldProject writes world's project at v1.0.0 with its module cache and
// points the go settings at world.
func goWorldProject(t *testing.T, world *goWorld, url, gosumdb string) string {
	t.Helper()
	isolateEcosystemHome(t)
	cache, root := t.TempDir(), t.TempDir()
	world.fillCache(t, cache, "v1.0.0")
	for name, value := range map[string]string{"GOPROXY": url, "GOSUMDB": gosumdb, "GOENV": "off", "GOMODCACHE": cache} {
		t.Setenv(name, value)
	}
	for name, content := range world.project("v1.0.0") {
		mustWriteFile(t, filepath.Join(root, name), content)
	}
	return root
}

func readWorldFile(t *testing.T, root, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// update of every module writes go.mod and go.sum as tidy has them at the
// new versions, whether or not the graph has a module go.mod does not name.
func TestUpdateOfManyModulesWritesGoSum(t *testing.T) {
	for _, extra := range []bool{false, true} {
		world, srv := newGoWorld(t, 24, 4, true, extra, 0)
		root := goWorldProject(t, world, srv.URL, world.vkey+" "+srv.URL+"/db")
		code, _, stderr := runHermetic(t, "update", "--project", root)
		if code != ExitSuccess {
			t.Fatalf("exit %d\n%s", code, stderr)
		}
		want := world.project("v1.1.0")
		for _, name := range []string{"go.mod", "go.sum"} {
			if got := readWorldFile(t, root, name); got != want[name] {
				t.Errorf("extra %v: %s:\n%s\nwant:\n%s", extra, name, got, want[name])
			}
		}
	}
}

// With a checksum database that does not answer, go.sum keeps its bytes and
// is left to restore, while go.mod is written.
func TestUpdateLeavesGoSumWithoutTheSumDB(t *testing.T) {
	world, srv := newGoWorld(t, 6, 2, true, false, 0)
	root := goWorldProject(t, world, srv.URL, world.vkey+" "+srv.URL+"/nowhere")
	code, _, stderr := runHermetic(t, "update", "--project", root)
	if code != ExitSuccess || !strings.Contains(stderr, "go.sum is left to restore: ") {
		t.Fatalf("exit %d\n%s", code, stderr)
	}
	if got, want := readWorldFile(t, root, "go.sum"), world.project("v1.0.0")["go.sum"]; got != want {
		t.Errorf("go.sum:\n%s\nwant it as it was:\n%s", got, want)
	}
	if got, want := readWorldFile(t, root, "go.mod"), world.project("v1.1.0")["go.mod"]; got != want {
		t.Errorf("go.mod:\n%s\nwant:\n%s", got, want)
	}
}

// update of modules whose graph has one go.mod does not name reads their zips
// side by side, each once: once it has served the 4 direct modules, which
// import 9 others each, the proxy answers none before 16 wait. A step for
// itself asks for 9 at most.
func TestUpdateReadsZipsAheadSideBySide(t *testing.T) {
	const modules, direct, atOnce = 40, 4, 16
	world, _ := newGoWorld(t, modules, direct, true, true, 0)
	var mu sync.Mutex
	waiting := 0
	full := make(chan struct{})
	release := sync.OnceFunc(func() { close(full) })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mod, file, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/@v/")
		if strings.HasSuffix(file, ".zip") && len(world.imports(mod)) == 0 {
			mu.Lock()
			if waiting++; waiting == atOnce {
				release()
			}
			mu.Unlock()
			select {
			case <-full:
			case <-time.After(hangLimit):
				t.Errorf("a zip waited %v for %d others", hangLimit, atOnce-1)
				release()
			}
		}
		world.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	root := goWorldProject(t, world, srv.URL, world.vkey+" "+srv.URL+"/db")
	code, _, stderr := runHermetic(t, "update", "--project", root)
	if code != ExitSuccess {
		t.Fatalf("exit %d\n%s", code, stderr)
	}
	want := world.project("v1.1.0")
	for _, name := range []string{"go.mod", "go.sum"} {
		if got := readWorldFile(t, root, name); got != want[name] {
			t.Errorf("%s:\n%s\nwant:\n%s", name, got, want[name])
		}
	}
	if world.count["zip"] != modules {
		t.Errorf("%d zips asked for, want %d", world.count["zip"], modules)
	}
}

// A zip that cannot be had when it is read ahead is asked for again by its
// module's own step. When it never comes, go.mod is written, and go.sum is left
// to restore with the reason, since guget does not know what go get would
// write. When it comes the second time, both files are written.
func TestUpdateAfterAFailedReadAhead(t *testing.T) {
	for _, comesBack := range []bool{false, true} {
		world, _ := newGoWorld(t, 24, 4, true, true, 0)
		var asked atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/example.com/m9/@v/v1.1.0.zip" && (asked.Add(1) == 1 || !comesBack) {
				http.NotFound(w, r)
				return
			}
			world.ServeHTTP(w, r)
		}))
		t.Cleanup(srv.Close)
		root := goWorldProject(t, world, srv.URL, world.vkey+" "+srv.URL+"/db")
		code, _, stderr := runHermetic(t, "update", "--project", root)
		if code != ExitSuccess {
			t.Fatalf("comes back %v: exit %d\n%s", comesBack, code, stderr)
		}
		wantSum, wantNote, wantAsked := world.project("v1.0.0")["go.sum"], true, int32(2)
		if comesBack {
			wantSum, wantNote, wantAsked = world.project("v1.1.0")["go.sum"], false, 2
		}
		if got, want := readWorldFile(t, root, "go.mod"), world.project("v1.1.0")["go.mod"]; got != want {
			t.Errorf("comes back %v: go.mod:\n%s\nwant:\n%s", comesBack, got, want)
		}
		if got := readWorldFile(t, root, "go.sum"); got != wantSum {
			t.Errorf("comes back %v: go.sum:\n%s\nwant:\n%s", comesBack, got, wantSum)
		}
		if strings.Contains(stderr, "go.sum is left to restore: example.com/m9@v1.1.0: not found on ") != wantNote {
			t.Errorf("comes back %v: stderr:\n%s", comesBack, stderr)
		}
		if n := asked.Load(); n != wantAsked {
			t.Errorf("comes back %v: the zip was asked for %d times, want %d", comesBack, n, wantAsked)
		}
	}
}
