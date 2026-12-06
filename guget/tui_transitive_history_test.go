package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/history"
)

// fakeCountingDotnet puts a dotnet first on PATH that records each run's
// arguments, one line per run, in the returned file. dotnet msbuild prints
// an evaluation of a net8.0 project with no items; dotnet --version prints
// an SDK version; dotnet package list fails, as it does for a project that
// is not restored, with dotnet's JSON on standard output.
func fakeCountingDotnet(t *testing.T) (runs string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake dotnet is a shell script")
	}
	dir := t.TempDir()
	runs = filepath.Join(dir, "runs.log")
	script := `#!/bin/sh
echo "$*" >> "` + runs + `"
case "$1" in
--version) echo 10.0.100 ;;
msbuild) echo '{"Properties":{"TargetFramework":"net8.0","TargetFrameworks":""},"Items":{}}' ;;
package)
	printf '{\n  "version": 1,\n  "problems": [\n    {\n      "level": "error",\n      "text": "No assets file was found. Run restore before running this command."\n    }\n  ]\n}\n'
	exit 1 ;;
esac
`
	mustWriteFile(t, filepath.Join(dir, "dotnet"), script)
	if err := os.Chmod(filepath.Join(dir, "dotnet"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return runs
}

// countRuns is how many runs of the fake dotnet had args starting with
// prefix.
func countRuns(t *testing.T, runs, prefix string) int {
	t.Helper()
	data, err := os.ReadFile(runs)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	n := 0
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, prefix) {
			n++
		}
	}
	return n
}

// newTransitiveHistoryApp is a workspace of App.csproj, whose conditional
// import means only MSBuild evaluation can place an added reference, with
// Parent.Pkg bringing in two vulnerable packages. With restored set, its
// obj/project.assets.json is written.
func newTransitiveHistoryApp(t *testing.T, restored bool) (*goldenApp, *syncBuffer) {
	t.Helper()
	isolateNuGetUser(t)
	net8 := []string{"net8.0"}
	vulnerable := func(id string) goldenFeedPackage {
		return goldenFeedPackage{id: id, versions: []goldenFeedVersion{
			{version: "1.0.0", frameworks: net8, vulnerable: 3},
			{version: "1.1.0", frameworks: net8},
		}}
	}
	feed := newGoldenFeed(t, []goldenFeedPackage{
		{id: "Parent.Pkg", versions: []goldenFeedVersion{{version: "1.0.0", frameworks: net8, deps: map[string]string{"Vuln.One": "[1.0.0, )", "Vuln.Two": "[1.0.0, )"}}}},
		vulnerable("Vuln.One"), vulnerable("Vuln.Two"),
	}, false)
	root := filepath.Join(t.TempDir(), "ws")
	project := filepath.Join(root, "App", "App.csproj")
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+feed.indexURL()+`"/></packageSources></configuration>`)
	mustWriteFile(t, filepath.Join(root, "App", "Extra.props"), `<Project></Project>`)
	mustWriteFile(t, project, `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>`+
		`<Import Project="Extra.props" Condition="'$(UseExtra)' == 'true'" />`+
		`<ItemGroup><PackageReference Include="Parent.Pkg" Version="1.0.0" /></ItemGroup></Project>`)
	if restored {
		writeAssetsFile(t, project, assetsTarget{
			framework: "net8.0",
			refs:      map[string]string{"Parent.Pkg": "1.0.0"},
			libraries: map[string]map[string]string{
				"Parent.Pkg/1.0.0": {"Vuln.One": "1.0.0", "Vuln.Two": "1.0.0"},
				"Vuln.One/1.0.0":   nil,
				"Vuln.Two/1.0.0":   nil,
			},
		})
	}
	g := newGoldenApp(t, root, 140, 40)
	captureAppLog(t, g)
	file := &syncBuffer{}
	g.m.logFile = file
	g.selectProject("App.csproj")
	return g, file
}

