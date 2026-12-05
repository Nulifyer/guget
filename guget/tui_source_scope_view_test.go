package main

import (
	"testing"
)

// The refused-add reasons lead with the project the user must look at, so
// the part the status row keeps is the useful one.
func TestAddSourceProblemLeadsWithTheProject(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	got := ecoAddSourceProblem([]*ecoProject{m.selectedEco()}, "https://elsewhere.example/v3/index.json", "elsewhere", "Z", "1.0.0")
	if want := ecoProjectName(m.selectedEco()) + " may not use source elsewhere for Z 1.0.0; see its NuGet configuration"; got != want {
		t.Fatalf("problem %q, want %q", got, want)
	}
}
