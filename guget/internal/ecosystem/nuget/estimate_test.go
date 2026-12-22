package nuget

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/lockgraph"
)

// loadedProject loads the project files of the workspace at dir and returns
// the one at rel.
func loadedProject(t *testing.T, a *Adapter, dir, rel string) ecosystem.Project {
	t.Helper()
	var files []string
	filepath.WalkDir(dir, func(path string, _ os.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(path, "proj") {
			files = append(files, path)
		}
		return nil
	})
	loaded, _ := a.Load(dir, files)
	for _, p := range loaded {
		if p.Manifest == filepath.Join(dir, filepath.FromSlash(rel)) {
			return p
		}
	}
	t.Fatalf("%s is not loaded", rel)
	return ecosystem.Project{}
}

// graphLines are g's packages and what they require in one framework.
func graphLines(g ecosystem.Graph) []string {
	out := []string{}
	for _, n := range g.Nodes {
		name := strings.ToLower(n.Name) + " " + strings.ToLower(n.Version)
		if n.Local {
			name = strings.ToLower(n.Name)
		}
		if n.Direct && !n.Local {
			name += " direct"
		}
		out = append(out, name)
		for _, e := range n.Requires {
			out = append(out, name+" > "+strings.ToLower(g.Nodes[e.Node].Name))
		}
	}
	slices.Sort(out)
	return out
}

func lockLines(t *lockgraph.Target) []string {
	out := []string{}
	for _, e := range t.Entries {
		name := strings.ToLower(e.ID) + " " + strings.ToLower(e.Resolved)
		switch e.Type {
		case lockgraph.TypeProject:
			name = strings.ToLower(e.ID)
		case lockgraph.TypeDirect:
			name += " direct"
		}
		out = append(out, name)
		for _, d := range e.Dependencies {
			if t.Entry(d.ID) != nil {
				out = append(out, name+" > "+strings.ToLower(d.ID))
			}
		}
	}
	slices.Sort(out)
	return out
}

// keptStale are the scenarios whose lock file restore keeps although it no
// longer matches the project's graph.
var keptStale = []string{"pruning-project-remove", "pruning-stale-kept", "remove-project-reference"}

// The estimate of a project that is not restored is the graph dotnet
// restore resolved for each lock file scenario.
func TestEstimateGraphIsRestores(t *testing.T) {
	compared := 0
	for _, sc := range lockScenarios {
		t.Run(sc.name, func(t *testing.T) {
			if sc.fails || len(sc.left) > 0 {
				t.Skip("left to the tool")
			}
			if slices.Contains(keptStale, sc.name) {
				t.Skip("the scenario's own lockfile is not the tool's")
			}
			isolate(t)
			feed := serveFeed(t, sc.packages)
			feed.publish(sc.published)
			dir := t.TempDir()
			writeWorkspace(t, dir, sc, feed, true)
			for _, lockfile := range sc.lockFiles() {
				data, err := os.ReadFile(recorded(sc, lockfile, 1))
				if err != nil {
					t.Fatal(err)
				}
				lock, err := lockgraph.Parse(data)
				if err != nil {
					t.Fatal(err)
				}
				// The lock file records what floating versions took.
				if err := os.WriteFile(filepath.Join(dir, lockfile), data, 0o644); err != nil {
					t.Fatal(err)
				}
				if sc.assets {
					// What restore recorded it prunes.
					data, err := os.ReadFile(recordedAssets(sc, lockfile))
					if err != nil {
						t.Fatal(err)
					}
					obj := filepath.Join(dir, filepath.Dir(lockfile), "obj")
					if err := os.MkdirAll(obj, 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(obj, "project.assets.json"), data, 0o644); err != nil {
						t.Fatal(err)
					}
				}
				rel := ""
				for name := range sc.files {
					if strings.HasSuffix(name, "proj") && filepath.Dir(name) == filepath.Dir(lockfile) {
						rel = name
					}
				}
				a := New(Options{})
				project := loadedProject(t, a, dir, rel)
				g, err := a.estimateGraph(context.Background(), project)
				if err != nil {
					t.Errorf("%s: %v", rel, err)
					continue
				}
				if !g.Approximate {
					t.Errorf("%s: an estimate must be marked approximate", rel)
				}
				for _, target := range lock.Targets {
					in := g
					for _, f := range g.Frameworks() {
						if framework.SameFramework(framework.ParseTargetFramework(target.Name), framework.ParseTargetFramework(f).Restored()) {
							in = g.ForFramework(f)
						}
					}
					got, want := graphLines(in), lockLines(&target)
					if !slices.Equal(got, want) {
						t.Errorf("%s %s:\n%s\nrestore:\n%s", rel, target.Name, strings.Join(got, "\n"), strings.Join(want, "\n"))
					}
					compared++
				}
			}
		})
	}
	if compared == 0 {
		t.Fatal("no graph compared")
	}
}

