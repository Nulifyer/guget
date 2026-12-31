package main

import (
	"testing"

	"github.com/nulifyer/guget/internal/edit"
)

// A LibMan remove deletes the library's files; those rows say so rather than
// calling each file a removed reference.
func TestEcoChangePlanLabelsDeletedFiles(t *testing.T) {
	var plan ecoChangePlan
	removal := []edit.Change{
		{Path: "/w/libman.json", Before: []byte("jquery")},
		{Path: "/w/wwwroot/lib/jquery/jquery.js", Delete: true, Of: edit.PackageFile{Name: "jquery", Version: "3.7.1", Project: "/w"}},
	}
	if err := plan.addTo(&ecoProject{}, func([]edit.Change) ([]edit.Change, error) { return removal, nil }, "remove reference", "jquery", ""); err != nil {
		t.Fatal(err)
	}
	if len(plan.rows) != 2 {
		t.Fatalf("rows = %+v", plan.rows)
	}
	if plan.rows[0].Operation != "remove reference" || plan.rows[1].Operation != "delete file" {
		t.Errorf("operations = %q, %q", plan.rows[0].Operation, plan.rows[1].Operation)
	}
}
