package cargo

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// estimateDiffers are the comparisons where guget knowingly shows
// something else than Cargo resolved, and why.
var estimateDiffers = map[string]string{
	"stale-other-member-keeps/outdated": "two's own requirements still fit Cargo.lock, so its graph is the lockfile's",
}

// TestEstimateMatchesCargo compares the graph guget resolves in memory
// with the one Cargo wrote, over the recorded lockfile scenarios: for the
// workspace without a Cargo.lock, and for the one edited since.
func TestEstimateMatchesCargo(t *testing.T) {
	unused := maps.Clone(estimateDiffers)
	for _, sc := range lockScenarios {
		dir := filepath.Join("testdata", "lockfiles", sc.name)
		lock0, err := os.ReadFile(filepath.Join(dir, "lock0"))
		if err != nil {
			t.Fatal(err)
		}
		lock1, err := os.ReadFile(filepath.Join(dir, "lock1"))
		check := func(name string, late bool, files map[string]string, lock, want []byte) {
			t.Run(sc.name+"/"+name, func(t *testing.T) {
				diff := compareEstimate(t, sc, late, files, lock, want)
				why := estimateDiffers[sc.name+"/"+name]
				switch {
				case diff != "" && why != "":
					delete(unused, sc.name+"/"+name)
					t.Skipf("known difference: %s:\n%s", why, diff)
				case diff != "":
					t.Error(diff)
				}
			})
		}
		check("no-lockfile", false, sc.files, nil, lock0)
		// An estimate does not know the version picked.
		if err == nil && len(sc.edits) > 0 && sc.precise == nil {
			files := maps.Clone(sc.files)
			maps.Copy(files, sc.edits)
			check("outdated", true, files, lock0, lock1)
		}
	}
	for name := range unused {
		t.Errorf("%s is listed as different, but is not", name)
	}
}

