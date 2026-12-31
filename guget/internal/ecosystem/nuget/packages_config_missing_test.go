package nuget

import (
	"os"
	"path/filepath"
	"testing"
)

// A listed package is there when the packages folder has its version as NuGet
// compares versions, or a HintPath leads into its folder.
func TestMissingPackages(t *testing.T) {
	for _, c := range []struct {
		name, id, version, folder, hint string
		missing                         bool
	}{
		{"as written", "A.Lib", "1.0.0", "packages/A.Lib.1.0.0", "", false},
		{"four parts on disk", "A.Lib", "1.0.0", "packages/A.Lib.1.0.0.0", "", false},
		{"two parts on disk", "A.Lib", "1.0.0", "packages/A.Lib.1.0", "", false},
		{"ID case", "A.Lib", "1.0.0", "packages/a.LIB.1.0.0", "", false},
		{"pre-release case", "A.Lib", "1.0.0-Beta.1", "packages/A.Lib.1.0.0-beta.1", "", false},
		{"metadata", "A.Lib", "1.0.0+build", "packages/A.Lib.1.0.0", "", false},
		{"other pre-release", "A.Lib", "1.0.0-beta.1", "packages/A.Lib.1.0.0-beta.2", "", true},
		{"stable for a pre-release", "A.Lib", "1.0.0-beta.1", "packages/A.Lib.1.0.0", "", true},
		{"other version", "A.Lib", "1.0.0", "packages/A.Lib.1.0.0.1", "", true},
		{"longer ID", "A", "1.0.0", "packages/A.Lib.1.0.0", "", true},
		{"no folder", "A.Lib", "1.0.0", "", "", true},
		{"HintPath elsewhere", "A.Lib", "1.0.0", "libs/A.Lib.1.0.0", `..\libs\A.Lib.1.0.0\lib\A.dll`, false},
		{"HintPath without a version", "A.Lib", "1.0.0", "libs/A.Lib", `..\libs\A.Lib\lib\A.dll`, false},
		{"HintPath to nothing", "A.Lib", "1.0.0", "", `..\libs\A.Lib\lib\A.dll`, true},
		{"HintPath of another version", "A.Lib", "2.0.0", "packages/A.Lib.1.0.0", `..\packages\A.Lib.1.0.0\lib\A.dll`, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			project := filepath.Join(root, "App", "App.csproj")
			reference := `<Reference Include="B"><HintPath>..\packages\Other.1.0.0\lib\B.dll</HintPath></Reference>`
			if c.hint != "" {
				reference += `<Reference Include="A"><HintPath>` + c.hint + `</HintPath></Reference>`
			}
			for path, text := range map[string]string{
				project: `<Project ToolsVersion="15.0" xmlns="http://schemas.microsoft.com/developer/msbuild/2003"><PropertyGroup><TargetFrameworkVersion>v4.8</TargetFrameworkVersion></PropertyGroup><ItemGroup>` + reference + `</ItemGroup></Project>`,
				filepath.Join(root, "App", "packages.config"):                `<packages><package id="Other" version="1.0.0" /><package id="` + c.id + `" version="` + c.version + `" /></packages>`,
				filepath.Join(root, "packages", "Other.1.0.0", "x"):          "x",
				filepath.Join(root, filepath.FromSlash(c.folder), "x.nupkg"): "x",
			} {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			a := New(Options{})
			projects, err := a.Load(root, []string{project})
			if len(projects) != 1 {
				t.Fatalf("%d projects, %v", len(projects), err)
			}
			if got := a.MissingPackages(projects[0], nil); got != c.missing {
				t.Errorf("missing %v", got)
			}
		})
	}
}
