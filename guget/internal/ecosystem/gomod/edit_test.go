package gomod

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

func loadOne(t *testing.T, dir, file string) ecosystem.Project {
	t.Helper()
	projects, warnings := testAdapter(nil).Load(dir, []string{filepath.Join(dir, file)})
	if len(warnings) != 0 {
		t.Fatalf("warnings: %v", warnings)
	}
	for _, p := range projects {
		if p.Manifest == filepath.Join(dir, file) {
			return p
		}
	}
	t.Fatalf("no project for %s", file)
	return ecosystem.Project{}
}

func TestUpdateVersionPreservesBytes(t *testing.T) {
	tests := []struct {
		name, file, before, dep, version, after string
		nth                                     int // which declaration of dep
	}{
		{
			name: "block entry with indirect comment",
			file: "go.mod",
			before: "module m\n\ngo 1.22\n\nrequire (\n\tgithub.com/a/b    v1.2.3 // keep me\n" +
				"\tgolang.org/x/text v0.14.0 // indirect\n)\n",
			dep: "golang.org/x/text", version: "v0.21.0",
			after: "module m\n\ngo 1.22\n\nrequire (\n\tgithub.com/a/b    v1.2.3 // keep me\n" +
				"\tgolang.org/x/text v0.21.0 // indirect\n)\n",
		},
		{
			name:   "single-line require",
			file:   "go.mod",
			before: "module m\n\nrequire  github.com/a/b  v1.2.3   // why\n",
			dep:    "github.com/a/b", version: "v1.3.0",
			after: "module m\n\nrequire  github.com/a/b  v1.3.0   // why\n",
		},
		{
			name:   "CRLF line endings",
			file:   "go.mod",
			before: "module m\r\n\r\nrequire (\r\n\tgithub.com/a/b v1.2.3\r\n\tgithub.com/c/d v0.1.0\r\n)\r\n",
			dep:    "github.com/a/b", version: "v1.10.0",
			after: "module m\r\n\r\nrequire (\r\n\tgithub.com/a/b v1.10.0\r\n\tgithub.com/c/d v0.1.0\r\n)\r\n",
		},
		{
			name:   "quoted version keeps quotes",
			file:   "go.mod",
			before: "module m\n\nrequire \"github.com/a/b\" \"v1.2.3\"\n",
			dep:    "github.com/a/b", version: "v1.2.4",
			after: "module m\n\nrequire \"github.com/a/b\" \"v1.2.4\"\n",
		},
		{
			name:   "non-canonical version",
			file:   "go.mod",
			before: "module m\n\nrequire github.com/a/b v1.2\n",
			dep:    "github.com/a/b", version: "v1.3.0",
			after: "module m\n\nrequire github.com/a/b v1.3.0\n",
		},
		{
			name:   "same version text elsewhere is untouched",
			file:   "go.mod",
			before: "module m\n\n// v1.2.3 is pinned\nrequire (\n\tgithub.com/c/d v1.2.3\n\tgithub.com/a/b v1.2.3\n)\n",
			dep:    "github.com/a/b", version: "v1.4.0",
			after: "module m\n\n// v1.2.3 is pinned\nrequire (\n\tgithub.com/c/d v1.2.3\n\tgithub.com/a/b v1.4.0\n)\n",
		},
		{
			name:   "first of duplicate requirements",
			file:   "go.mod",
			before: "module m\n\nrequire github.com/a/b v1.2.3\nrequire github.com/a/b v1.2.5 // indirect\n",
			dep:    "github.com/a/b", version: "v1.3.0",
			after: "module m\n\nrequire github.com/a/b v1.3.0\nrequire github.com/a/b v1.2.5 // indirect\n",
		},
		{
			name:   "second of duplicate requirements",
			file:   "go.mod",
			before: "module m\n\nrequire github.com/a/b v1.2.3\nrequire (\n\tgithub.com/c/d v1.0.0\n\tgithub.com/a/b v1.2.5\n)\n",
			dep:    "github.com/a/b", nth: 1, version: "v1.3.0",
			after: "module m\n\nrequire github.com/a/b v1.2.3\nrequire (\n\tgithub.com/c/d v1.0.0\n\tgithub.com/a/b v1.3.0\n)\n",
		},
		{
			name:   "major path",
			file:   "go.mod",
			before: "module m\n\nrequire github.com/a/b/v3 v3.0.0\n",
			dep:    "github.com/a/b/v3", version: "v3.1.0",
			after: "module m\n\nrequire github.com/a/b/v3 v3.1.0\n",
		},
		{
			name:   "go.work replacement version",
			file:   "go.work",
			before: "go 1.23\n\nuse .\n\nreplace (\n\tgithub.com/a/b v1.0.0 => github.com/fork/b v1.0.1 // fork\n)\n",
			dep:    "github.com/fork/b", version: "v1.0.2",
			after: "go 1.23\n\nuse .\n\nreplace (\n\tgithub.com/a/b v1.0.0 => github.com/fork/b v1.0.2 // fork\n)\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := map[string]string{tt.file: tt.before}
			if tt.file == "go.work" {
				files["go.mod"] = "module m\n"
			}
			dir := writeTree(t, files)
			project := loadOne(t, dir, tt.file)
			change, err := manifestChange(offlineAdapter().UpdateVersion(context.Background(), nil, project, indexOf(t, project, tt.dep, tt.nth), tt.version))
			if err != nil {
				t.Fatal(err)
			}
			if string(change.Before) != tt.before {
				t.Errorf("Before changed")
			}
			if string(change.After) != tt.after {
				t.Errorf("After:\n%q\nwant\n%q", change.After, tt.after)
			}
			if change.Path != filepath.Join(dir, tt.file) {
				t.Errorf("Path = %s", change.Path)
			}
		})
	}
}

