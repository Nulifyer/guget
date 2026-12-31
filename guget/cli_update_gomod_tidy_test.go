package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// planLines are doc's rows, one "operation package version raisedBy" each.
func planLines(t *testing.T, stdout string) []string {
	t.Helper()
	var out []string
	for _, row := range decodePlan(t, stdout).Changes {
		out = append(out, strings.Join(strings.Fields(fmt.Sprintf("%s %s %s %s", row.Operation, row.Package, row.Version, row.RaisedBy)), " "))
	}
	slices.Sort(out)
	return out
}

// An update and a removal write go.mod as go mod tidy leaves it, and the plan
// has a row for each line that changes: the go line rises, a lost // indirect
// requirement comes back, and what no package imports goes.
func TestEditsWriteTheGoModTidyWrites(t *testing.T) {
	line := func(m int, version, comment string) string {
		return fmt.Sprintf("\texample.com/m%d %s%s\n", m, version, comment)
	}
	const indirect = " // indirect"
	for _, tc := range []struct {
		args   []string
		goLine string // go.mod's before
		want   string
		rows   []string
	}{
		{[]string{"update"}, "1.22",
			"module example.com/app\n\ngo 1.22\n\nrequire (\n" + line(0, "v1.1.0", "") + line(1, "v1.1.0", "") + ")\n\nrequire (\n" +
				line(3, "v1.1.0", indirect) + line(4, "v1.0.0", indirect) + ")\n",
			[]string{"add reference example.com/m4 v1.0.0 example.com/m1", "remove reference example.com/m2", "remove reference example.com/m5",
				"update version example.com/m0 v1.1.0", "update version example.com/m1 v1.1.0", "update version example.com/m3 v1.1.0"}},
		{[]string{"update", "example.com/m0", "--version", "v1.1.0"}, "1.21",
			"module example.com/app\n\ngo 1.22\n\nrequire (\n" + line(0, "v1.1.0", "") + line(1, "v1.0.0", "") + ")\n\nrequire (\n" +
				line(3, "v1.0.0", indirect) + line(4, "v1.0.0", indirect) + ")\n",
			[]string{"add reference example.com/m4 v1.0.0 example.com/m0", "remove reference example.com/m2 example.com/m0", "remove reference example.com/m5 example.com/m0",
				"update version example.com/m0 v1.1.0", "update version go 1.22 example.com/m0"}},
		{[]string{"remove", "example.com/m2"}, "1.21",
			"module example.com/app\n\ngo 1.22\n\nrequire (\n" + line(0, "v1.0.0", "") + line(1, "v1.0.0", "") + ")\n\nrequire (\n" +
				line(3, "v1.0.0", indirect) + line(4, "v1.0.0", indirect) + ")\n",
			[]string{"add reference example.com/m4 v1.0.0 example.com/m2", "remove reference example.com/m2", "remove reference example.com/m5 example.com/m2",
				"update version go 1.22 example.com/m2"}},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			world, srv := newGoWorld(t, 6, 3, true, false, 0)
			root := goWorldProject(t, world, srv.URL, world.vkey+" "+srv.URL+"/db")
			before := world.project("v1.0.0")
			before["go.mod"] = strings.Replace(strings.Replace(before["go.mod"], "go 1.22", "go "+tc.goLine, 1), line(4, "v1.0.0", indirect), "", 1)
			before["main.go"] = strings.Replace(before["main.go"], "import _ \"example.com/m2\"\n", "", 1)
			for _, name := range []string{"go.mod", "main.go"} {
				mustWriteFile(t, root+"/"+name, before[name])
			}
			args := append(tc.args, "--project", root, "--format", "json")
			_, plan, _ := runHermetic(t, append(args, "--dry-run")...)
			code, stdout, stderr := runHermetic(t, args...)
			if code != ExitSuccess {
				t.Fatalf("exit %d\n%s%s", code, stdout, stderr)
			}
			if got := readWorldFile(t, root, "go.mod"); got != tc.want {
				t.Errorf("go.mod:\n%s\nwant:\n%s", got, tc.want)
			}
			var sum strings.Builder
			for _, version := range []string{"v1.0.0", "v1.1.0"} {
				for m := range 6 {
					if strings.Contains(tc.want, line(m, version, "")[:len(line(m, version, ""))-1]) {
						sum.WriteString(world.sumLines(fmt.Sprintf("example.com/m%d", m), version))
					}
				}
			}
			want := strings.SplitAfter(sum.String(), "\n")
			got := strings.SplitAfter(readWorldFile(t, root, "go.sum"), "\n")
			for _, l := range want {
				if !slices.Contains(got, l) {
					t.Errorf("go.sum lacks %s", l)
				}
			}
			if strings.Contains(strings.Join(got, ""), "example.com/m5 ") || strings.Contains(stderr, "left to restore") {
				t.Errorf("go.sum keeps m5, or is left:\n%s\n%s", got, stderr)
			}
			for name, out := range map[string]string{"plan": plan, "result": stdout} {
				rows := slices.DeleteFunc(planLines(t, out), func(row string) bool { return strings.HasPrefix(row, "update lockfile") })
				if !slices.Equal(rows, tc.rows) {
					t.Errorf("%s:\n%s\nwant:\n%s", name, strings.Join(rows, "\n"), strings.Join(tc.rows, "\n"))
				}
			}
		})
	}
}

