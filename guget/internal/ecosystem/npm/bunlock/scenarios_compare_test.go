package bunlock

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// recorded is one bun release's pair of lockfiles for a scenario.
type recorded struct {
	tag     string
	release string
	// from is the release that wrote lock0 when another writes lock1.
	from                string
	lock0, lock1, error string
}

// recordings reads what each bun release wrote for sc: testdata/<name>
// and the files a release that wrote differently left beside it.
func recordings(t *testing.T, sc scenario) []recorded {
	t.Helper()
	dir := filepath.Join("testdata", sc.name)
	read := func(name string) string {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return ""
		}
		return string(data)
	}
	base := recorded{tag: "1.4.5", release: "1.4", lock0: read("lock0.txt"), lock1: read("lock1.txt"), error: read("error.txt")}
	if base.lock0 == "" {
		t.Skip("no recorded lockfile")
	}
	out := []recorded{base}
	for _, image := range bunImageTags {
		r := recorded{tag: image, release: image[:strings.LastIndex(image, ".")], lock0: read("lock0." + image + ".txt"), lock1: read("lock1." + image + ".txt"), error: read("error." + image + ".txt")}
		if r.lock0 == "" && r.lock1 == "" && r.error == "" {
			continue
		}
		if r.lock0 == "" {
			r.lock0 = base.lock0
		}
		if r.lock1 == "" && r.error == "" {
			r.lock1, r.error = base.lock1, base.error
		}
		out = append(out, r)
		cross := recorded{tag: "1.4.5 after " + image, release: "1.4", from: r.release, lock0: r.lock0, lock1: read("lock1.cross-" + image + ".txt"), error: read("error.cross-" + image + ".txt")}
		if cross.lock1 != "" || cross.error != "" {
			out = append(out, cross)
		}
	}
	return out
}

// bunImageTags are the releases besides bun 1.4.5 that recorded
// scenarios (oracle_integration_test.go's bunImages). bun 1.5.0 wrote
// every scenario as 1.4.5 did, so it has no files of its own.
var bunImageTags = []string{"1.3.14-alpine", "1.5.0-alpine"}

func members(sc scenario, after bool) map[string][]byte {
	out := map[string][]byte{}
	for dir, text := range sc.workspaces {
		out[dir] = []byte(text)
	}
	for dir, text := range sc.afterWorkspace {
		if after {
			out[dir] = []byte(text)
		}
	}
	return out
}

func (s scenario) picks() map[string]map[string]string {
	if s.add == nil {
		return nil
	}
	out := map[string]map[string]string{}
	for path, specs := range s.add {
		out[path] = map[string]string{}
		for _, spec := range specs {
			name, version, _ := strings.Cut(spec, "@")
			out[path][name] = version
		}
	}
	return out
}

func TestScenariosRoundTrip(t *testing.T) {
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			for _, rec := range recordings(t, sc) {
				reg := newFakeRegistry("http://registry.test/", sc.registry...)
				res, err := Build(context.Background(), reg, Input{Lock: []byte(rec.lock0), Root: []byte(sc.pkg), Members: members(sc, false), Release: rec.release})
				// A lockfile refused as it loads is refused unchanged too.
				if refused := sc.refusal(rec); errors.Is(err, ErrUnsupported) && refused != "" && strings.Contains(err.Error(), refused) {
					continue
				}
				if err != nil {
					t.Fatalf("%s: %v", rec.tag, err)
				}
				if res.Changed || string(res.Lockfile) != rec.lock0 {
					t.Errorf("%s: round trip differs:\n%s", rec.tag, lineDiff(rec.lock0, string(res.Lockfile)))
				}
			}
		})
	}
}

