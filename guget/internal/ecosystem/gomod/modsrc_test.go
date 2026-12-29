package gomod

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/mod/module"
	"golang.org/x/mod/sumdb/dirhash"

	"github.com/nulifyer/guget/internal/ecosystem/fetch"
)

// testZip is a module zip of m with files, by name under path@version/.
func testZip(t testing.TB, m module.Version, files map[string]string, extra ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	prefix := m.Path + "@" + m.Version + "/"
	for _, name := range append(slices.Sorted(maps.Keys(files)), extra...) {
		f, err := w.Create(prefix + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(files[name])); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestZipHashMatchesDirhash(t *testing.T) {
	m := module.Version{Path: "example.com/m", Version: "v1.0.0"}
	files := map[string]string{"go.mod": "module example.com/m\n", "z.go": "package m\n", "a/b.go": "package b\n", "LICENSE": strings.Repeat("x", 1<<16)}
	for i := range 100 {
		files[fmt.Sprintf("p%d/f.go", i)] = fmt.Sprintf("package p%d\n", i)
	}
	for _, tt := range []struct {
		name string
		data []byte
	}{
		{name: "files", data: testZip(t, m, files)},
		{name: "a directory entry", data: testZip(t, m, files, "dir/")},
		{name: "one file", data: testZip(t, m, map[string]string{"go.mod": "module example.com/m\n"})},
	} {
		t.Run(tt.name, func(t *testing.T) {
			z, err := openModuleZip(m, tt.data)
			if err != nil {
				t.Fatal(err)
			}
			got, err := z.hash()
			if err != nil {
				t.Fatal(err)
			}
			path := t.TempDir() + "/m.zip"
			if err := os.WriteFile(path, tt.data, 0o644); err != nil {
				t.Fatal(err)
			}
			want, err := dirhash.HashZip(path, dirhash.Hash1)
			if err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Errorf("hash = %s, dirhash.HashZip = %s", got, want)
			}
		})
	}
}

func TestZipHashFailsOnACorruptFile(t *testing.T) {
	m := module.Version{Path: "example.com/m", Version: "v1.0.0"}
	data := testZip(t, m, map[string]string{"go.mod": "module example.com/m\n", "a.go": strings.Repeat("package m\n", 1000)})
	// Flip a byte of a.go's deflated data: its CRC no longer matches.
	at := bytes.Index(data, []byte("a.go")) + len("a.go") + 10
	data[at] ^= 0xff
	z, err := openModuleZip(m, data)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := z.hash(); err == nil {
		t.Fatal("hash of a corrupt zip: no error")
	}
}

// BenchmarkZipHash hashes the zip GUGET_BENCH_ZIP names, of
// GUGET_BENCH_MODULE (path@version).
func BenchmarkZipHash(b *testing.B) {
	path, mod := os.Getenv("GUGET_BENCH_ZIP"), os.Getenv("GUGET_BENCH_MODULE")
	if path == "" {
		b.Skip("GUGET_BENCH_ZIP unset")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		b.Fatal(err)
	}
	p, v, _ := strings.Cut(mod, "@")
	z, err := openModuleZip(module.Version{Path: p, Version: v}, data)
	if err != nil {
		b.Fatal(err)
	}
	b.Run("parallel", func(b *testing.B) {
		for b.Loop() {
			if _, err := z.hash(); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("dirhash", func(b *testing.B) {
		for b.Loop() {
			if _, err := dirhash.HashZip(path, dirhash.Hash1); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func TestTreeStoreFetchesOnce(t *testing.T) {
	s := newTreeStore()
	m := module.Version{Path: "example.com/m", Version: "v1.0.0"}
	var fetches atomic.Int32
	fetchTree := func(context.Context) (modFiles, string, int64, error) {
		fetches.Add(1)
		return dirFiles{root: "x"}, "h1:x", 1, nil
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if _, err := s.get(context.Background(), m, fetchTree); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := fetches.Load(); n != 1 {
		t.Errorf("%d fetches, want 1", n)
	}
}

func TestTreeStoreKeepsNoFailure(t *testing.T) {
	s := newTreeStore()
	m := module.Version{Path: "example.com/m", Version: "v1.0.0"}
	fail := errors.New("proxy down")
	if _, err := s.get(context.Background(), m, func(context.Context) (modFiles, string, int64, error) { return nil, "", 0, fail }); !errors.Is(err, fail) {
		t.Fatalf("err = %v", err)
	}
	c, err := s.get(context.Background(), m, func(context.Context) (modFiles, string, int64, error) { return dirFiles{}, "h1:x", 0, nil })
	if err != nil || c.hash != "h1:x" {
		t.Fatalf("second fetch: %v, %v", c, err)
	}
}

func TestTreeStoreRetriesAnotherCallersCancelledFetch(t *testing.T) {
	s := newTreeStore()
	m := module.Version{Path: "example.com/m", Version: "v1.0.0"}
	started, release := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	go s.get(ctx, m, func(ctx context.Context) (modFiles, string, int64, error) {
		close(started)
		<-release
		return nil, "", 0, ctx.Err()
	})
	<-started
	done := make(chan error)
	go func() {
		_, err := s.get(context.Background(), m, func(context.Context) (modFiles, string, int64, error) { return dirFiles{}, "h1:x", 0, nil })
		done <- err
	}()
	cancel()
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("waiter: %v", err)
	}
}

func TestTreeStoreDropsTheOldestPastItsBudget(t *testing.T) {
	s := newTreeStore()
	tree := func(size int64) func(context.Context) (modFiles, string, int64, error) {
		return func(context.Context) (modFiles, string, int64, error) { return zipFiles{}, "h1:x", size, nil }
	}
	a := module.Version{Path: "example.com/a", Version: "v1.0.0"}
	b := module.Version{Path: "example.com/b", Version: "v1.0.0"}
	big := module.Version{Path: "example.com/big", Version: "v1.0.0"}
	s.get(context.Background(), a, tree(maxKeptTrees/2))
	s.get(context.Background(), b, tree(maxKeptTrees/2+1))
	if _, ok := s.calls[a]; ok {
		t.Error("a still kept past the budget")
	}
	if _, ok := s.calls[b]; !ok {
		t.Error("b not kept")
	}
	s.get(context.Background(), big, tree(maxKeptTrees+1))
	if _, ok := s.calls[big]; ok {
		t.Error("a tree larger than the budget kept")
	}
}

func TestTreeStoreDropsItsTreesOnceIdle(t *testing.T) {
	synctest.Test(t, testTreeStoreDropsItsTrees)
}

func testTreeStoreDropsItsTrees(t *testing.T) {
	s := newTreeStore()
	s.idle = 20 * time.Millisecond
	kept := func() int {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.calls)
	}
	a := module.Version{Path: "example.com/a", Version: "v1.0.0"}
	b := module.Version{Path: "example.com/b", Version: "v1.0.0"}
	tree := func(context.Context) (modFiles, string, int64, error) { return zipFiles{}, "h1:x", 1, nil }
	s.get(context.Background(), a, tree)
	started, release := make(chan struct{}), make(chan struct{})
	go s.get(context.Background(), b, func(context.Context) (modFiles, string, int64, error) {
		close(started)
		<-release
		return zipFiles{}, "h1:x", 1, nil
	})
	<-started
	time.Sleep(3 * s.idle)
	if n := kept(); n != 2 {
		t.Fatalf("%d trees kept while a get runs, want 2", n)
	}
	close(release)
	synctest.Wait()
	time.Sleep(s.idle)
	synctest.Wait()
	if n := kept(); n != 0 {
		t.Fatalf("%d trees kept once idle", n)
	}
}

func TestAdapterTreesDropOnceIdle(t *testing.T) {
	env := map[string]string{"GOPROXY": "https://proxy.example", "HOME": t.TempDir()}
	a := New(Options{Env: func(k string) string { return env[k] }})
	if a.trees(context.Background()).idle != ownTreesIdle || ownTreesIdle <= 0 {
		t.Error("the Adapter's own store keeps its trees until quit")
	}
	if a.trees(fetch.WithMemo(context.Background(), fetch.NewMemo())).idle != 0 {
		t.Error("the memo's store drops its trees before the command ends")
	}
}

func TestTreesAreSharedThroughTheMemo(t *testing.T) {
	env := map[string]string{"GOPROXY": "https://proxy.example", "HOME": t.TempDir()}
	a1 := New(Options{Env: func(k string) string { return env[k] }})
	a2 := New(Options{Env: func(k string) string { return env[k] }})
	if a1.trees(context.Background()) == a2.trees(context.Background()) {
		t.Error("two adapters share a store without a memo")
	}
	ctx := fetch.WithMemo(context.Background(), fetch.NewMemo())
	if a1.trees(ctx) != a2.trees(ctx) {
		t.Error("one memo, two stores")
	}
	other := map[string]string{"GOPROXY": "https://other.example", "HOME": env["HOME"]}
	a3 := New(Options{Env: func(k string) string { return other[k] }})
	if a3.trees(ctx) == a1.trees(ctx) {
		t.Error("another GOPROXY shares the store")
	}
}

// Trees fetched ahead push no other out, stop at their own budget, and count
// as kept from the first get on.
func TestTreeStoreHoldsTreesAhead(t *testing.T) {
	s, ctx := newTreeStore(), context.Background()
	version := func(path string) module.Version {
		return module.Version{Path: "example.com/" + path, Version: "v1.0.0"}
	}
	fetches := map[string]int{}
	tree := func(path string, size int64) func(context.Context) (modFiles, string, int64, error) {
		return func(context.Context) (modFiles, string, int64, error) {
			fetches[path]++
			return zipFiles{}, "h1:x", size, nil
		}
	}
	s.get(ctx, version("a"), tree("a", maxKeptTrees))
	s.load(ctx, version("b"), true, tree("b", 1))
	s.load(ctx, version("c"), true, tree("c", maxAheadTrees))
	if _, err := s.load(ctx, version("d"), true, tree("d", 1)); err != errAheadFull || fetches["d"] != 0 {
		t.Errorf("past the budget: err %v, %d fetches", err, fetches["d"])
	}
	s.get(ctx, version("a"), tree("a", maxKeptTrees))
	s.get(ctx, version("b"), tree("b", 1)) // kept now: a is over the budget
	s.get(ctx, version("c"), tree("c", maxAheadTrees))
	if fetches["a"] != 1 || fetches["b"] != 1 || fetches["c"] != 1 {
		t.Errorf("fetches %v, want one each", fetches)
	}
	if _, ok := s.calls[version("a")]; ok || s.ahead != 0 || s.size != 1+maxAheadTrees {
		t.Errorf("a kept %v, %d bytes ahead, %d kept; want false, 0, %d", ok, s.ahead, s.size, int64(1+maxAheadTrees))
	}
}

// The go.mod files go with the trees once nothing asks for either.
func TestTreeStoreDropsItsGoModsOnceIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTreeStore()
		s.idle = 20 * time.Millisecond
		m := module.Version{Path: "example.com/m", Version: "v1.0.0"}
		s.goMods().keep(m, keptGoMod{s: &modSummary{}})
		time.Sleep(s.idle / 2)
		if _, ok := s.goMods().get(m); !ok {
			t.Error("dropped before it was idle")
		}
		time.Sleep(s.idle * 3 / 4)
		if _, ok := s.goMods().get(m); !ok {
			t.Error("dropped though a run asked in between")
		}
		time.Sleep(2 * s.idle)
		synctest.Wait()
		if _, ok := s.goMods().get(m); ok {
			t.Error("kept once idle")
		}
	})
}
