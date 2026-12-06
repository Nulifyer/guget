package main

import (
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// A workspace project on a path (a NuGet ProjectReference) is named alone,
// as the T tree and guget why name it: its version is not a package
// version. The T overlay's "via" line and show's paths use these chains.
func TestGraphPathsNameAWorkspaceProjectWithoutAVersion(t *testing.T) {
	g := ecosystem.Graph{Nodes: []ecosystem.GraphNode{
		{Name: "Acme.Portal.Server", Version: "1.0.0", Direct: true, Local: true, Requires: []ecosystem.Edge{{Node: 1}}},
		{Name: "AutoMapper", Version: "12.0.1", Requires: []ecosystem.Edge{{Node: 2}}},
		{Name: "System.Text.Json", Version: "8.0.0"},
	}}
	chains, _ := graphPaths(g, 2, 1)
	want := "Acme.Portal.Server > AutoMapper 12.0.1 > System.Text.Json 8.0.0"
	if strings.Join(chains, "\n") != want {
		t.Fatalf("paths = %q, want %q", chains, want)
	}
}
