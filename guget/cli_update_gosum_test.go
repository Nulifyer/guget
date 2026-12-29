package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
