package gomod

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sort"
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
				added, err := r.rootImports(ctx, roots, g, []string{target.Path})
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

// ReadAhead before the updates of a batch changes nothing but when zips are
// read: for every scenario's project, moved to several sets of newer
// versions, the steps and the go.sum write give the same with it and
// without, also when one module's zip cannot be had, and it asks the proxy
// for no file they do not.
func TestReadAheadChangesNothing(t *testing.T) {
	universe := sumUniverse()
	type result struct {
		steps, lock string
		asked       map[string]bool
		ahead       int // zips ReadAhead asked for
	}
	run := func(t *testing.T, sc sumScenario, shift int, broken string, ahead bool) result {
		t.Helper()
		var mu sync.Mutex
		res := result{asked: map[string]bool{}}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			res.asked[r.URL.Path] = true
			mu.Unlock()
			if broken != "" && strings.HasPrefix(r.URL.Path, "/"+broken+"/@v/") && strings.HasSuffix(r.URL.Path, ".zip") {
				http.NotFound(w, r)
				return
			}
			sumProxy{modules: universe}.ServeHTTP(w, r)
		}))
		defer srv.Close()
		a := sumTestAdapter(t, srv.URL)
		dir := t.TempDir()
		rec := filepath.Join("testdata", "gosum", sc.name)
		beforeMod, _ := readTestdata(t, rec, "before.mod")
		beforeSum, _ := readTestdata(t, rec, "before.sum")
		writeFiles(t, dir, sc.files())
		writeFiles(t, dir, map[string]string{"go.mod": beforeMod, "go.sum": beforeSum})
		projects, _ := a.Load(dir, []string{filepath.Join(dir, "go.mod")})
		var deps []int
		var versions []string
		for i, dep := range projects[0].Dependencies {
			var newer []string
			for v := range universe[dep.Name] {
				if cmpVersion(v, dep.Spec) > 0 {
					newer = append(newer, v)
				}
			}
			sort.Strings(newer)
			if len(newer) > 0 {
				deps, versions = append(deps, i), append(versions, newer[(i+shift)%len(newer)])
			}
		}
		ctx := context.Background()
		if ahead {
			a.ReadAhead(ctx, projects[0], deps, versions)
			mu.Lock()
			for path := range res.asked {
				if strings.HasSuffix(path, ".zip") {
					res.ahead++
				}
			}
			mu.Unlock()
		}
		var pending []edit.Change
		for i, dep := range deps {
			up, err := a.UpdateVersion(ctx, pending, projects[0], dep, versions[i])
			if err != nil {
				res.steps += fmt.Sprintf("%s: %v\n", projects[0].Dependencies[dep].Name, err)
				continue
			}
			pending = up.Changes
			res.steps += string(up.Changes[0].After)
		}
		if len(pending) > 0 {
			change, _, ok, why, err := a.WriteLock(ctx, filepath.Join(dir, "go.sum"), pending, nil)
			res.lock = fmt.Sprintf("ok %v, why %q, err %v\n%s", ok, why, err, change.After)
			res.lock = strings.ReplaceAll(res.lock, srv.URL, "proxy")
			res.lock = strings.ReplaceAll(res.lock, strings.TrimPrefix(srv.URL, "http://"), "proxy")
		}
		return res
	}
	read, failed := 0, 0
	for _, sc := range sumScenarios {
		for shift := range 4 {
			before := read
			brokens := []string{""} // then each module whose zip is asked for
			for i := 0; i < len(brokens); i++ {
				broken := brokens[i]
				if i > 0 && read == before {
					break // no zip is read ahead here
				}
				without, with := run(t, sc, shift, broken, false), run(t, sc, shift, broken, true)
				if with.steps != without.steps || with.lock != without.lock {
					t.Errorf("%s, versions %d, without %q:\n%s%s\nwant:\n%s%s", sc.name, shift, broken, with.steps, with.lock, without.steps, without.lock)
				}
				if broken != "" {
					// How many zips a failure stops is up to timing.
					if with.ahead > 0 && strings.Contains(with.lock, "not found on ") {
						failed++
					}
					continue
				}
				read += with.ahead
				for path := range without.asked {
					if name, _, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/@v/"); strings.HasSuffix(path, ".zip") && !slices.Contains(brokens, name) {
						brokens = append(brokens, name)
					}
				}
				for path := range with.asked {
					if !without.asked[path] {
						t.Errorf("%s, versions %d: asked for %s, which the updates do not read", sc.name, shift, path)
					}
				}
			}
		}
	}
	if read == 0 || failed == 0 {
		t.Errorf("%d zips read ahead, %d runs with a failed one; want some of each", read, failed)
	}
}