func TestScenariosMatchBun(t *testing.T) {
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			for _, rec := range recordings(t, sc) {
				after := sc.after
				if after == "" {
					after = sc.pkg
				}
				reg := newFakeRegistry("http://registry.test/", sc.registry...)
				reg.stage = 1
				pins := map[string]string{}
				for _, m := range sc.moves {
					pins[m[0]] = m[1]
				}
				res, err := Build(context.Background(), reg, Input{Lock: []byte(rec.lock0), Root: []byte(after), Members: members(sc, true), Pins: pins, Picks: sc.picks(), Release: rec.release})
				if rec.error != "" {
					if err == nil {
						t.Fatalf("%s: bun failed, the builder did not:\n%s", rec.tag, rec.error)
					}
					return
				}
				refused := sc.refusal(rec)
				if errors.Is(err, ErrUnsupported) && refused != "" {
					if !strings.Contains(err.Error(), refused) {
						t.Fatalf("%s: refused with %v, want %q", rec.tag, err, refused)
					}
					continue
				}
				if err != nil {
					t.Fatalf("%s: %v", rec.tag, err)
				}
				if refused != "" {
					if string(res.Lockfile) == rec.lock1 {
						t.Fatalf("%s: wrote bun's lockfile, want refusal %q", rec.tag, refused)
					}
					t.Fatalf("%s: wrote a lockfile, want refusal %q:\n%s", rec.tag, refused, lineDiff(rec.lock1, string(res.Lockfile)))
				}
				if string(res.Lockfile) != rec.lock1 {
					t.Errorf("%s: differs from bun:\n%s", rec.tag, lineDiff(rec.lock1, string(res.Lockfile)))
				}
			}
		})
	}
}

// TestScenariosWithoutRelease checks the choice of release: without
// packageManager, a version 1 lockfile is written only when every
// release recorded from it wrote the same, and is refused otherwise.
func TestScenariosWithoutRelease(t *testing.T) {
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			if sc.refused != "" {
				t.Skip("refused anyway")
			}
			recs := recordings(t, sc)
			for _, rec := range recs {
				if rec.error != "" {
					continue
				}
				// The lockfiles every release wrote from this one.
				var outs []string
				for _, o := range recs {
					if o.lock0 == rec.lock0 && o.error == "" {
						outs = append(outs, o.lock1)
					}
				}
				after := sc.after
				if after == "" {
					after = sc.pkg
				}
				reg := newFakeRegistry("http://registry.test/", sc.registry...)
				reg.stage = 1
				res, err := Build(context.Background(), reg, Input{Lock: []byte(rec.lock0), Root: []byte(after), Members: members(sc, true), Picks: sc.picks()})
				v2 := strings.Contains(rec.lock0, `"lockfileVersion": 2,`)
				same := !slices.ContainsFunc(outs, func(s string) bool { return s != outs[0] })
				switch {
				case v2 || same:
					if err != nil && errors.Is(err, ErrUnsupported) && refusedFrom(sc, recs, rec.lock0, err) {
						continue
					}
					if err != nil {
						t.Fatalf("%s: %v", rec.tag, err)
					}
					if string(res.Lockfile) != rec.lock1 {
						t.Errorf("%s: differs from bun:\n%s", rec.tag, lineDiff(rec.lock1, string(res.Lockfile)))
					}
				case err == nil:
					t.Errorf("%s: releases differ, the builder wrote a lockfile", rec.tag)
				}
			}
		})
	}
}

// refusedFrom reports whether err is the refusal the scenario expects of
// some release building from lock0.
func refusedFrom(sc scenario, recs []recorded, lock0 string, err error) bool {
	for _, o := range recs {
		if r := sc.refusal(o); o.lock0 == lock0 && r != "" && strings.Contains(err.Error(), r) {
			return true
		}
	}
	return false
}

// lineDiff is a short line diff of want and got.
func lineDiff(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	var b strings.Builder
	i, j := 0, 0
	shown := 0
	for (i < len(w) || j < len(g)) && shown < 40 {
		if i < len(w) && j < len(g) && w[i] == g[j] {
			i++
			j++
			continue
		}
		found := false
		for di := 0; di < 30 && !found; di++ {
			for dj := 0; dj < 30; dj++ {
				if i+di < len(w) && j+dj < len(g) && w[i+di] == g[j+dj] {
					for k := 0; k < di; k++ {
						b.WriteString("- " + w[i+k] + "\n")
						shown++
					}
					for k := 0; k < dj; k++ {
						b.WriteString("+ " + g[j+k] + "\n")
						shown++
					}
					i, j = i+di, j+dj
					found = true
					break
				}
			}
		}
		if !found {
			for ; i < len(w); i++ {
				b.WriteString("- " + w[i] + "\n")
			}
			for ; j < len(g); j++ {
				b.WriteString("+ " + g[j] + "\n")
			}
		}
	}
	return b.String()
}
