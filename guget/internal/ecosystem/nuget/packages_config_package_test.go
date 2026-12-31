package nuget

import (
	"archive/zip"
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/clrname"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/clrname/clrnametest"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
)

func TestReadConfigAssets(t *testing.T) {
	assembly := func(name string) string {
		return string(clrnametest.Assembly(clrname.Name{Name: name, Version: [4]uint16{2, 0, 0, 0}, AnyCPU: true}))
	}
	for _, c := range []struct {
		name    string
		version string // 2.0.0 when empty
		extra   string // of the .nuspec's metadata
		files   []string
		// want are the references, or the kind, or part of the error.
		want string
		err  bool
	}{
		{name: "nearest folder", files: []string{"lib/net45/A.dll", "lib/net472/A.dll", "lib/net8.0/A.dll", "lib/netstandard2.0/A.dll"}, want: "A.2.0.0/lib/net472/A.dll"},
		{name: "standard folder", files: []string{"lib/net8.0/A.dll", "lib/netstandard2.0/A.dll"}, want: "A.2.0.0/lib/netstandard2.0/A.dll"},
		{name: "root of lib", files: []string{"lib/A.dll"}, want: "A.2.0.0/lib/A.dll"},
		{name: "escaped name", files: []string{"lib/net45/A%2EB.dll"}, want: "A.2.0.0/lib/net45/A.B.dll"},
		{name: "empty folder", files: []string{"lib/net45/_._", "lib/net8.0/A.dll"}},
		{name: "satellites and documentation", files: []string{"lib/net45/A.dll", "lib/net45/A.xml", "lib/net45/de/A.resources.dll"}, want: "A.2.0.0/lib/net45/A.dll"},
		{name: "references", extra: `<references><reference file="B.dll"/></references>`, files: []string{"lib/net45/A.dll", "lib/net45/B.dll"}, want: "A.2.0.0/lib/net45/B.dll"},
		{name: "nothing", files: []string{"readme.md", "contentFiles/any/any/a.txt", "buildTransitive/A.targets", "tools/net8.0/any/a.dll"}},
		{name: "SemVer 2", version: "2.0.0-rc.1+build", files: []string{"lib/net45/A.dll"}, want: "A.2.0.0-rc.1/lib/net45/A.dll"},
		{name: "content", files: []string{"lib/net45/A.dll", "Content/a.txt"}, want: kindContent},
		{name: "build", files: []string{"lib/net45/A.dll", "build/a.targets"}, want: kindBuild},
		{name: "build of another framework", files: []string{"lib/net45/A.dll", "build/net8.0/A.targets"}, want: "A.2.0.0/lib/net45/A.dll"},
		{name: "build of another name", files: []string{"lib/net45/A.dll", "build/Other.targets"}, want: "A.2.0.0/lib/net45/A.dll"},
		{name: "script", files: []string{"lib/net45/A.dll", "tools/net45/Install.ps1"}, want: kindScript},
		{name: "analyzers", files: []string{"lib/net45/A.dll", "analyzers/dotnet/A.dll"}, want: kindAnalyzers},
		{name: "no folder for it", files: []string{"lib/net8.0/A.dll"}, want: "no assemblies for net48", err: true},
		{name: "file twice", files: []string{"lib/net45/A.dll", "/lib/net45/A.dll"}, want: "twice", err: true},
		{name: "unsafe version", version: "../2.0.0", want: "the version", err: true},
		{name: "Windows Runtime", files: []string{"lib/net45/A.winmd"}, want: "Windows Runtime", err: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			version := c.version
			if version == "" {
				version = "2.0.0"
			}
			var data bytes.Buffer
			z := zip.NewWriter(&data)
			for _, file := range append([]string{"A.nuspec"}, c.files...) {
				body := "text"
				switch {
				case file == "A.nuspec":
					body = `<package><metadata><id>A</id><version>` + version + `</version>` + c.extra + `</metadata></package>`
				case strings.HasSuffix(file, ".dll"):
					name := strings.TrimSuffix(file[strings.LastIndex(file, "/")+1:], ".dll")
					body = assembly(strings.ReplaceAll(name, "%2E", "."))
				}
				w, err := z.Create(file)
				if err == nil {
					_, err = w.Write([]byte(body))
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := z.Close(); err != nil {
				t.Fatal(err)
			}
			got, err := readConfigAssets(data.Bytes(), framework.ParseTargetFramework("net48"))
			if c.err {
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Fatalf("error %v lacks %q", err, c.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			paths := []string{got.kind}
			for _, r := range got.references {
				paths = append(paths, r.Path)
			}
			paths = slices.DeleteFunc(paths, func(p string) bool { return p == "" })
			if strings.Join(paths, " ") != c.want {
				t.Errorf("got %q, want %q", paths, c.want)
			}
		})
	}
}
