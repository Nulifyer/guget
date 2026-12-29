//go:build integration

package main

import (
	"testing"

	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
)

func nugetOrgService(t *testing.T) *feed.NugetService {
	t.Helper()
	svc, err := feed.NewNugetService(nugetconfig.Source{Name: "nuget.org", URL: nugetconfig.DefaultSourceURL})
	if err != nil {
		t.Fatalf("NewNugetService(nuget.org): %v", err)
	}
	return svc
}

func TestSearchExact_Serilog(t *testing.T) {
	svc := nugetOrgService(t)

	pkg, err := svc.SearchExact("Serilog")
	if err != nil {
		t.Fatalf("SearchExact: %v", err)
	}
	if pkg.ID != "Serilog" {
		t.Errorf("ID = %q, want %q", pkg.ID, "Serilog")
	}
	if pkg.Description == "" {
		t.Error("Description is empty")
	}
	if len(pkg.Versions) < 10 {
		t.Errorf("expected at least 10 versions, got %d", len(pkg.Versions))
	}

	if newestFor(pkg, nil) == "" {
		t.Error("no listed stable version")
	}
}

func TestLatestStable_NoPreRelease(t *testing.T) {
	svc := nugetOrgService(t)

	pkg, err := svc.SearchExact("Newtonsoft.Json")
	if err != nil {
		t.Fatalf("SearchExact: %v", err)
	}

	if newest := nugetversion.ParseSemVer(newestFor(pkg, nil)); newest.Major < 13 {
		t.Errorf("newest = %s, want 13 or newer", newest)
	}
}
