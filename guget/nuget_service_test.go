//go:build integration

package main

import (
	"testing"

	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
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

	stable := assessPackage(pkg, nil, nil, UpdateTargetStable).LatestStable
	if stable == nil {
		t.Fatal("assessment LatestStable returned nil")
	}
	if stable.SemVer.IsPreRelease() {
		t.Errorf("assessment LatestStable returned pre-release: %s", stable.SemVer)
	}
}

func TestLatestStable_NoPreRelease(t *testing.T) {
	svc := nugetOrgService(t)

	pkg, err := svc.SearchExact("Newtonsoft.Json")
	if err != nil {
		t.Fatalf("SearchExact: %v", err)
	}

	stable := assessPackage(pkg, nil, nil, UpdateTargetStable).LatestStable
	if stable == nil {
		t.Fatal("assessment LatestStable returned nil")
	}
	if stable.SemVer.IsPreRelease() {
		t.Errorf("assessment LatestStable returned pre-release: %s", stable.SemVer)
	}
	if stable.SemVer.Major == 0 && stable.SemVer.Minor == 0 && stable.SemVer.Patch == 0 {
		t.Error("assessment LatestStable returned a zero version")
	}
	if stable.SemVer.Major < 13 {
		t.Errorf("expected major >= 13, got %d", stable.SemVer.Major)
	}
}
