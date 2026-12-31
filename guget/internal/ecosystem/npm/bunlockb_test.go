package npm

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// testdata/bunlockb is a workspace bun 1.4.5 locked in its binary format
// (format version 3): a root with an npm alias, a scoped package, a
// prerelease range, workspace, file: and github: dependencies, an optional
// and a dev dependency, and workspace packages with an optional peer.
// bun-print.txt is what `bun bun.lockb` printed for it.

func copyBunLockbFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join("testdata", "bunlockb")
	err := filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() == "bun-print.txt" {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		os.MkdirAll(filepath.Join(dir, filepath.Dir(rel)), 0o755)
		return os.WriteFile(filepath.Join(dir, rel), data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func bunPrint(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "bunlockb", "bun-print.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// compareYarnEntries reports where got differs from what yarn 1 text
// would give.
func compareYarnEntries(t *testing.T, got, want map[string]*yarnEntry) {
	t.Helper()
	keys := map[string]bool{}
	for k := range got {
		keys[k] = true
	}
	for k := range want {
		keys[k] = true
	}
	sorted := make([]string, 0, len(keys))
	for k := range keys {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)
	bad := 0
	for _, k := range sorted {
		g, w := got[k], want[k]
		if g == nil || w == nil || g.name != w.name || g.version != w.version || !reflect.DeepEqual(g.deps, w.deps) {
			if bad++; bad <= 10 {
				t.Errorf("%s:\n got %+v\nwant %+v", k, g, w)
			}
		}
	}
	if bad > 0 {
		t.Errorf("%d of %d requests differ", bad, len(sorted))
	}
}

// testdata/bunlockb-two, also locked by bun 1.4.5, has a tarball URL, a
// git+https dependency, an npm alias beside the package it aliases, a peer,
// and an override.
func TestBunLockbMatchesWhatBunPrints(t *testing.T) {
	for _, dir := range []string{"bunlockb", "bunlockb-two"} {
		t.Run(dir, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("testdata", dir, "bun.lockb"))
			if err != nil {
				t.Fatal(err)
			}
			l, err := parseBunLockb(data)
			if err != nil {
				t.Fatal(err)
			}
			print, err := os.ReadFile(filepath.Join("testdata", dir, "bun-print.txt"))
			if err != nil {
				t.Fatal(err)
			}
			compareYarnEntries(t, l.yarnEntries(), parseYarnClassicEntries(print))
		})
	}
}

func TestBunLockbIsReadWithoutBun(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // no bun to ask
	dir := copyBunLockbFixture(t)
	a := New(Options{Home: t.TempDir(), Env: func(string) string { return "" }})
	projects, warnings := a.Load(dir, []string{
		filepath.Join(dir, "package.json"),
		filepath.Join(dir, "packages", "a", "package.json"),
		filepath.Join(dir, "packages", "b", "package.json"),
	})
	if len(warnings) > 0 {
		t.Fatal(warnings)
	}
	print := parseYarnLock(bunPrint(t))
	byName := map[string]ecosystem.Project{}
	for _, p := range projects {
		byName[p.Name] = p
		if p.Tool != "bun" {
			t.Errorf("%s: Tool = %q", p.Name, p.Tool)
		}
		for _, d := range p.Dependencies {
			if strings.HasPrefix(d.Spec, "workspace:") {
				continue // guget resolves a workspace package from its package.json
			}
			if want := print.resolved("", p.Name, d.Name, d.Spec); d.Resolved != want {
				t.Errorf("%s: %s %s resolved %q, bun printed %q", p.Name, d.Name, d.Spec, d.Resolved, want)
			}
		}
	}
	root := byName["fixture-root"]
	resolved := map[string]string{}
	for _, d := range root.Dependencies {
		resolved[d.Name] = d.Resolved
	}
	for name, want := range map[string]string{"is-number": "7.0.0", "my-lodash": "4.17.21", "@sindresorhus/is": "4.6.0", "debug": "github:debug-js/debug#6add244"} {
		if resolved[name] != want {
			t.Errorf("root %s resolved %q, want %q", name, resolved[name], want)
		}
	}

	for _, name := range []string{"fixture-root", "a", "b"} {
		p, ok := byName[name]
		if !ok {
			t.Fatalf("no project %s in %v", name, projects)
		}
		g, err := a.Graph(context.Background(), p)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if g.From != "bun.lockb" {
			t.Errorf("From = %q", g.From)
		}
		want, err := yarnClassicGraph(parseYarnClassicEntries(bunPrint(t)), filepath.Dir(p.Lockfile), flavorBun, readManifest)
		if err != nil {
			t.Fatal(err)
		}
		direct, err := want.roots(p)
		if err != nil {
			t.Fatal(err)
		}
		want.walk(direct)
		if got, want := graphEdges(g), graphEdges(want.graph); strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s graph:\n%s\nwant (from bun's print):\n%s", name, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		if name == "fixture-root" && len(g.Nodes) < 15 {
			t.Errorf("root graph has %d nodes", len(g.Nodes))
		}
	}
}

func TestBunLockbOfAnotherFormatVersionSaysSo(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "bunlockb", "bun.lockb"))
	if err != nil {
		t.Fatal(err)
	}
	for _, version := range []uint32{1, 4} {
		changed := append([]byte(nil), data...)
		binary.LittleEndian.PutUint32(changed[len(bunLockbHeader):], version)
		_, err := parseBunLockb(changed)
		if err == nil || !strings.Contains(err.Error(), "format version") || !strings.Contains(err.Error(), "--save-text-lockfile") {
			t.Errorf("version %d: err = %v", version, err)
		}
	}
	if _, err := parseBunLockb([]byte("# yarn lockfile v1\n")); err == nil {
		t.Error("a text file read as bun.lockb")
	}
}

// A damaged or cut-off bun.lockb is an error, never a crash.
func TestBunLockbDamagedIsAnError(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "bunlockb", "bun.lockb"))
	if err != nil {
		t.Fatal(err)
	}
	for n := 0; n < len(data); n += 7 {
		if l, err := parseBunLockb(data[:n]); err == nil {
			l.yarnEntries()
		}
	}
	for i := len(bunLockbHeader); i < len(data); i += 3 {
		changed := append([]byte(nil), data...)
		changed[i] ^= 0xff
		if l, err := parseBunLockb(changed); err == nil {
			l.yarnEntries()
		}
	}
}
