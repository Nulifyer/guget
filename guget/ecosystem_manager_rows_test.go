package main

import (
	"testing"

	"github.com/nulifyer/guget/internal/edit"
)

// A LibMan remove deletes the library's files; those rows say so rather than
// calling each file a removed reference.
func TestEcoChangePlanLabelsDeletedFiles(t *testing.T) {
	var plan ecoChangePlan
	plan.addTo(&ecoProject{}, []edit.Change{
		{Path: "/w/libman.json"},
		{Path: "/w/wwwroot/lib/jquery/jquery.js", Delete: true},
	}, "remove reference", "jquery", "")
	if len(plan.rows) != 2 {
		t.Fatalf("rows = %+v", plan.rows)
	}
	if plan.rows[0].Operation != "remove reference" || plan.rows[1].Operation != "delete file" {
		t.Errorf("operations = %q, %q", plan.rows[0].Operation, plan.rows[1].Operation)
	}
}