// treeAction is the one history entry T made.
func treeAction(t *testing.T, g *goldenApp) history.View {
	t.Helper()
	var found []history.View
	for _, a := range actionEntries(g.m) {
		if a.Key == "T" {
			found = append(found, a)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d T entries:\n%s", len(found), g.logged())
	}
	return found[0]
}

// T plans a fix for each vulnerable transitive package, and each plan
// places an added reference with MSBuild evaluation of the project. The
// project's files do not change between plans, so T evaluates it once; the
// evaluation is a step of T's one history entry, which ends with what T
// found, and the log file has no ungrouped "Running dotnet" lines.
func TestTransitiveTreeEvaluatesTheProjectOnceAndIsOneHistoryEntry(t *testing.T) {
	runs := fakeCountingDotnet(t)
	g, file := newTransitiveHistoryApp(t, true)
	g.press("T")
	g.pumpUntil("the assessment", 20*time.Second, func() bool { return !g.m.depTree.pending && g.m.depTree.action == nil })
	content := g.m.depTree.content
	for _, want := range []string{"2 vulnerable transitive", "Vuln.One", "Vuln.Two", "guget update Vuln.One --file App/App.csproj"} {
		if !strings.Contains(content, want) {
			t.Fatalf("the tree lacks %q:\n%s", want, content)
		}
	}
	if n := countRuns(t, runs, "msbuild"); n != 1 {
		t.Fatalf("dotnet msbuild ran %d times for 2 fix plans; want 1", n)
	}
	a := treeAction(t, g)
	if a.Title != "dependency tree App.csproj" || a.Running() || a.Outcome != history.Succeeded {
		t.Fatalf("action %+v", a)
	}
	var steps, notes []string
	for _, item := range a.Items {
		if item.Step != nil {
			steps = append(steps, item.Step.Command)
		}
		if item.Note != nil {
			notes = append(notes, item.Note.Text)
		}
	}
	if len(steps) != 1 || !strings.HasPrefix(steps[0], "dotnet msbuild ") {
		t.Fatalf("steps %q", steps)
	}
	if len(notes) != 1 || notes[0] != "2 vulnerable transitive · 2 transitive packages assessed" {
		t.Fatalf("notes %q", notes)
	}
	log := file.String()
	if strings.Contains(log, "Running dotnet") || !strings.Contains(log, "T      dependency tree App.csproj") {
		t.Fatalf("the log file does not group T's commands under it:\n%s", log)
	}
}

// T on a project that is not restored is an expected state: its entry
// says so in one info line, keeps the failed command's exit status, and
// holds none of dotnet's JSON.
func TestTransitiveTreeOfAnUnrestoredProjectLogsOneInfoLine(t *testing.T) {
	fakeCountingDotnet(t)
	g, file := newTransitiveHistoryApp(t, false)
	g.press("T")
	g.pumpUntil("the answer", 20*time.Second, func() bool { return g.m.depTree.action == nil })
	if err := g.m.depTree.err; err == nil || !g.m.depTree.notice {
		t.Fatalf("err %v notice %v", err, g.m.depTree.notice)
	}
	a := treeAction(t, g)
	if a.Outcome != history.Succeeded || a.Outcome.Level() != history.Succeeded.Level() {
		t.Fatalf("outcome %v", a.Outcome)
	}
	var notes []string
	for _, item := range a.Items {
		if item.Step != nil && len(item.Step.Tail) > 0 {
			t.Fatalf("step %q keeps its output %q", item.Step.Command, item.Step.Tail)
		}
		if item.Note != nil {
			notes = append(notes, item.Note.Text)
		}
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "App.csproj is not restored") || !strings.HasSuffix(notes[0], "Press r to restore it, then T again.") {
		t.Fatalf("notes %q", notes)
	}
	log := file.String()
	if strings.Contains(log, "[ERROR]") || strings.Contains(log, `"version": 1`) || strings.Contains(log, "Running dotnet") {
		t.Fatalf("the log file has an error or dotnet's JSON:\n%s", log)
	}
}

// Closing T while it works ends its entry as stopped.
func TestClosingTheTransitiveTreeStopsItsEntry(t *testing.T) {
	fakeCountingDotnet(t)
	g, _ := newTransitiveHistoryApp(t, true)
	g.handleKey("T")
	if g.m.depTree.action == nil {
		t.Fatal("T started no history entry")
	}
	g.handleKey("esc")
	a := treeAction(t, g)
	if a.Running() || a.Outcome != history.Stopped {
		t.Fatalf("action %+v", a)
	}
}
