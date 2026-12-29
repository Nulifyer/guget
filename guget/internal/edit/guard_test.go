package edit

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestGuardRefusesAPlanWhoseInputChanged(t *testing.T) {
	isolateLocks(t)
	dir := t.TempDir()
	written, read := filepath.Join(dir, "App.csproj"), filepath.Join(dir, "NuGet.Config")
	for _, path := range []string{written, read} {
		if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	change, err := ReadChange(written, []byte("new"))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := NewPlan(change, Guard(read, sha256.Sum256([]byte("old"))))
	if err != nil {
		t.Fatal(err)
	}
	if plan.Len() != 1 || len(plan.Guarded()) != 1 {
		t.Fatalf("plan writes %v and guards %v", plan.Paths(), plan.Guarded())
	}
	if err := os.WriteFile(read, []byte("edited"), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := plan.ApplyContext(context.Background())
	if !errors.Is(err, ErrStale) || len(result.Changed) != 0 || len(result.Conflicting) != 1 {
		t.Fatalf("result = %+v, error = %v", result, err)
	}
	if data, _ := os.ReadFile(written); string(data) != "old" {
		t.Fatalf("%s = %q, want it untouched", written, data)
	}
}

func TestGuardPassesAndIsNeverWritten(t *testing.T) {
	isolateLocks(t)
	dir := t.TempDir()
	written, read := filepath.Join(dir, "App.csproj"), filepath.Join(dir, "Directory.Build.props")
	for _, path := range []string{written, read} {
		if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	change, err := ReadChange(written, []byte("new"))
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("old"))
	// The same guard twice, and one on the written file, are one check.
	plan, err := NewPlan(Guard(read, digest), change, Guard(read, digest), Guard(written, digest))
	if err != nil {
		t.Fatal(err)
	}
	result, err := plan.ApplyContext(context.Background())
	if err != nil || len(result.Changed) != 1 {
		t.Fatalf("result = %+v, error = %v", result, err)
	}
	if data, _ := os.ReadFile(read); string(data) != "old" {
		t.Fatalf("%s = %q, want it unwritten", read, data)
	}
}

func TestGuardsThatDisagreeRefuseThePlan(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Directory.Packages.props")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewPlan(Guard(path, sha256.Sum256([]byte("a"))), Guard(path, sha256.Sum256([]byte("b")))); !errors.Is(err, ErrStale) {
		t.Fatalf("error = %v, want ErrStale", err)
	}
	if _, err := NewPlan(Guard(filepath.Join(t.TempDir(), "missing.props"), sha256.Sum256(nil))); !errors.Is(err, ErrStale) {
		t.Fatalf("error = %v, want ErrStale for a missing file", err)
	}
}
