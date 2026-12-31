package main

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/gomod"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/edit"
)

func TestRaisedRowsNameWhatAGoUpdateRaises(t *testing.T) {
	before := "module example.com/m\n\ngo 1.22\n\nrequire example.com/a v1.0.0\n\nrequire (\n\texample.com/b v1.0.0 // indirect\n\texample.com/c v1.0.0 // indirect\n)\n"
	after := "module example.com/m\n\ngo 1.22\n\nrequire example.com/a v1.2.0\n\nrequire (\n\texample.com/b v1.1.0 // indirect\n\texample.com/c v1.0.0 // indirect\n)\n"
	path := filepath.Join(t.TempDir(), "go.mod")
	if err := os.WriteFile(path, []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}
	change, err := edit.NewChange(path, []byte(before), []byte(after))
	if err != nil {
		t.Fatal(err)
	}
	adapter := gomod.New(gomod.Options{})
	want := []nuget.PlanRow{{Operation: "update version", Package: "example.com/b", Version: "v1.1.0", Path: path, RaisedBy: "example.com/a"}}
	if got := raisedRows(adapter, change, "example.com/a"); !reflect.DeepEqual(got, want) {
		t.Fatalf("raisedRows = %+v; want %+v", got, want)
	}
	if got := raisesNote(adapter, []edit.Change{change}, "example.com/a"); got != "raises example.com/b to v1.1.0" {
		t.Fatalf("raisesNote = %q", got)
	}
	if cols := planColumnsFor(want); cols[len(cols)-1].Header != "RAISED BY" {
		t.Fatalf("columns = %v", cols)
	}
}

// The status line names two raises at most and counts the rest.
func TestRaisesNoteCountsPastTwo(t *testing.T) {
	before := "module example.com/m\n\ngo 1.22\n\nrequire example.com/a v1.0.0\n\nrequire (\n\texample.com/b v1.0.0 // indirect\n\texample.com/c v1.0.0 // indirect\n\texample.com/d v1.0.0 // indirect\n)\n"
	after := "module example.com/m\n\ngo 1.22\n\nrequire example.com/a v1.2.0\n\nrequire (\n\texample.com/b v1.1.0 // indirect\n\texample.com/c v1.1.0 // indirect\n\texample.com/d v1.1.0 // indirect\n)\n"
	path := filepath.Join(t.TempDir(), "go.mod")
	if err := os.WriteFile(path, []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}
	change, err := edit.NewChange(path, []byte(before), []byte(after))
	if err != nil {
		t.Fatal(err)
	}
	if got := raisesNote(gomod.New(gomod.Options{}), []edit.Change{change}, "example.com/a"); got != "raises example.com/b to v1.1.0 (+2 more)" {
		t.Fatalf("raisesNote = %q", got)
	}
}

// What one step adds and go mod tidy drops again is not said, nor a raise of
// what it drops.
func TestRaisesNoteLeavesOutWhatTidyDrops(t *testing.T) {
	goMod := func(requires string) []byte {
		return []byte("module example.com/m\n\ngo 1.22\n\nrequire example.com/a v1.1.0\n\nrequire (\n" + requires + ")\n")
	}
	const b, b2, c, d = "\texample.com/b v1.0.0 // indirect\n", "\texample.com/b v1.1.0 // indirect\n", "\texample.com/c v1.0.0 // indirect\n", "\texample.com/d v1.0.0\n"
	path := filepath.Join(t.TempDir(), "go.mod")
	if err := os.WriteFile(path, goMod(b+d), 0o644); err != nil {
		t.Fatal(err)
	}
	step, err1 := edit.NewChange(path, goMod(b+d), goMod(b2+c+d))
	tidied, err2 := edit.NewChange(path, goMod(b2+c+d), goMod(""))
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	adapter := gomod.New(gomod.Options{})
	if got := raisesNote(adapter, []edit.Change{step, tidied}, "example.com/a"); got != "drops example.com/b, example.com/d" {
		t.Errorf("raisesNote = %q", got)
	}
	rows := append(raisedRows(adapter, step, "example.com/a"), raisedRows(adapter, tidied, "example.com/a")...)
	whole, err := edit.NewChange(path, goMod(b+d), goMod(""))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, row := range lastingRows(adapter, rows, []edit.Change{whole}) {
		got = append(got, row.Operation+" "+row.Package)
	}
	if want := []string{"remove reference example.com/b", "remove reference example.com/d"}; !reflect.DeepEqual(got, want) {
		t.Errorf("lastingRows = %q, want %q", got, want)
	}
}

// An update of a module that tidy drops takes its raises with it: the plan has
// what the file ends with, and no lockfile row for the dropped one.
func TestRowsOfADroppedUpdate(t *testing.T) {
	goMod := func(requires string) []byte {
		return []byte("module example.com/m\n\ngo 1.22\n\nrequire (\n" + requires + ")\n")
	}
	const a, a2, tt, t3, t2, u, u2 = "\texample.com/a v1.0.0\n", "\texample.com/a v1.1.0\n", "\texample.com/t v1.0.0 // indirect\n", "\texample.com/t v1.3.0 // indirect\n",
		"\texample.com/t v1.2.0 // indirect\n", "\texample.com/u v1.0.0\n", "\texample.com/u v1.1.0\n"
	dir := t.TempDir()
	path, lockfile := filepath.Join(dir, "go.mod"), filepath.Join(dir, "go.sum")
	if err := os.WriteFile(path, goMod(a+tt+u), 0o644); err != nil {
		t.Fatal(err)
	}
	change := func(before, after string) edit.Change {
		c, err := edit.NewChange(path, goMod(before), goMod(after))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	adapter := gomod.New(gomod.Options{})
	p := &ecoProject{adapter: adapter, project: ecosystem.Project{Manifest: path, Lockfile: lockfile, Dependencies: []ecosystem.Dependency{
		{Name: "example.com/a", VersionOwner: path}, {Name: "example.com/u", VersionOwner: path}}}}
	end := change(a+tt+u, a2+t2)
	transactions := []batchTransaction{{changes: []edit.Change{end}, rewritten: []edit.Change{end}}}
	var got []string
	for i, name := range []string{"example.com/a", "example.com/u"} {
		step, version := change(a+tt+u, a2+tt+u), "v1.1.0"
		if i == 1 {
			step = change(a2+tt+u, a2+t3+u2)
		}
		up := ecoUpdate{changes: []edit.Change{step}, changeRefs: []ecoRef{{project: p, index: i}}, changeVersions: []string{version},
			lockRefs: []ecoRef{{project: p, index: i}}, lockVersions: []string{version}}
		if i == 0 {
			up.addSettled(ecoRef{project: p, index: 0}, []edit.Change{change(a2+t3+u2, a2+t2)})
		}
		for _, row := range writtenRows(up, name, transactions) {
			got = append(got, strings.TrimSpace(row.Operation+" "+row.Package+" "+row.Version))
		}
	}
	slices.Sort(got)
	want := []string{"remove reference example.com/u", "update lockfile example.com/a v1.1.0", "update version example.com/a v1.1.0", "update version example.com/t v1.2.0"}
	if !slices.Equal(got, want) {
		t.Errorf("rows %q, want %q", got, want)
	}
}
