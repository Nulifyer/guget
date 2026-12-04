package maven

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// skippedDirs mirrors directory names guget's workspace walker does not
// enter, so tests see the files Load is really handed.
var skippedDirs = map[string]bool{
	"build": true, ".gradle": true, "target": true, "packages": true, "vendor": true,
	"dist": true, "out": true, "tmp": true, "public": true, "node_modules": true,
}

// walk collects the files the walker would hand the adapter under root.
func walk(t *testing.T, a *Adapter, root string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && skippedDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if a.Wants(d.Name()) {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// writeTree writes files (relative path -> content) under a new temp dir.
func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, content := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func scenario(t *testing.T, name string) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "testdata", "scenarios", name))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func loadTree(t *testing.T, a *Adapter, root string) []ecosystem.Project {
	t.Helper()
	projects, warnings := a.Load(root, walk(t, a, root))
	if len(warnings) > 0 {
		t.Fatalf("warnings: %v", warnings)
	}
	return projects
}

func findProject(t *testing.T, projects []ecosystem.Project, name string) ecosystem.Project {
	t.Helper()
	for _, p := range projects {
		if p.Name == name {
			return p
		}
	}
	var names []string
	for _, p := range projects {
		names = append(names, p.Name)
	}
	t.Fatalf("no project %s in %s", name, strings.Join(names, ", "))
	return ecosystem.Project{}
}

func findDep(t *testing.T, p ecosystem.Project, name, kind string) ecosystem.Dependency {
	t.Helper()
	for _, d := range p.Dependencies {
		if d.Name == name && (kind == "" || d.Kind == kind) {
			return d
		}
	}
	t.Fatalf("%s has no %s dependency %s", p.Name, kind, name)
	return ecosystem.Dependency{}
}

// depIndex is the index of p's first dependency named name.
func depIndex(t *testing.T, p ecosystem.Project, name string) int {
	t.Helper()
	for i, d := range p.Dependencies {
		if d.Name == name {
			return i
		}
	}
	t.Fatalf("%s has no dependency %s", p.Name, name)
	return -1
}

func rel(root, path string) string {
	if path == "" {
		return ""
	}
	r, err := filepath.Rel(root, path)
	if err != nil {
		return path
	}
	return filepath.ToSlash(r)
}