// replaceChange is pending with change in place of the one of its file, as
// the planner keeps the steps' changes.
func replaceChange(pending []edit.Change, change edit.Change) []edit.Change {
	pending = slices.Clone(pending)
	for i := range pending {
		if pending[i].Path == change.Path {
			pending[i] = change
			return pending
		}
	}
	return append(pending, change)
}

// ReadAhead of a module in a workspace whose go.work owns a version that
// moves too reads what the steps and the go.sum write read, and changes
// nothing. Load gives the go.work's version to a project of its own; the
// second case has one project hold both files' versions, the go.work's last.
func TestReadAheadWithAGoWorkVersion(t *testing.T) {
	proxy := sumProxy{modules: map[string]map[string]map[string]string{}}
	for _, name := range []string{"a", "b", "w", "x"} {
		path := "example.com/" + name
		var requires []string
		if name == "a" || name == "b" {
			requires = []string{"example.com/x v1.0.0"} // imported by none
		}
		files := map[string]string{"go.mod": gomodFile(path, "1.21", requires...), name + ".go": goFile(name)}
		proxy.modules[path] = map[string]map[string]string{"v1.0.0": files, "v1.1.0": files}
	}
	for _, oneProject := range []bool{false, true} {
		run := func(ahead bool) (files string, asked map[string]bool, zipsAhead int) {
			var mu sync.Mutex
			asked = map[string]bool{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				asked[r.URL.Path] = true
				mu.Unlock()
				proxy.ServeHTTP(w, r)
			}))
			defer srv.Close()
			a, ctx, dir := sumTestAdapter(t, srv.URL), context.Background(), t.TempDir()
			writeFiles(t, dir, map[string]string{
				"go.work":   "go 1.22\n\nuse ./m\n\nreplace example.com/old => example.com/w v1.0.0\n",
				"m/go.mod":  gomodFile("example.com/m", "1.22", "example.com/a v1.0.0", "example.com/b v1.0.0"),
				"m/main.go": goFile("main", "example.com/a", "example.com/b"),
				"m/go.sum":  "",
			})
			projects, warnings := a.Load(dir, []string{filepath.Join(dir, "go.work")})
			if len(projects) != 2 || len(warnings) > 0 || len(projects[0].Dependencies) != 1 || len(projects[1].Dependencies) != 2 {
				t.Fatalf("Load: %+v, %v", projects, warnings)
			}
			for _, p := range projects {
				for _, dep := range p.Dependencies {
					if dep.VersionOwner != p.Manifest {
						t.Fatalf("%s: the version of %s is in %s", p.Manifest, dep.Name, dep.VersionOwner)
					}
				}
			}
			if oneProject {
				projects[1].Dependencies = append(projects[1].Dependencies, projects[0].Dependencies[0])
				projects = projects[1:]
			}
			if ahead {
				for _, p := range projects {
					deps, versions := []int{}, []string{}
					for i := range p.Dependencies {
						deps, versions = append(deps, i), append(versions, "v1.1.0")
					}
					a.ReadAhead(ctx, p, deps, versions)
				}
				for path := range asked {
					if strings.HasSuffix(path, ".zip") {
						zipsAhead++
					}
				}
			}
			var pending []edit.Change
			for _, p := range projects {
				for i := range p.Dependencies {
					up, err := a.UpdateVersion(ctx, pending, p, i, "v1.1.0")
					if err != nil {
						t.Fatal(err)
					}
					pending = replaceChange(pending, up.Changes[0])
				}
			}
			change, _, ok, why, err := a.WriteLock(ctx, filepath.Join(dir, "m", "go.sum"), pending, nil)
			if err != nil || !ok {
				t.Fatalf("WriteLock: ok %v, why %q, err %v", ok, why, err)
			}
			slices.SortFunc(pending, func(a, b edit.Change) int { return strings.Compare(a.Path, b.Path) })
			for _, c := range append(pending, change) {
				files += filepath.Base(c.Path) + ":\n" + string(c.After)
			}
			return files, asked, zipsAhead
		}
		want, wantAsked, _ := run(false)
		got, asked, zips := run(true)
		if got != want {
			t.Errorf("one project %v:\n%s\nwant:\n%s", oneProject, got, want)
		}
		if !maps.Equal(asked, wantAsked) {
			t.Errorf("one project %v: asked for %v, want %v", oneProject, slices.Sorted(maps.Keys(asked)), slices.Sorted(maps.Keys(wantAsked)))
		}
		if zips != 2 {
			t.Errorf("one project %v: %d zips read ahead, want a's and b's", oneProject, zips)
		}
	}
}