// removeNeeded is a project whose go.mod requires m3 itself, which it no longer
// imports and m0 does.
func removeNeeded(t *testing.T, comment string) string {
	t.Helper()
	world, srv := newGoWorld(t, 6, 3, true, false, 0)
	root := goWorldProject(t, world, srv.URL, world.vkey+" "+srv.URL+"/db")
	if comment == "" {
		goMod := readWorldFile(t, root, "go.mod")
		goMod = strings.Replace(goMod, "\texample.com/m3 v1.0.0 // indirect\n", "", 1)
		goMod = strings.Replace(goMod, "\texample.com/m2 v1.0.0\n", "\texample.com/m2 v1.0.0\n\texample.com/m3 v1.0.0\n", 1)
		mustWriteFile(t, root+"/go.mod", goMod)
	}
	return root
}

// A requirement another module needs is not gone after its removal: go mod
// tidy lists it again as // indirect, and remove and d say which one needs it.
func TestRemoveSaysWhatStaysAsIndirect(t *testing.T) {
	const note = "example.com/m3 stays as indirect: example.com/m0 needs it"
	tidied := func(t *testing.T, root string) {
		t.Helper()
		goMod := readWorldFile(t, root, "go.mod")
		if strings.Count(goMod, "example.com/m3 ") != 1 || !strings.Contains(goMod, "\texample.com/m3 v1.0.0 // indirect\n") {
			t.Errorf("go.mod:\n%s", goMod)
		}
	}
	t.Run("remove", func(t *testing.T) {
		root := removeNeeded(t, "")
		args := []string{"remove", "example.com/m3", "--project", root}
		_, table, _ := runHermetic(t, append(args, "--dry-run")...)
		for _, want := range []string{"keep as indirect", "NEEDED_BY", "example.com/m0"} {
			if !strings.Contains(table, want) {
				t.Errorf("the plan lacks %q:\n%s", want, table)
			}
		}
		code, stdout, stderr := runHermetic(t, append(args, "--format", "json")...)
		doc := decodePlan(t, stdout)
		if code != ExitSuccess || !slices.Contains(doc.Notes, note) || !strings.Contains(stderr, note) || len(doc.Warnings) > 0 {
			t.Errorf("exit %d, notes %q, warnings %q\n%s", code, doc.Notes, doc.Warnings, stderr)
		}
		if len(doc.Changes) != 1 || doc.Changes[0].Operation != "keep as indirect" || doc.Changes[0].Version != "v1.0.0" || doc.Changes[0].NeededBy != "example.com/m0" {
			t.Errorf("rows %+v", doc.Changes)
		}
		tidied(t, root)
	})
	t.Run("d", func(t *testing.T) {
		root := removeNeeded(t, "")
		m, _, _ := newActionTestApp(t, "")
		loadShared(t, m, root)
		result := actionWriteResult(t, m.removeEcoPackage("example.com/m3", refsNamed(m, "example.com/m3"))())
		if want := "✓ " + note + " (1 file); r restores"; result.err != nil || result.summary != want {
			t.Errorf("err %v, summary %q, want %q", result.err, result.summary, want)
		}
		tidied(t, root)
	})
	// One that is // indirect already would come back as it was.
	t.Run("remove an indirect one", func(t *testing.T) {
		root := removeNeeded(t, " // indirect")
		before := readWorldFile(t, root, "go.mod")
		code, _, stderr := runHermetic(t, "remove", "example.com/m3", "--project", root)
		if code != ExitRefused || !strings.Contains(stderr, "edit refused: "+note) {
			t.Errorf("exit %d\n%s", code, stderr)
		}
		if got := readWorldFile(t, root, "go.mod"); got != before {
			t.Errorf("go.mod changed:\n%s", got)
		}
	})
	t.Run("d on an indirect one", func(t *testing.T) {
		root := removeNeeded(t, " // indirect")
		m, _, _ := newActionTestApp(t, "")
		loadShared(t, m, root)
		result, ok := m.removeEcoPackage("example.com/m3", refsNamed(m, "example.com/m3"))().(writeResultMsg)
		if !ok || result.problem != note || result.written != 0 {
			t.Errorf("result %+v, want the problem %q", result, note)
		}
	})
}

// No plan has both a removal and an update, which go get would settle in
// another way than guget: planEcoRemove alone calls RemoveDependency, plans
// nothing else and moves nothing in a lockfile.
func TestARemovalIsPlannedAlone(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	callers := map[string][]string{} // by the function or method called
	calls := map[string][]string{}   // by the function that calls
	var moves string                 // what planEcoRemove gives writeLocks as version
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			ast.Inspect(fn, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				called := ""
				switch f := call.Fun.(type) {
				case *ast.Ident:
					called = f.Name
				case *ast.SelectorExpr:
					called = f.Sel.Name
				}
				callers[called] = append(callers[called], fn.Name.Name)
				calls[fn.Name.Name] = append(calls[fn.Name.Name], called)
				if fn.Name.Name == "planEcoRemove" && called == "writeLocks" {
					if lit, ok := call.Args[len(call.Args)-1].(*ast.BasicLit); ok {
						moves = lit.Value
					}
				}
				return true
			})
		}
	}
	if got := callers["RemoveDependency"]; !slices.Equal(got, []string{"planEcoRemove"}) {
		t.Errorf("RemoveDependency is called by %q", got)
	}
	slices.Sort(callers["planEcoRemove"])
	if got := callers["planEcoRemove"]; !slices.Equal(got, []string{"planEcoRemoveCommand", "removeEcoPackage"}) {
		t.Errorf("planEcoRemove is called by %q", got)
	}
	for _, caller := range []string{"planEcoRemove", "planEcoRemoveCommand", "removeEcoPackage"} {
		for _, other := range []string{"UpdateVersion", "UpdateVersions", "AddDependency", "Override", "planUpdate", "step", "makeChanges", "writeUpdateBatch"} {
			if slices.Contains(calls[caller], other) {
				t.Errorf("%s calls %s too", caller, other)
			}
		}
	}
	if moves != `""` {
		t.Errorf("planEcoRemove writes lockfiles with version %s, want none", moves)
	}
}