func TestUpdateVersionRefuses(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"go.mod": "module m\n\nrequire (\n\tgithub.com/a/b v1.2.3\n\texample.com/local v0.1.0\n)\n\nreplace example.com/local => ../local\n",
	})
	project := loadOne(t, dir, "go.mod")
	a := offlineAdapter()
	for _, tt := range []struct {
		dep           int
		version, want string
	}{
		{1, "v0.2.0", "replaced by ../local"},
		{0, "v2.0.0", "different module path"},
		{0, "1.3.0", "not a semantic version"},
		{2, "v1.0.0", "has no dependency 2"},
		{-1, "v1.0.0", "has no dependency -1"},
	} {
		if _, err := manifestChange(a.UpdateVersion(context.Background(), nil, project, tt.dep, tt.version)); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("UpdateVersion(%d, %s) error = %v, want %q", tt.dep, tt.version, err, tt.want)
		}
	}

	// The requirement disappeared after Load.
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module m\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := manifestChange(a.UpdateVersion(context.Background(), nil, project, 0, "v1.3.0")); err == nil || !strings.Contains(err.Error(), "no longer declares") {
		t.Errorf("error = %v", err)
	}
}

// indexOf is the index of the nth declaration of name in project.
func indexOf(t *testing.T, project ecosystem.Project, name string, nth int) int {
	t.Helper()
	for i, dep := range project.Dependencies {
		if dep.Name == name {
			if nth == 0 {
				return i
			}
			nth--
		}
	}
	t.Fatalf("%s does not declare %s", project.Manifest, name)
	return -1
}

// UpdateVersion plans from go.mod as the changes before it leave it,
// keeps their edits, and never lowers a module they raised past its version.
// One they left alone goes down when that is the version asked for.
func TestUpdateVersionKeepsEarlierEdits(t *testing.T) {
	const declared = "module example.com/m\n\ngo 1.22\n\nrequire (\n\texample.com/a %s\n\texample.com/b %s\n)\n"
	for _, tc := range []struct{ name, disk, earlier, version, want string }{
		{"raises further", "v1.0.0", "v1.1.0", "v1.2.0", "v1.2.0"},
		{"same version", "v1.0.0", "v1.2.0", "v1.2.0", "v1.2.0"},
		{"stays higher", "v1.0.0", "v1.3.0", "v1.2.0", "v1.3.0"},
		{"goes down", "v1.4.0", "v1.4.0", "v1.2.0", "v1.2.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "go.mod")
			disk := fmt.Sprintf(declared, "v1.0.0", tc.disk)
			if err := os.WriteFile(path, []byte(disk), 0o644); err != nil {
				t.Fatal(err)
			}
			earlier, err := edit.NewChange(path, []byte(disk), []byte(fmt.Sprintf(declared, "v1.1.0", tc.earlier)))
			if err != nil {
				t.Fatal(err)
			}
			project := loadOne(t, filepath.Dir(path), "go.mod")
			got, err := manifestChange(offlineAdapter().UpdateVersion(context.Background(), []edit.Change{earlier}, project, 1, tc.version))
			if err != nil {
				t.Fatal(err)
			}
			if want := fmt.Sprintf(declared, "v1.1.0", tc.want); string(got.After) != want {
				t.Errorf("go.mod:\n%s\nwant:\n%s", got.After, want)
			}
			if string(got.Before) != disk {
				t.Errorf("planned from:\n%s\nwant the file on disk", got.Before)
			}
		})
	}
}
