package maven

import (
	"context"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// fakeRunner records commands and answers them with answer.
type fakeRunner struct {
	cmds   []ecosystem.Command
	answer func(cmd ecosystem.Command) ([]byte, error)
}

func (f *fakeRunner) run(_ context.Context, cmd ecosystem.Command) ([]byte, error) {
	f.cmds = append(f.cmds, cmd)
	return f.answer(cmd)
}

// describeGraph renders nodes as "name@version" with a * for direct ones
// and their requirements, sorted.
func describeGraph(g ecosystem.Graph) []string {
	var out []string
	for _, n := range g.Nodes {
		line := n.Name + "@" + n.Version
		if n.Direct {
			line += "*"
		}
		var reqs []string
		for _, r := range n.Requires {
			reqs = append(reqs, g.Nodes[r.Node].Name+"@"+g.Nodes[r.Node].Version)
		}
		sort.Strings(reqs)
		if len(reqs) > 0 {
			line += " -> " + strings.Join(reqs, ", ")
		}
		out = append(out, line)
	}
	sort.Strings(out)
	return out
}

const gradleTree = `
------------------------------------------------------------
Project ':app'
------------------------------------------------------------

runtimeClasspath - Runtime classpath of source set 'main'.
+--- com.example:alpha:1.2
|    +--- com.example:beta:1.5
|    |    \--- com.example:delta:1.0 -> 1.1
|    \--- com.example:delta:1.1
+--- com.example:delta:{strictly 1.1} -> 1.1 (c)
+--- project :lib
|    \--- com.example:beta:1.5 (*)
+--- com.example:bom:1.0
|    \--- com.example:alpha:1.2 (c)
+--- com.example:managed -> 3.0
\--- com.example:missing:9.9 FAILED

(c) - A dependency constraint, not a dependency. The dependency affected by the constraint occurs elsewhere in the tree.
(*) - Indicates repeated occurrences of a transitive dependency subtree.
`

func TestGradleGraph(t *testing.T) {
	root := writeTree(t, map[string]string{
		"settings.gradle.kts":      `include("app", "lib", "android")`,
		"app/build.gradle.kts":     "plugins { java }\n",
		"lib/build.gradle.kts":     "plugins { java }\n",
		"android/build.gradle.kts": "plugins { id(\"com.android.application\") }\n",
		"lib/gradle.lockfile":      "# comment\ncom.example:beta:1.5=compileClasspath,runtimeClasspath\ncom.example:delta:1.0=runtimeClasspath\nempty=annotationProcessor\n",
	})
	runner := &fakeRunner{answer: func(ecosystem.Command) ([]byte, error) { return []byte(gradleTree), nil }}
	a := New(Options{MavenSettings: filepath.Join(t.TempDir(), "none.xml"), Run: runner.run})
	projects := loadTree(t, a, root)
	g, err := a.Graph(context.Background(), findProject(t, projects, "app"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		":lib@* -> com.example:beta@1.5",
		"com.example:alpha@1.2* -> com.example:beta@1.5, com.example:delta@1.1",
		"com.example:beta@1.5 -> com.example:delta@1.1",
		"com.example:bom@1.0*",
		"com.example:delta@1.1",
		"com.example:managed@3.0*",
		"com.example:missing@9.9*",
	}
	if got := describeGraph(g); !slices.Equal(got, want) {
		t.Errorf("graph\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// Each edge keeps the version its dependent requested: beta asks for
	// delta 1.0, which Gradle raised to 1.1.
	var specs []string
	for _, n := range g.Nodes {
		for _, e := range n.Requires {
			specs = append(specs, n.Name+" -> "+g.Nodes[e.Node].Name+" "+e.Spec)
		}
	}
	slices.Sort(specs)
	wantSpecs := []string{
		":lib -> com.example:beta 1.5",
		"com.example:alpha -> com.example:beta 1.5",
		"com.example:alpha -> com.example:delta 1.1",
		"com.example:beta -> com.example:delta 1.0",
	}
	if !slices.Equal(specs, wantSpecs) {
		t.Errorf("edge specs\n%s\nwant\n%s", strings.Join(specs, "\n"), strings.Join(wantSpecs, "\n"))
	}
	cmd := runner.cmds[0]
	if cmd.Dir != root || !slices.Equal(cmd.Argv[1:], []string{"-q", "--console=plain", ":app:dependencies", "--configuration", "runtimeClasspath"}) {
		t.Errorf("command %v in %s", cmd.Argv, cmd.Dir)
	}
	if g.From != "gradle dependencies --configuration runtimeClasspath" {
		t.Errorf("From = %q", g.From)
	}

	if _, err := a.Graph(context.Background(), findProject(t, projects, "android")); err != nil {
		t.Fatal(err)
	}
	if got := runner.cmds[1].Argv; got[len(got)-1] != "releaseRuntimeClasspath" {
		t.Errorf("Android configuration: %v", got)
	}

	lib := findProject(t, projects, "lib")
	lg, err := a.Graph(context.Background(), lib)
	if err != nil {
		t.Fatal(err)
	}
	if got := describeGraph(lg); !slices.Equal(got, []string{"com.example:beta@1.5", "com.example:delta@1.0"}) || lg.From != "gradle.lockfile" {
		t.Errorf("lockfile graph %v from %s", got, lg.From)
	}
	if len(runner.cmds) != 2 {
		t.Errorf("reading the lockfile ran %v", runner.cmds[2:])
	}
}

func TestOutputTail(t *testing.T) {
	maven := []byte("[INFO] Scanning\n[ERROR] Failed to execute goal\n[ERROR] -> [Help 1]\n")
	if got := outputTail(nil, maven); got != "\n[ERROR] Failed to execute goal\n[ERROR] -> [Help 1]" {
		t.Errorf("Maven tail = %q", got)
	}
	gradle := []byte("FAILURE: Build failed with an exception.\n\n* What went wrong:\nTask 'x' not found\n")
	if got := outputTail(gradle); !strings.Contains(got, "* What went wrong") {
		t.Errorf("Gradle tail = %q", got)
	}
	if got := outputTail(nil, nil); got != "" {
		t.Errorf("empty tail = %q", got)
	}
}
