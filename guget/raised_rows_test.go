package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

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
