package pypi

import (
	"context"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// estimateDiffers are the comparisons where guget knowingly shows
// something else than the tool resolved, and why, by path.Match pattern.
var estimateDiffers = map[string]string{
	"poetry-*/a-wheel-for-a-version-locked-from-its-sdist/outdated": "the index's files of a locked version changed, which only an install reads",
	"poetry-1.1.15/add-a-leaf-dependency/outdated":                  "Poetry 1.1 takes yanked versions",
	"pip-tools/*first-asker/*":                                      "pip-compile names a package that asked first, though its version lost",
	"pip-tools/*asked-for-another-first/outdated":                   "pip-compile names a package that asked first, though its version lost",
	"pip-tools/*brings-in-others/outdated":                          "guget's graph does not weigh which Pythons a version's wheels are for",
	"pip-tools/*brought-in-others/no-lockfile":                      "guget's graph does not weigh which Pythons a version's wheels are for",
	"*/*add-with-a-marker/outdated":                                 "a lockfile is not called outdated for a requirement under a marker",
	"p*/add-for-one-platform/outdated":                              "a lockfile is not called outdated for a requirement under a marker",
	"poetry/add-what-conflicts-on-another-platform/outdated":        "a lockfile is not called outdated for a requirement under a marker",
	"poetry/move-from-a-package-locked-twice/outdated":              "guget's graph keeps both locked versions, and Poetry settles on one",
	"uv/add-the-first-package/outdated":                             "a uv.lock that records no requirements is not called outdated",
	"uv/add-what-splits-more-than-once/outdated":                    "guget's graph also shows what a package takes on newer Pythons",
	"uv/add-what-only-fits-as-a-pre-release/outdated":               "guget's graph does not go back to a pre-release",
	"pip-tools/pip-compile-marker-that-stops-to-hold/outdated":      "a compiled file is not called outdated for a requirement under a marker",
	"pip-tools/pyproject-with-a-marker-in-an-extra/*":               "pip-compile lists an extra's requirement whatever its marker says",
	"p[di]*/*stale-entry-with-a-newer-pre-release/outdated":         "guget's graph takes a pre-release when any range names one, as in <2.0a0, and PDM and pip-compile only for the range they meet first",
}

// TestEstimateMatchesTheTools compares the graph guget resolves in memory
// with the one uv, Poetry, PDM and pip-compile wrote, over the recorded
// lockfile scenarios: for the project without a lockfile, and for the one
// edited since. The tool's own lockfile must not be called outdated, and
// resolved again must stay as it is.
func TestEstimateMatchesTheTools(t *testing.T) {
	type set struct {
		tool, lock string
		scenarios  []lockScenario
	}
	sets := []set{{"uv", "uv.lock", uvScenarios()}, {"poetry", "poetry.lock", poetryScenarios()}, {"pdm", "pdm.lock", pdmScenarios()},
		{"pip-tools", "", append(pipScenarios(), pyprojectScenarios()...)}}
	for _, v := range poetry1Versions {
		sets = append(sets, set{"poetry-" + v.poetry, "poetry.lock", poetry1Scenarios(v.poetry)})
	}
	var groups []lockScenario
	for _, sc := range pdmGroupScenarios() {
		groups = append(groups, sc.lockScenario)
	}
	sets = append(sets, set{"pdm", "pdm.lock", groups})
	unused := maps.Clone(estimateDiffers)
	for _, set := range sets {
		for _, sc := range set.scenarios {
			lock0, err := os.ReadFile(filepath.Join(lockGolden(set.tool, sc.name), "lock0"))
			if err != nil {
				continue
			}
			lock1, _ := os.ReadFile(filepath.Join(lockGolden(set.tool, sc.name), "lock1"))
			lockName := set.lock
			if lockName == "" {
				if lockName = sc.output; lockName == "" {
					lockName = "requirements.txt"
				}
			}
			check := func(name string, stage int, manifest string, lock, want []byte) {
				name = set.tool + "/" + strings.ReplaceAll(sc.name, " ", "-") + "/" + name
				t.Run(name, func(t *testing.T) {
					diff := compareEstimate(t, set.tool, lockName, sc, stage, manifest, lock, want)
					for pattern, why := range estimateDiffers {
						if ok, err := path.Match(pattern, name); err == nil && ok && diff != "" {
							delete(unused, pattern)
							t.Skipf("known difference: %s:\n%s", why, diff)
						}
					}
					if diff != "" {
						t.Error(diff)
					}
				})
			}
			var none []byte
			if set.tool == "pip-tools" {
				// The header says for which Python, and with which extras.
				none = lock0[:max(0, strings.Index(string(lock0), "\n\n")+1)]
				if len(none) == 0 {
					none = lock0[:strings.LastIndex(string(lock0), "#\n")+2]
				}
			}
			partial := strings.HasPrefix(sc.name, "prod lock") || strings.HasPrefix(sc.name, "one dev group") || strings.HasPrefix(sc.name, "locked group") || strings.HasPrefix(sc.name, "extras not locked")
			if !partial {
				// A lock of some groups is not what the project resolves to.
				check("no-lockfile", 0, sc.manifest, none, lock0)
			}
			refresh := slices.ContainsFunc(sc.moves, func(m ecosystem.LockMove) bool { return m.Refresh })
			if len(lock1) > 0 && sc.after != "" && !refresh && len(pickedArgs(sc)) == 0 { // an estimate does not know the version picked
				check("outdated", len(sc.stages)-1, sc.after, lock0, lock1)
			}
		}
	}
	for name := range unused {
		t.Errorf("%s is listed as different, but is not", name)
	}
}

func compareEstimate(t *testing.T, tool, lockName string, sc lockScenario, stage int, manifest string, lock, want []byte) string {
	x := &lockIndex{stages: sc.stages[stage : stage+1]}
	client := lockClient(t, x)
	index := fixedIndexURL + "simple/"
	if fromPyPI(manifest) {
		index = DefaultIndex
	}
	if tool == "uv" {
		index = indexPlaceholder + "simple/"
	}
	var out []string
	graph := func(lock []byte, again bool) (ecosystem.Graph, string) {
		dir := filepath.Join(t.TempDir(), "demo")
		input := sc.input
		if input == "" {
			input = "pyproject.toml"
		}
		manifestPath := filepath.Join(dir, input)
		putFile(t, manifestPath, manifest)
		if lock != nil {
			putFile(t, filepath.Join(dir, lockName), string(lock))
		}
		a := New(Options{HTTP: client, Index: index, Env: func(string) string { return "" },
			Home: filepath.Join(dir, "..", "home"), SystemConfigDir: filepath.Join(dir, "..", "etc"), GOOS: "linux"})
		projects, warnings := a.Load(dir, []string{manifestPath})
		if len(warnings) > 0 || len(projects) != 1 {
			t.Fatalf("load: %v %d", warnings, len(projects))
		}
		p := projects[0]
		if tool == "uv" {
			p.Tool = "uv"
		}
		outdated := p.LockOutdated
		if again {
			p.LockOutdated = "again"
		}
		g, err := a.Graph(context.Background(), p)
		if err != nil {
			t.Fatal(err)
		}
		if g.Outdated != "" {
			t.Errorf("outdated %q", g.Outdated)
		}
		if g.Incomplete != "" && !strings.Contains(g.Incomplete, "does not download whole distributions") {
			out = append(out, "incomplete: "+g.Incomplete)
		}
		return g, outdated
	}
	expected, outdated := graph(want, false)
	if outdated != "" {
		out = append(out, "guget calls the tool's own lockfile outdated: "+outdated)
	}
	again, _ := graph(want, true)
	if diff := graphDiff(expected, again); diff != "" {
		out = append(out, "resolved again:\n"+diff)
	}
	got, outdated := graph(lock, false)
	if diff := graphDiff(expected, got); diff != "" {
		out = append(out, outdated+"\n"+diff)
	}
	return strings.Join(out, "\n")
}

// graphDiff is the packages and dependencies only one graph has.
func graphDiff(want, got ecosystem.Graph) string {
	lines := func(g ecosystem.Graph) map[string]bool {
		out := map[string]bool{}
		id := func(n ecosystem.GraphNode) string { return normalize(n.Name) + " " + n.Version }
		for _, n := range g.Nodes {
			out[id(n)+map[bool]string{true: " (direct)"}[n.Direct]] = true
			for _, e := range n.Requires {
				out[id(n)+" > "+id(g.Nodes[e.Node])] = true
			}
		}
		return out
	}
	w, g := lines(want), lines(got)
	var out []string
	for _, l := range slices.Sorted(maps.Keys(w)) {
		if !g[l] {
			out = append(out, "- "+l)
		}
	}
	for _, l := range slices.Sorted(maps.Keys(g)) {
		if !w[l] {
			out = append(out, "+ "+l)
		}
	}
	return strings.Join(out, "\n")
}