// The steps of a plan read each go.mod of the graph once: one that
// changes in the module cache after the first step still counts in the second,
// and in the go.sum write. A go.mod that could not be read is asked for
// again.
func TestStepsShareTheGoModsTheyRead(t *testing.T) {
	mod := func(name string, requires ...string) map[string]string {
		return map[string]string{"go.mod": gomodFile("example.com/"+name, "1.21", requires...), name + ".go": goFile(name)}
	}
	c := mod("c", "example.com/s v1.1.0")
	c["c.go"] = goFile("c", "example.com/s")
	proxy := sumProxy{modules: map[string]map[string]map[string]string{
		"example.com/a": {"v1.0.0": mod("a"), "v1.1.0": mod("a")},
		"example.com/c": {"v1.0.0": mod("c"), "v1.1.0": c},
		"example.com/s": {"v1.0.0": mod("s"), "v1.1.0": mod("s")},
	}}
	down := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down && strings.HasSuffix(r.URL.Path, "/a/@v/v1.1.0.mod") {
			http.Error(w, "no", http.StatusForbidden)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	a, ctx, dir := sumTestAdapter(t, srv.URL), context.Background(), t.TempDir()
	cached := filepath.Join(a.env.moduleCacheDir(), "cache", "download", "example.com", "s", "@v")
	writeFiles(t, cached, map[string]string{"v1.0.0.mod": gomodFile("example.com/s", "1.21")})
	writeFiles(t, dir, map[string]string{
		"go.mod":  gomodFile("example.com/m", "1.22", "example.com/a v1.0.0", "example.com/c v1.0.0", "example.com/s v1.0.0"),
		"main.go": goFile("main", "example.com/a", "example.com/c", "example.com/s"), "go.sum": "",
	})
	projects, _ := a.Load(dir, []string{filepath.Join(dir, "go.mod")})
	if _, err := a.goGetEdit(ctx, dir, []byte(gomodFile("example.com/m", "1.22", "example.com/a v1.0.0")), modVersion("example.com/a", "v1.1.0"), nil); err == nil {
		t.Fatal("a go.mod the proxy refuses was read")
	}
	down = false
	first, err := a.UpdateVersion(ctx, nil, projects[0], 0, "v1.1.0")
	if err != nil {
		t.Fatal(err)
	}
	if _, kept := a.trees(ctx).goMods().get(modVersion("example.com/a", "v1.1.0")); !kept {
		t.Error("the go.mod refused once was not read again")
	}
	writeFiles(t, cached, map[string]string{"v1.0.0.mod": "require (\n"})
	second, err := a.UpdateVersion(ctx, first.Changes, projects[0], 1, "v1.1.0")
	if err != nil {
		t.Fatal(err)
	}
	want := gomodFile("example.com/m", "1.22", "example.com/a v1.1.0", "example.com/c v1.1.0", "example.com/s v1.1.0")
	if got := string(second.Changes[0].After); got != want {
		t.Errorf("go.mod:\n%s\nwant s raised with c:\n%s", got, want)
	}
	change, _, ok, why, err := a.WriteLock(ctx, filepath.Join(dir, "go.sum"), second.Changes, nil)
	if err != nil || !ok {
		t.Fatalf("WriteLock: ok %v, why %q, err %v", ok, why, err)
	}
	if want := sumLines(t, proxy, "example.com/a", "v1.1.0") + sumLines(t, proxy, "example.com/c", "v1.1.0") + sumLines(t, proxy, "example.com/s", "v1.1.0"); string(change.After) != want {
		t.Errorf("go.sum:\n%s\nwant:\n%s", change.After, want)
	}
}

func modVersion(path, version string) module.Version {
	return module.Version{Path: path, Version: version}
}