// What a lock file write leaves to restore still gives a graph to look at:
// a downgrade, a runtime identifier, a reference under a condition guget
// cannot evaluate. A restore that is out of date is not read.
func TestEstimateGraphOfWhatRestoreMayDoDifferently(t *testing.T) {
	packages := []fakePackage{
		pkg("Top", "1.0.0", group("netstandard2.0", dep("Leaf", "2.0.0"))),
		pkg("Leaf", "1.0.0"), pkg("Leaf", "2.0.0"),
		pkg("Maybe", "1.0.0"),
	}
	isolate(t)
	feed := serveFeed(t, packages)
	dir := t.TempDir()
	writeWorkspace(t, dir, lockScenario{files: map[string]string{
		"app/app.csproj": projectWith("net8.0", "    <RuntimeIdentifier>linux-x64</RuntimeIdentifier>\n",
			ref("Top", "1.0.0"), ref("Leaf", "1.0.0"),
			`<PackageReference Include="Maybe" Version="1.0.0" Condition="$([System.DateTime]::Now.Ticks) != 1" />`,
			pref("../lib/lib.csproj")),
		"lib/lib.csproj": projectWith("net8.0", "    <PackageId>Acme.Lib</PackageId>\n", ref("Leaf", "2.0.0")),
		"app/obj/project.assets.json": `{"version":3,"targets":{"net8.0":{"Top/0.9.0":{"type":"package"}}},
			"project":{"frameworks":{"net8.0":{"targetAlias":"net8.0","dependencies":{"Top":{"version":"[0.9.0, )"}}}}}}`,
	}}, feed, false)
	a := New(Options{})
	project := loadedProject(t, a, dir, "app/app.csproj")
	var notRestored *NotRestoredError
	if _, err := a.RestoredGraph(context.Background(), project); !errors.As(err, &notRestored) {
		t.Fatalf("RestoredGraph: %v, want NotRestoredError", err)
	}
	g, err := a.Graph(context.Background(), project)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"acme.lib", "acme.lib > leaf",
		"leaf 1.0.0 direct",
		"maybe 1.0.0 direct",
		"top 1.0.0 direct", "top 1.0.0 direct > leaf",
	}
	if got := graphLines(g); !slices.Equal(got, want) {
		t.Errorf("graph:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, n := range g.Nodes {
		if n.Local && n.Manifest != filepath.Join(dir, "lib", "lib.csproj") {
			t.Errorf("%s is %q, want lib.csproj's path", n.Name, n.Manifest)
		}
	}
}

// Without the packages the estimate fails, and the error says why the
// restore is not read and why there is no estimate.
func TestEstimateGraphFailureKeepsTheRestoreProblem(t *testing.T) {
	isolate(t)
	feed := serveFeed(t, nil)
	dir := t.TempDir()
	writeWorkspace(t, dir, lockScenario{files: map[string]string{"app/app.csproj": project("net8.0", ref("Gone", "1.0.0"))}}, feed, false)
	a := New(Options{})
	_, err := a.Graph(context.Background(), loadedProject(t, a, dir, "app/app.csproj"))
	var notRestored *NotRestoredError
	if !errors.As(err, &notRestored) {
		t.Fatalf("%v, want NotRestoredError", err)
	}
	if text := fmt.Sprint(err); !strings.Contains(text, "obj/project.assets.json does not exist") || !strings.Contains(text, "no source has Gone") {
		t.Errorf("error %q", text)
	}
}

