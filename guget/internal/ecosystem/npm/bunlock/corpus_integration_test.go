//go:build integration

package bunlock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// TestCorpusRehoist hoists each real project's bun.lock again with no
// edit and compares the bytes: what bun wrote is what the builder must
// write. GUGET_BUN_CORPUS names a folder of projects, each a bun.lock,
// its package.json, and its workspaces' package.json at their paths.
// It reads no registry: an unchanged lockfile needs no document.
func TestCorpusRehoist(t *testing.T) {
	root := os.Getenv("GUGET_BUN_CORPUS")
	if root == "" {
		t.Skip("set GUGET_BUN_CORPUS to a folder of projects")
	}
	dirs, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	whys := map[string]int{}
	var lines []string
	for _, d := range dirs {
		dir := filepath.Join(root, d.Name())
		lock, err := os.ReadFile(filepath.Join(dir, "bun.lock"))
		if err != nil {
			continue
		}
		pkg, err := os.ReadFile(filepath.Join(dir, "package.json"))
		if err != nil {
			continue
		}
		in := Input{Lock: lock, Root: pkg, Members: map[string][]byte{}, rehoist: true}
		if paths, err := Members(lock); err == nil {
			for _, p := range paths {
				if data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p), "package.json")); err == nil {
					in.Members[p] = data
				}
			}
		}
		// The release that wrote it is unknown: try each.
		var class, why string
		per := map[string]string{}
		for _, rel := range []string{"1.4", "1.3"} {
			in.Release = rel
			c, w := rehoistOnce(in, lock)
			if out := os.Getenv("GUGET_BUN_CORPUS_DIFF"); c == "mismatch" && out != "" {
				res, _ := Build(context.Background(), noRegistry{}, in)
				os.WriteFile(filepath.Join(out, d.Name()+"."+rel), res.Lockfile, 0o644)
			}
			counts[rel+" "+c]++
			per[rel] = c
			if class == "" || rank[c] < rank[class] {
				class, why = c, w
			}
		}
		counts["best "+class]++
		if why != "" {
			whys[class+": "+why]++
		}
		lines = append(lines, fmt.Sprintf("%s\t%s\t%s\t%s\t%s", d.Name(), class, why, per["1.4"], per["1.3"]))
	}
	if out := os.Getenv("GUGET_BUN_CORPUS_OUT"); out != "" {
		os.WriteFile(out, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
	}
	t.Logf("%v", counts)
	type kv struct {
		k string
		n int
	}
	var list []kv
	for k, n := range whys {
		list = append(list, kv{k, n})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].n > list[j].n || list[i].n == list[j].n && list[i].k < list[j].k })
	for i, e := range list {
		if i == 40 {
			break
		}
		t.Logf("%4d %s", e.n, e.k)
	}
}

// bucket drops the package names from a refusal, so like ones count
// together.
func bucket(why string) string {
	var out []string
	for _, w := range strings.Fields(why) {
		switch {
		case strings.Contains(w, "@") && len(w) > 1, strings.HasPrefix(w, "\""):
			w = "X"
		}
		out = append(out, w)
	}
	return strings.Join(out, " ")
}

var rank = map[string]int{"identical": 0, "mismatch": 1, "out of sync": 2, "refused": 3, "error": 4}

func rehoistOnce(in Input, lock []byte) (class, why string) {
	// A lockfile behind its package.json changes without the hoister.
	in.rehoist = false
	if res, err := Build(context.Background(), noRegistry{}, in); err == nil && res.Changed {
		return "out of sync", ""
	}
	in.rehoist = true
	res, err := Build(context.Background(), noRegistry{}, in)
	switch {
	case errors.Is(err, ErrUnsupported):
		return "refused", bucket(strings.TrimPrefix(err.Error(), ErrUnsupported.Error()+": "))
	case err != nil && strings.Contains(err.Error(), "no registry"):
		return "out of sync", ""
	case err != nil:
		return "error", bucket(err.Error())
	case string(res.Lockfile) == string(withConfigVersion(lock)):
		return "identical", ""
	}
	return "mismatch", ""
}

// withConfigVersion is lock as bun 1.3 and later write a bun 1.2 lockfile:
// with "configVersion": 0.
func withConfigVersion(lock []byte) []byte {
	s := string(lock)
	if strings.Contains(s, "\n  \"configVersion\": ") {
		return lock
	}
	i := strings.Index(s, "\n  \"workspaces\": ")
	if i < 0 {
		return lock
	}
	return []byte(s[:i] + "\n  \"configVersion\": 0," + s[i:])
}

type noRegistry struct{}

func (noRegistry) Packument(_ context.Context, name string) (*Packument, error) {
	return nil, fmt.Errorf("no registry for %s", name)
}
