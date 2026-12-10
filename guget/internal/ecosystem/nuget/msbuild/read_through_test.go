package msbuild

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

// A parser made with a reader reads every file it consumes through it,
// imports included, and records the digests of the bytes it was given.
func TestProjectParserReadsThroughItsReader(t *testing.T) {
	dir := t.TempDir()
	project := filepath.Join(dir, "App.csproj")
	props := filepath.Join(dir, "Directory.Build.props")
	write := func(path, content string) {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(project, `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`)
	write(props, `<Project><ItemGroup><PackageReference Include="OnDisk" Version="1.0.0"/></ItemGroup></Project>`)
	served := []byte(`<Project><ItemGroup><PackageReference Include="Served" Version="2.0.0"/></ItemGroup></Project>`)
	var reads atomic.Int32
	parse := NewProjectParserReading(func(path string) ([]byte, error) {
		reads.Add(1)
		if path == props {
			return served, nil
		}
		return os.ReadFile(path)
	})
	parsed, err := parse(project)
	if err != nil {
		t.Fatal(err)
	}
	if reads.Load() == 0 {
		t.Fatal("the parser did not read through its reader")
	}
	names := map[string]bool{}
	for ref := range parsed.Packages {
		names[ref.Name] = true
	}
	if !names["Served"] || names["OnDisk"] {
		t.Fatalf("packages %v, want the served props' package", parsed.Packages.ToSlice())
	}
	if parsed.InputRevisions[props] != sha256Of(served) {
		t.Fatal("the props revision is not the digest of the bytes served")
	}
	view, err := ParsePropsAsProjectReading(props, func(string) ([]byte, error) { return served, nil })
	if err != nil {
		t.Fatal(err)
	}
	if view.Packages.Len() != 1 || view.InputRevisions[props] != sha256Of(served) {
		t.Fatalf("props view %v", view.Packages.ToSlice())
	}
}

func sha256Of(data []byte) [32]byte { return sha256.Sum256(data) }
