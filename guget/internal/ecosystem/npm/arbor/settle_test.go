package arbor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// buildSeed builds random scenario seed as npm does: a first install, then
// its change. npm 11.21.3 ends on neither of some.
func buildSeed(t *testing.T, ctx context.Context, seed uint64) error {
	t.Helper()
	sc := randomScenario(seed)
	parse := func(text string) *Object {
		o, err := ParseObject([]byte(text))
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	lock := parse(`{"name":"rand","lockfileVersion":3,"requires":true,"packages":{}}`)
	req := Request{}
	for stage, pkg := range []string{sc.pkg, sc.after} {
		if pkg == "" {
			pkg = sc.pkg
		}
		if stage == 1 {
			req.Update = map[string]string{}
			for _, name := range sc.update {
				req.Update[name] = ""
			}
		}
		tree, err := Load(lock, parse(pkg), nil)
		if err != nil {
			t.Fatal(err)
		}
		reg := newFakeRegistry("http://registry.test/", sc.registry...)
		reg.stage = stage
		res, err := Build(ctx, reg, tree, req, Format{})
		if err != nil {
			if res.Lockfile != nil {
				t.Errorf("seed %d: a lockfile with %v", seed, err)
			}
			return err
		}
		lock = parse(string(res.Lockfile))
	}
	return nil
}

// Build ends on every graph. The seeds npm finishes give a lockfile; those
// npm resolves forever are refused.
func TestBuildEnds(t *testing.T) {
	for seed, settles := range map[uint64]bool{
		2681: true, 3271: true, 4918: true,
		79: false, 1246: false, 1633: false, 3107: false, 4009: false, 4273: false, 4563: false,
	} {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			err := buildSeed(t, t.Context(), seed)
			switch {
			case settles && err != nil:
				t.Error(err)
			case !settles && (!errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "the tree does not settle: node_modules/")):
				t.Errorf("err = %v; want a tree that does not settle", err)
			}
		})
	}
}

// endsAfter is a context cancelled once it was asked left times.
type endsAfter struct {
	context.Context
	left, asked int
}

func (c *endsAfter) Err() error {
	if c.asked++; c.asked > c.left {
		return context.Canceled
	}
	return nil
}

// A cancelled context ends a build that would go on forever at its next step.
func TestBuildStopsWhenCancelled(t *testing.T) {
	saved := maxVisits
	t.Cleanup(func() { maxVisits = saved })
	maxVisits = 1 << 30
	ctx := &endsAfter{Context: t.Context(), left: 2000}
	if err := buildSeed(t, ctx, 1633); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want canceled", err)
	}
	if ctx.asked != ctx.left+1 {
		t.Errorf("the build went on: the context was asked %d times after it ended", ctx.asked-ctx.left-1)
	}
}
