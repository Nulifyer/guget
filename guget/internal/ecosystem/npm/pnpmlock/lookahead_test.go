package pnpmlock

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"
)

// askedRegistry records what the writer asks reg for.
type askedRegistry struct {
	Registry
	mu    sync.Mutex
	asked map[string]int
}

func (r *askedRegistry) note(key string) {
	r.mu.Lock()
	r.asked[key]++
	r.mu.Unlock()
}

func (r *askedRegistry) Packument(ctx context.Context, name string) (*Packument, error) {
	r.note("doc " + name)
	return r.Registry.Packument(ctx, name)
}

func (r *askedRegistry) Manifest(ctx context.Context, name, version string) (*Manifest, error) {
	r.note("manifest " + name + "@" + version)
	return r.Registry.Manifest(ctx, name, version)
}

func (r *askedRegistry) Deprecations(ctx context.Context, name string) (map[string]string, error) {
	r.note("deprecations " + name)
	return r.Registry.Deprecations(ctx, name)
}

// The lookahead asks for nothing the walk would not read, each once, and
// the lockfile comes out the same.
func TestLookaheadAsksWhatTheWalkReads(t *testing.T) {
	run := func(t *testing.T, sc scenario, major int, lock []byte, ahead bool) (string, map[string]int) {
		walkLookahead = ahead
		defer func() { walkLookahead = true }()
		reg := newFakeRegistry("http://registry.test/", sc.registry...)
		reg.stage = 1
		asked := &askedRegistry{Registry: reg, asked: map[string]int{}}
		res, err := Build(context.Background(), asked, input(t, lock, stage1Files(t, sc, major), sc.pins, major, sc.pnpmVersion(major)))
		out := fmt.Sprint(err)
		if err == nil {
			out = string(res.Lockfile)
		}
		return out, asked.asked
	}
	for _, sc := range scenarios {
		for _, major := range majorsOf(sc) {
			t.Run(sc.name+"/"+strconv.Itoa(major), func(t *testing.T) {
				lock, err := os.ReadFile(filepath.Join("testdata", "scenarios", sc.name, "lock0."+strconv.Itoa(major)+".yaml"))
				if err != nil {
					t.Skipf("not recorded: %v", err)
				}
				wantOut, want := run(t, sc, major, lock, false)
				gotOut, got := run(t, sc, major, lock, true)
				if gotOut != wantOut {
					t.Errorf("lookahead changes the result:\n%s", firstDiff(wantOut, gotOut))
				}
				if errors.Is(errFrom(wantOut), ErrUnsupported) {
					return
				}
				if !maps.Equal(got, want) {
					t.Errorf("asked %v, want %v", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
				}
				for k, n := range got {
					if n > 1 {
						t.Errorf("asked %s %d times", k, n)
					}
				}
			})
		}
	}
}

// errFrom is nil for a lockfile and ErrUnsupported for a refusal's text.
func errFrom(out string) error {
	if len(out) > len(ErrUnsupported.Error()) && out[:len(ErrUnsupported.Error())] == ErrUnsupported.Error() {
		return ErrUnsupported
	}
	return nil
}

// gatedRegistry holds a's manifest back until c's is asked for, which a
// walk that waits on each package in turn never does.
type gatedRegistry struct {
	Registry
	cAsked chan struct{}
	once   sync.Once
}

func (r *gatedRegistry) Manifest(ctx context.Context, name, version string) (*Manifest, error) {
	switch name {
	case "c":
		r.once.Do(func() { close(r.cAsked) })
	case "a":
		select {
		case <-r.cAsked:
		case <-time.After(10 * time.Second):
			return nil, fmt.Errorf("c's manifest was not asked for while a's was")
		}
	}
	return r.Registry.Manifest(ctx, name, version)
}

func TestLookaheadAsksForSiblingsAtOnce(t *testing.T) {
	reg := newFakeRegistry("http://registry.test/",
		fakePackage{name: "a", versions: []fakeVersion{{v: "1.0.0", deps: map[string]string{"x": "^1.0.0"}}}},
		fakePackage{name: "b", versions: []fakeVersion{{v: "1.0.0"}}},
		fakePackage{name: "c", versions: []fakeVersion{{v: "1.0.0", deps: map[string]string{"x": "^1.0.0"}}}},
		fakePackage{name: "x", versions: []fakeVersion{{v: "1.0.0"}}},
	)
	lock := []byte("lockfileVersion: '9.0'\n\nsettings:\n  autoInstallPeers: true\n  excludeLinksFromLockfile: false\n\nimporters:\n\n  .: {}\n")
	files := map[string]string{"package.json": `{"name":"root","version":"1.0.0","dependencies":{"a":"^1.0.0","b":"^1.0.0","c":"^1.0.0"}}`}
	gated := &gatedRegistry{Registry: reg, cAsked: make(chan struct{})}
	res, err := Build(context.Background(), gated, input(t, lock, files, nil, 10, oracleVersions[10]))
	if err != nil {
		t.Fatal(err)
	}
	walkLookahead = false
	defer func() { walkLookahead = true }()
	want, err := Build(context.Background(), reg, input(t, lock, files, nil, 10, oracleVersions[10]))
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Lockfile) != string(want.Lockfile) {
		t.Errorf("lookahead changes the lockfile:\n%s", firstDiff(string(want.Lockfile), string(res.Lockfile)))
	}
}