func compareEstimate(t *testing.T, sc lockScenario, late bool, files map[string]string, lock, want []byte) string {
	reg := serveLsRegistry(t, sc.crates, sc.alt)
	reg.late.Store(late)
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(reg.cargoConfig()), 0o644); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"CARGO_HOME": home}
	for _, kv := range append(slices.Clone(sc.env), sc.restoreEnv...) {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	graphs := func(lock []byte) map[string]ecosystem.Graph {
		a := New(Options{Home: home, Env: func(k string) string { return env[k] }})
		project := t.TempDir()
		writeLockTree(t, project, files)
		if lock != nil {
			placed := strings.ReplaceAll(string(lock), registryPlaceholder, reg.base)
			if err := os.WriteFile(filepath.Join(project, filepath.FromSlash(sc.lockDir), "Cargo.lock"), []byte(placed), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		out := map[string]ecosystem.Graph{}
		projects, _ := a.Load(project, manifestsUnder(t, project))
		for _, p := range projects {
			rel, _ := filepath.Rel(project, p.Manifest)
			in, err := filepath.Rel(filepath.Join(project, filepath.FromSlash(sc.lockDir)), p.Manifest)
			if err != nil || strings.HasPrefix(in, "..") {
				continue // resolved by a Cargo.lock of its own
			}
			if lock != nil && p.Lockfile == "" {
				continue
			}
			g, err := a.Graph(context.Background(), p)
			if err != nil {
				t.Fatalf("%s: %v", rel, err)
			}
			if g.Incomplete != "" || g.Outdated != "" {
				t.Errorf("%s: incomplete %q, outdated %q", rel, g.Incomplete, g.Outdated)
			}
			out[rel] = g
		}
		return out
	}
	expected, got := graphs(want), graphs(lock)
	var out []string
	for _, rel := range slices.Sorted(maps.Keys(expected)) {
		if expected[rel].Approximate {
			out = append(out, rel+": guget calls Cargo's own lockfile outdated")
		}
		if diff := graphDiff(expected[rel], got[rel]); diff != "" {
			out = append(out, rel+" (approximate "+map[bool]string{true: "yes", false: "no"}[got[rel].Approximate]+"):\n"+diff)
		}
	}
	return strings.Join(out, "\n")
}

func manifestsUnder(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Name() == "Cargo.toml" {
			out = append(out, p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// graphDiff is the packages and dependencies only one graph has.
func graphDiff(want, got ecosystem.Graph) string {
	lines := func(g ecosystem.Graph) map[string]bool {
		out := map[string]bool{}
		id := func(n ecosystem.GraphNode) string { return n.Name + " " + n.Version }
		for _, n := range g.Nodes {
			out[id(n)+map[bool]string{true: " (direct)"}[n.Direct]] = true
			for _, e := range n.Requires {
				out[id(n)+" > "+id(g.Nodes[e.Node])] = true
			}
		}
		return out
	}
	w, g := lines(want), lines(got)
	var diff []string
	for l := range w {
		if !g[l] {
			diff = append(diff, "- "+l)
		}
	}
	for l := range g {
		if !w[l] {
			diff = append(diff, "+ "+l)
		}
	}
	slices.SortFunc(diff, func(a, b string) int { return cmp.Compare(a[2:], b[2:]) })
	return strings.Join(diff, "\n")
}

// unreachable is a network that is down.
type unreachable struct{}

func (unreachable) Do(*http.Request) (*http.Response, error) {
	return nil, errors.New("dial tcp: no route to host")
}

// estimating is an adapter whose crates.io has crates.
func estimating(t *testing.T, crates ...lsCrate) *Adapter {
	reg := serveLsRegistry(t, crates, nil)
	return New(Options{Index: reg.base, Home: t.TempDir(), Env: func(string) string { return "" }})
}

// TestEstimateSettles covers what stops a write of Cargo.lock but not an
// estimate.
func TestEstimateSettles(t *testing.T) {
	const git = "git+https://git.test/tool?branch=main#0123456789abcdef0123456789abcdef01234567"
	crates := []lsCrate{
		crate("log 0.4.1"), crate("log 0.4.2"),
		crate("serde 1.0.1"), crate("serde 1.0.2", "log ^0.4"),
		crate("tokio 1.0.0", "log ^0.4 opt"),
		crate("old 1.0.0", "log =0.4.1"),
	}
	tests := map[string]struct {
		manifest, lock string
		files          map[string]string
		want           []string
		incomplete     string
	}{
		"git dependency kept from the lockfile": {
			manifest: "tool = { git = \"https://git.test/tool\", branch = \"main\" }\nserde = \"1\"\n",
			lock: "version = 4\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\n \"tool\",\n]\n\n" +
				"[[package]]\nname = \"tool\"\nversion = \"2.0.0\"\nsource = \"" + git + "\"\ndependencies = [\n \"log\",\n \"tokio\",\n]\n\n" +
				"[[package]]\nname = \"tokio\"\nversion = \"1.0.0\"\nsource = \"" + cratesIOSource + "\"\ndependencies = [\n \"log\",\n]\n\n" +
				"[[package]]\nname = \"log\"\nversion = \"0.4.1\"\nsource = \"" + cratesIOSource + "\"\n",
			want: []string{"log@0.4.1", "serde@1.0.2* log@0.4.1", "tokio@1.0.0 log@0.4.1", "tool@2.0.0* log@0.4.1 tokio@1.0.0"},
		},
		"git dependency without a lockfile": {
			manifest:   "tool = { git = \"https://git.test/tool\" }\nserde = \"1\"\n",
			want:       []string{"log@0.4.2", "serde@1.0.2* log@0.4.2", "tool@*"},
			incomplete: "tool: git dependency not read",
		},
		"patched with a folder": {
			manifest: "serde = \"1\"\n\n[patch.crates-io]\nlog = { path = \"log\" }\n",
			files:    map[string]string{"log/Cargo.toml": pkgToml("log", "0.4.9", "")},
			want:     []string{"log@0.4.9", "serde@1.0.2* log@0.4.9"},
		},
		"conflicting versions": {
			manifest: "log = \"0.4\"\nold = \"1\"\n",
			want:     []string{"log@0.4.1*", "old@1.0.0* log@0.4.1"},
		},
		"no version fits": {
			manifest:   "log = \"9\"\nserde = \"1\"\n",
			want:       []string{"log@*", "log@0.4.2", "serde@1.0.2* log@0.4.2"},
			incomplete: "log: no version fits app's requirement 9",
		},
		"crate that is not there": {
			manifest:   "gone = \"1\"\nlog = \"0.4\"\n",
			want:       []string{"gone@*", "log@0.4.2*"},
			incomplete: "gone",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "\n[dependencies]\n"+tc.manifest)}
			maps.Copy(files, tc.files)
			if tc.lock != "" {
				files["Cargo.lock"] = tc.lock
			}
			a := estimating(t, crates...)
			root, projects := loadTree(t, a, files)
			g, err := a.Graph(context.Background(), projectFor(t, projects, filepath.Join(root, "Cargo.toml")))
			if err != nil {
				t.Fatal(err)
			}
			if got := describe(g); !slices.Equal(got, tc.want) {
				t.Errorf("got  %q\nwant %q", got, tc.want)
			}
			if !g.Approximate || !strings.Contains(g.Incomplete, tc.incomplete) || (tc.incomplete == "") != (g.Incomplete == "") {
				t.Errorf("approximate %v, incomplete %q", g.Approximate, g.Incomplete)
			}
		})
	}
}

// TestGraphOffline: what the lockfile has still stands without a network,
// and what it lacks is named.
func TestGraphOffline(t *testing.T) {
	lock := "version = 4\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\n \"log\",\n \"serde\",\n]\n\n" +
		"[[package]]\nname = \"log\"\nversion = \"0.4.1\"\nsource = \"" + cratesIOSource + "\"\n\n" +
		"[[package]]\nname = \"serde\"\nversion = \"1.0.1\"\nsource = \"" + cratesIOSource + "\"\ndependencies = [\n \"log\",\n]\n"
	tests := map[string]struct {
		deps, lock           string
		want                 []string
		outdated, incomplete string
		fails                bool
	}{
		"current":     {deps: "log = \"0.4\"\nserde = \"1\"\n", lock: lock, want: []string{"log@0.4.1*", "serde@1.0.1* log@0.4.1"}},
		"removed":     {deps: "serde = \"1\"\n", lock: lock, want: []string{"log@0.4.1", "serde@1.0.1* log@0.4.1"}},
		"added":       {deps: "anyhow = \"1\"\nlog = \"0.4\"\nserde = \"1\"\n", lock: lock, want: []string{"anyhow@*", "log@0.4.1*", "serde@1.0.1* log@0.4.1"}, incomplete: "anyhow: "},
		"all moved":   {deps: "log = \"0.5\"\nserde = \"2\"\n", lock: lock, want: []string{"log@0.4.1*", "serde@1.0.1* log@0.4.1"}, outdated: "Cargo.lock is out of date: it has log 0.4.1, not 0.5; guget cannot resolve it: "},
		"no lockfile": {deps: "log = \"0.4\"\n", fails: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			a := New(Options{HTTP: unreachable{}, Index: "https://index.test/", Home: t.TempDir(), Env: func(string) string { return "" }})
			files := map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "\n[dependencies]\n"+tc.deps)}
			if tc.lock != "" {
				files["Cargo.lock"] = tc.lock
			}
			_, projects := loadTree(t, a, files)
			g, err := a.Graph(context.Background(), projects[0])
			if tc.fails {
				if err == nil {
					t.Fatalf("got %q", describe(g))
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := describe(g); !slices.Equal(got, tc.want) {
				t.Errorf("got  %q\nwant %q", got, tc.want)
			}
			if !strings.HasPrefix(g.Outdated, tc.outdated) || (tc.outdated == "") != (g.Outdated == "") {
				t.Errorf("outdated %q", g.Outdated)
			}
			if !strings.HasPrefix(g.Incomplete, tc.incomplete) || (tc.incomplete == "") != (g.Incomplete == "") {
				t.Errorf("incomplete %q", g.Incomplete)
			}
		})
	}
}
