package config

import (
	"os"
	"path/filepath"
	"testing"
)

// The workspace resolution reads configuration files through its reader.
func TestResolveWorkspaceReadsThroughItsReader(t *testing.T) {
	dir := t.TempDir()
	project := filepath.Join(dir, "App.csproj")
	config := filepath.Join(dir, "NuGet.Config")
	if err := os.WriteFile(project, []byte("<Project/>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte(`<configuration><packageSources><clear/><add key="disk" value="https://disk.invalid/v3/index.json"/></packageSources></configuration>`), 0o644); err != nil {
		t.Fatal(err)
	}
	served := `<configuration><packageSources><clear/><add key="served" value="https://served.invalid/v3/index.json"/></packageSources></configuration>`
	workspace, err := ResolveWorkspaceReading([]Project{{Path: project}}, func(path string) ([]byte, error) {
		if filepath.Clean(path) == filepath.Clean(config) {
			return []byte(served), nil
		}
		return os.ReadFile(path)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(workspace.Sources) != 1 || workspace.Sources[0].Name != "served" {
		t.Fatalf("sources %+v, want the served configuration's", workspace.Sources)
	}
}