// busyRegistry holds each request a moment and records the most at once.
type busyRegistry struct {
	Registry
	mu        sync.Mutex
	now, most int
}

func (r *busyRegistry) hold() func() {
	r.mu.Lock()
	r.now++
	r.most = max(r.most, r.now)
	r.mu.Unlock()
	time.Sleep(2 * time.Millisecond)
	return func() {
		r.mu.Lock()
		r.now--
		r.mu.Unlock()
	}
}

func (r *busyRegistry) Packument(ctx context.Context, name string) (*Packument, error) {
	defer r.hold()()
	return r.Registry.Packument(ctx, name)
}

func (r *busyRegistry) Manifest(ctx context.Context, name, version string) (*Manifest, error) {
	defer r.hold()()
	return r.Registry.Manifest(ctx, name, version)
}

// A wide tree starts no more fetches at once than the bounds allow: the
// walk's own prefetch (16), the lookahead (maxAhead) and the walk's own read.
func TestLookaheadIsBounded(t *testing.T) {
	pkgs := []fakePackage{{name: "x", versions: []fakeVersion{{v: "1.0.0"}}}}
	hub := map[string]string{}
	root := map[string]string{"hub": "^1.0.0"}
	for i := range 60 {
		name := fmt.Sprintf("p%02d", i)
		hub[name] = "^1.0.0"
		root[fmt.Sprintf("r%02d", i)] = "^1.0.0"
		pkgs = append(pkgs,
			fakePackage{name: name, versions: []fakeVersion{{v: "1.0.0", deps: map[string]string{"x": "^1.0.0", "q" + name: "^1.0.0"}}}},
			fakePackage{name: "q" + name, versions: []fakeVersion{{v: "1.0.0"}}},
			fakePackage{name: fmt.Sprintf("r%02d", i), versions: []fakeVersion{{v: "1.0.0"}}})
	}
	pkgs = append(pkgs, fakePackage{name: "hub", versions: []fakeVersion{{v: "1.0.0", deps: hub}}})
	deps, _ := json.Marshal(root)
	lock := []byte("lockfileVersion: '9.0'\n\nsettings:\n  autoInstallPeers: true\n  excludeLinksFromLockfile: false\n\nimporters:\n\n  .: {}\n")
	files := map[string]string{"package.json": `{"name":"root","version":"1.0.0","dependencies":` + string(deps) + `}`}
	reg := &busyRegistry{Registry: newFakeRegistry("http://registry.test/", pkgs...)}
	if _, err := Build(context.Background(), reg, input(t, lock, files, nil, 10, oracleVersions[10])); err != nil {
		t.Fatal(err)
	}
	if limit := 16 + maxAhead + 1; reg.most > limit {
		t.Errorf("%d requests at once, want at most %d", reg.most, limit)
	}
}
