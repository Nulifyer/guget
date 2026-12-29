package gomod

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/mod/module"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// fetchLimit ends a test whose fetches wait for each other; none waits
// that long when it passes.
const fetchLimit = 20 * time.Second

// flatModules is count modules example.com/z0 and on, at v1.0.0 and v1.1.0,
// that need nothing, and a project that imports each.
func flatModules(count int) (sumProxy, map[string]string) {
	proxy := sumProxy{modules: map[string]map[string]map[string]string{}}
	var requires, imports []string
	for i := range count {
		path := fmt.Sprintf("example.com/z%02d", i)
		files := map[string]string{"go.mod": gomodFile(path, "1.21"), "z.go": goFile("z")}
		proxy.modules[path] = map[string]map[string]string{"v1.0.0": files, "v1.1.0": files}
		requires, imports = append(requires, path+" v1.0.0"), append(imports, path)
	}
	return proxy, map[string]string{"go.mod": gomodFile("example.com/m", "1.22", requires...), "main.go": goFile("main", imports...), "go.sum": ""}
}

// updateAll plans v1.1.0 of every requirement of dir, each on top of the
// ones before.
func updateAll(t *testing.T, ctx context.Context, a *Adapter, dir string) []edit.Change {
	t.Helper()
	projects, _ := a.Load(dir, []string{filepath.Join(dir, "go.mod")})
	var pending []edit.Change
	for i := range projects[0].Dependencies {
		up, err := a.UpdateVersion(ctx, pending, projects[0], i, "v1.1.0")
		if err != nil {
			t.Fatal(err)
		}
		pending = up.Changes
	}
	return pending
}

// Updates of a go.mod that names every module of its graph read no zip. The
// go.sum write then reads them side by side, maxPackageLoads at once: the
// proxy answers none before that many wait.
func TestUpdatesReadZipsSideBySide(t *testing.T) {
	proxy, files := flatModules(2 * maxPackageLoads)
	var mu sync.Mutex
	zips, now, most := 0, 0, 0
	full := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".zip") {
			mu.Lock()
			zips, now = zips+1, now+1
			most = max(most, now)
			if zips == maxPackageLoads {
				close(full)
			}
			mu.Unlock()
			defer func() { mu.Lock(); now--; mu.Unlock() }()
			select {
			case <-full:
			case <-r.Context().Done():
				return
			}
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(context.Background(), fetchLimit)
	defer cancel()
	a := sumTestAdapter(t, srv.URL)
	dir := t.TempDir()
	writeFiles(t, dir, files)
	changes := updateAll(t, ctx, a, dir)
	mu.Lock()
	if zips != 0 {
		t.Errorf("planning the updates read %d zips, want none", zips)
	}
	mu.Unlock()
	change, _, ok, why, err := a.WriteLock(ctx, filepath.Join(dir, "go.sum"), changes, nil)
	if err != nil || !ok {
		t.Fatalf("WriteLock: ok %v, why %q, err %v", ok, why, err)
	}
	var want strings.Builder
	for i := range 2 * maxPackageLoads {
		want.WriteString(sumLines(t, proxy, fmt.Sprintf("example.com/z%02d", i), "v1.1.0"))
	}
	if string(change.After) != want.String() {
		t.Errorf("go.sum:\n%s\nwant:\n%s", change.After, want.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if zips != 2*maxPackageLoads || most != maxPackageLoads {
		t.Errorf("%d zips, at most %d at once; want %d and %d", zips, most, 2*maxPackageLoads, maxPackageLoads)
	}
}

// The first zip that cannot be had stops the others, and its error is the
// one reported.
func TestAFailedZipStopsTheOthers(t *testing.T) {
	proxy, files := flatModules(2 * maxPackageLoads)
	var mu sync.Mutex
	zips := 0
	others := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".zip") {
			mu.Lock()
			zips++
			first := zips == 1
			if zips == maxPackageLoads {
				close(others)
			}
			mu.Unlock()
			if first {
				<-others
				http.NotFound(w, r)
				return
			}
			<-r.Context().Done()
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(context.Background(), fetchLimit)
	defer cancel()
	a := sumTestAdapter(t, srv.URL)
	dir := t.TempDir()
	writeFiles(t, dir, files)
	_, _, ok, _, err := a.WriteLock(ctx, filepath.Join(dir, "go.sum"), nil, nil)
	if ok || err == nil || ctx.Err() != nil || !strings.Contains(err.Error(), "@v1.0.0: not found on ") {
		t.Fatalf("WriteLock = ok %v, err %v; want the zip that was not found", ok, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if zips != maxPackageLoads {
		t.Errorf("%d zips asked for, want none after the first %d", zips, maxPackageLoads)
	}
}

// Wherever goGetEdit skips a module's packages, loading them adds no
// requirement: every scenario's go.mod, with each module of the universe at
// each version.
func TestSkippedImportsAddNothing(t *testing.T) {
	srv := httptest.NewServer(sumProxy{modules: sumUniverse()})
	t.Cleanup(srv.Close)
	ctx := context.Background()
	skipped, loaded := 0, 0
	for _, sc := range sumScenarios {
		goMod, ok := readTestdata(t, filepath.Join("testdata", "gosum", sc.name), "before.mod")
		if !ok {
			t.Fatalf("%s is not recorded", sc.name)
		}
		a := sumTestAdapter(t, srv.URL)
		for path, versions := range sumUniverse() {
			for version := range versions {
				target := module.Version{Path: path, Version: version}
				r, err := a.newGraphRun(ctx, t.TempDir(), []byte(goMod), "test")
				if err != nil {
					continue
				}
				roots := map[string]string{}
				for _, m := range r.roots {
					roots[m.Path] = m.Version
				}
				roots[path] = version
				g, err := r.settle(ctx, roots, target)
				if err != nil {
					continue
				}
				if !r.importsAddNothing(roots, g, target) {
					loaded++
					continue
				}
				skipped++
				added, err := r.rootImports(ctx, roots, g, target)
				if _, refused := err.(*tidyRefusal); err != nil && !refused || len(added) > 0 {
					t.Errorf("%s: %s: added %v, err %v", sc.name, target, added, err)
				}
			}
		}
	}
	if skipped == 0 || loaded == 0 {
		t.Errorf("%d skipped, %d loaded; want some of each", skipped, loaded)
	}
}

// WriteLock fails when the checksum database cannot be reached.
func TestWriteLockFailsWithoutTheSumDB(t *testing.T) {
	proxy := sumProxy{modules: sumUniverse()}
	srv := httptest.NewServer(proxy)
	t.Cleanup(srv.Close)
	db := newSumDBServer(t, proxy, "")
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	a := sumDBAdapter(t, srv.URL, db.vkey+" "+gone.URL)
	dir, up := replayScenario(t, "update-direct", a)
	var change edit.Change
	change, _, ok, _, err := a.WriteLock(context.Background(), filepath.Join(dir, "go.sum"), up.Changes, []ecosystem.LockMove(nil))
	if ok || change.Path != "" || err == nil || !strings.Contains(err.Error(), "verifying example.com/a@v1.1.0") {
		t.Fatalf("WriteLock = %v, ok %v, err %v; want the lookup's failure", change.Path, ok, err)
	}
}