// A package whose lookup fails stands without a version or dependencies,
// and the graph says so.
func TestEstimateGraphKeepsWhatResolves(t *testing.T) {
	isolate(t)
	feed := serveFeed(t, []fakePackage{pkg("Top", "1.0.0", group("netstandard2.0", dep("Leaf", "1.0.0"))), pkg("Leaf", "1.0.0")})
	dir := t.TempDir()
	writeWorkspace(t, dir, lockScenario{files: map[string]string{"app/app.csproj": project("net8.0", ref("Top", "1.0.0"), ref("Gone", "1.0.0"))}}, feed, false)
	a := New(Options{})
	g, err := a.Graph(context.Background(), loadedProject(t, a, dir, "app/app.csproj"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"gone  direct", "leaf 1.0.0", "top 1.0.0 direct", "top 1.0.0 direct > leaf"}
	if got := graphLines(g); !slices.Equal(got, want) {
		t.Errorf("graph %q, want %q", got, want)
	}
	if !g.Approximate || !strings.HasPrefix(g.Incomplete, "Gone: no source has Gone") {
		t.Errorf("incomplete %q", g.Incomplete)
	}
}

// Where the SDK a project asks for is not installed, an estimate prunes by
// the closest data an installed SDK has, read as the project's framework.
func TestNearestPrune(t *testing.T) {
	root := t.TempDir()
	was := dotnetRoot
	dotnetRoot = func() (string, error) { return root, nil }
	t.Cleanup(func() { dotnetRoot = was })
	for path, data := range map[string]string{
		"packs/Microsoft.NETCore.App.Ref/11.0.1/data/PackageOverrides.txt":                 "System.Text.Json|11.0.1\nSystem.Memory|4.5.5\n",
		"sdk/11.0.101/PrunePackageData/10.0/Microsoft.NETCore.App/PackageOverrides.txt":    "System.Text.Json|10.0.1\n",
		"sdk/11.0.101/PrunePackageData/10.0/Microsoft.AspNetCore.App/PackageOverrides.txt": "Microsoft.Extensions.Http|10.0.1\n",
	} {
		file := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, want := range map[string]string{
		"net11.0": "microsoft.extensions.http 11.0.32767, system.memory 4.5.32767, system.text.json 11.0.32767",
		"net10.0": "microsoft.extensions.http 10.0.32767, system.text.json 10.0.32767",
		"net8.0":  "microsoft.extensions.http 8.0.32767, system.text.json 8.0.32767",
	} {
		tf := framework.ParseTargetFramework(name)
		var got []string
		for id, v := range nearestPrune(tf, []string{"Microsoft.NETCore.App", "Microsoft.AspNetCore.App"}) {
			got = append(got, id+" "+v.Normalized())
		}
		slices.Sort(got)
		if strings.Join(got, ", ") != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}

// A package that depends on a package named like a project of the graph
// gets the project.
func TestEstimateGraphTakesAProjectForAPackageOfItsName(t *testing.T) {
	isolate(t)
	feed := serveFeed(t, []fakePackage{pkg("Top", "1.0.0", group("netstandard2.0", dep("lib", "1.0.0"))), pkg("Leaf", "1.0.0")})
	dir := t.TempDir()
	writeWorkspace(t, dir, lockScenario{files: map[string]string{
		"app/app.csproj": project("net8.0", ref("Top", "1.0.0"), pref("../lib/lib.csproj")),
		"lib/lib.csproj": project("net8.0", ref("Leaf", "1.0.0")),
	}}, feed, false)
	a := New(Options{})
	g, err := a.Graph(context.Background(), loadedProject(t, a, dir, "app/app.csproj"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"leaf 1.0.0", "lib", "lib > leaf", "top 1.0.0 direct", "top 1.0.0 direct > lib"}
	if got := graphLines(g); !slices.Equal(got, want) || g.Incomplete != "" {
		t.Errorf("graph %q, want %q; incomplete %q", got, want, g.Incomplete)
	}
}
