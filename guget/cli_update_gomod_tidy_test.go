package main

import (
	"fmt"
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
