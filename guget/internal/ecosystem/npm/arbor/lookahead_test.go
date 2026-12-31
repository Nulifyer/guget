package arbor

import (
	"context"
	"fmt"
	"maps"
	"sync"
	"testing"
	"time"
)

// askedRegistry records what the builder asks reg for.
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

func (r *askedRegistry) Manifest(ctx context.Context, name, version string) (*Object, error) {
	r.note("manifest " + name + "@" + version)
	return r.Registry.Manifest(ctx, name, version)
}

// The lookahead asks for nothing the builder would not read, each once,
// and the lockfile comes out the same.
func TestLookaheadAsksWhatTheBuildReads(t *testing.T) {
	run := func(t *testing.T, sc scenario, ahead bool) (string, map[string]int, bool) {
		lookaheadOn = ahead
		defer func() { lookaheadOn = true }()
		after := sc.after
		if after == "" {
			after = sc.pkg
		}
		tree, err := tryLoadScenario(t, sc, "lock0.json", after, sc.afterWorkspace)
		if err != nil {
			return "", nil, false
		}
		reg := newFakeRegistry("http://registry.test/", sc.registry...)
		reg.stage = 1
		asked := &askedRegistry{Registry: reg, asked: map[string]int{}}
		req := Request{Update: map[string]string{}, StrictPeers: sc.strict}
		for _, name := range sc.update {
			req.Update[name] = ""
		}
		res, err := Build(context.Background(), asked, tree, req, DetectFormat([]byte(after)))
		if err != nil {
			return fmt.Sprint(err), asked.asked, false
		}
		return string(res.Lockfile), asked.asked, true
	}
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			wantOut, want, built := run(t, sc, false)
			gotOut, got, _ := run(t, sc, true)
			if gotOut != wantOut {
				t.Errorf("lookahead changes the result:\n%s", lineDiff(wantOut, gotOut))
			}
			if !built {
				return
			}
			if !maps.Equal(got, want) {
				t.Errorf("asked %v, want %v", got, want)
			}
		})
	}
}

// gatedRegistry holds x's manifest back until y's is asked for, which a
// builder that steps each placed package before fetching for the next
// never does.
type gatedRegistry struct {
	Registry
	yAsked chan struct{}
	once   sync.Once
}

func (r *gatedRegistry) Manifest(ctx context.Context, name, version string) (*Object, error) {
	switch name {
	case "y":
		r.once.Do(func() { close(r.yAsked) })
	case "x":
		select {
		case <-r.yAsked:
		case <-time.After(10 * time.Second):
			return nil, fmt.Errorf("y's manifest was not asked for while x's was")
		}
	}
	return r.Registry.Manifest(ctx, name, version)
}

func TestLookaheadAsksForCousinsAtOnce(t *testing.T) {
	reg := newFakeRegistry("http://registry.test/",
		fakePackage{name: "a", versions: []fakeVersion{{v: "1.0.0", deps: map[string]string{"x": "^1.0.0"}}}},
		fakePackage{name: "b", versions: []fakeVersion{{v: "1.0.0", deps: map[string]string{"y": "^1.0.0"}}}},
		fakePackage{name: "x", versions: []fakeVersion{{v: "1.0.0"}}},
		fakePackage{name: "y", versions: []fakeVersion{{v: "1.0.0"}}},
	)
	build := func(reg Registry) []byte {
		t.Helper()
		lock, err := ParseObject([]byte(`{"name":"root","version":"1.0.0","lockfileVersion":3,"requires":true,"packages":{"":{"name":"root","version":"1.0.0"}}}`))
		if err != nil {
			t.Fatal(err)
		}
		pkg := `{"name":"root","version":"1.0.0","dependencies":{"a":"^1.0.0","b":"^1.0.0"}}`
		root, err := ParseObject([]byte(pkg))
		if err != nil {
			t.Fatal(err)
		}
		tree, err := Load(lock, root, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := Build(context.Background(), reg, tree, Request{}, DetectFormat([]byte(pkg)))
		if err != nil {
			t.Fatal(err)
		}
		return res.Lockfile
	}
	got := build(&gatedRegistry{Registry: reg, yAsked: make(chan struct{})})
	lookaheadOn = false
	defer func() { lookaheadOn = true }()
	if want := build(reg); string(got) != string(want) {
		t.Errorf("lookahead changes the lockfile:\n%s", lineDiff(string(want), string(got)))
	}
}
