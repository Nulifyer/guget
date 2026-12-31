package msbuild

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestPackagesConfigOfAProject(t *testing.T) {
	const entry = `<packages><package id="A" version="1.0.0" /></packages>`
	const plain = `<Project><PropertyGroup><TargetFrameworkVersion>v4.8</TargetFrameworkVersion></PropertyGroup></Project>`
	for _, tc := range []struct {
		name, project string
		files         []string
		want          string
		ignored       bool
	}{
		{"none", plain, nil, "", false},
		{"packages.config", plain, []string{"packages.config"}, "packages.config", false},
		{"named", plain, []string{"packages.App.config"}, "packages.App.config", false},
		{"packages.config comes first", plain, []string{"packages.App.config", "packages.config"}, "packages.config", false},
		{"another project's", plain, []string{"packages.Other.config"}, "", false},
		{"beside a PackageReference", `<Project><ItemGroup><PackageReference Include="B" Version="1.0.0" /></ItemGroup></Project>`, []string{"packages.config"}, "", true},
		{"SDK style", `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net48</TargetFramework></PropertyGroup></Project>`, []string{"packages.config"}, "", true},
		{"RestoreProjectStyle", `<Project><PropertyGroup><RestoreProjectStyle>PackageReference</RestoreProjectStyle></PropertyGroup></Project>`, []string{"packages.config"}, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "App.csproj")
			mustWriteFile(t, path, tc.project)
			for _, file := range tc.files {
				mustWriteFile(t, filepath.Join(dir, file), entry)
			}
			p, err := ParseCsproj(path)
			if err != nil {
				t.Fatal(err)
			}
			if p.UsesPackageReference != tc.ignored {
				t.Errorf("UsesPackageReference = %v", p.UsesPackageReference)
			}
			if tc.ignored {
				if _, read := p.InputRevisions[filepath.Join(dir, "packages.config")]; read || p.UsesPackagesConfig() {
					t.Errorf("the ignored file was read: %+v", p.PackagesConfig)
				}
				return
			}
			if tc.want == "" {
				if p.PackagesConfig != nil || !slices.Contains(p.AbsentInputs, filepath.Join(dir, "packages.config")) {
					t.Fatalf("config %+v, absent %q", p.PackagesConfig, p.AbsentInputs)
				}
				return
			}
			config := p.PackagesConfig
			if config == nil || filepath.Base(config.Path) != tc.want || !p.UsesPackagesConfig() || len(config.Packages) != 1 || config.Problem != "" {
				t.Fatalf("config = %+v", config)
			}
			if _, read := p.InputRevisions[config.Path]; !read {
				t.Error("the file is not among the project's inputs")
			}
			for ref := range p.Packages {
				if ref.Name == "A" {
					t.Error("the entry is among the PackageReference items")
				}
			}
		})
	}
}

func TestParsePackagesConfig(t *testing.T) {
	config := ParsePackagesConfig([]byte("\ufeff" + `<?xml version="1.0" encoding="utf-8"?>
<packages>
  <package id="A" version="1.0.0" targetFramework="net48" allowedVersions="[1.0,2.0)" developmentDependency="true" />
  <package id="B" version="2.0.0.1-rc.1" />
</packages>`))
	want := []ConfigPackage{{ID: "A", Version: "1.0.0", TargetFramework: "net48", AllowedVersions: "[1.0,2.0)", Development: true}, {ID: "B", Version: "2.0.0.1-rc.1"}}
	if config.Problem != "" || !slices.Equal(config.Packages, want) {
		t.Fatalf("config = %+v", config)
	}
	for text, problem := range map[string]string{
		`<packages><package version="1.0.0" /><package id="B" version="1.0.0" /></packages>`:        "a package has no id",
		`<packages><package id="A" /><package id="B" version="1.0.0" /></packages>`:                 `A has no valid version: ""`,
		`<packages><package id="B" version="1.0.0" /><package id="b" version="2.0.0" /></packages>`: "b is listed twice",
		`<packages><package id="B" version="1.0.0" allowedVersions="[2" /></packages>`:              `B has no valid allowedVersions: "[2"`,
	} {
		config := ParsePackagesConfig([]byte(text))
		if config.Problem != problem || len(config.Packages) != 1 || config.Packages[0] != (ConfigPackage{ID: "B", Version: "1.0.0"}) {
			t.Errorf("%s: %+v", text, config)
		}
	}
	for _, text := range []string{"", "<packages>", "<Project />"} {
		if config := ParsePackagesConfig([]byte(text)); config.Problem == "" || len(config.Packages) != 0 {
			t.Errorf("%q: %+v", text, config)
		}
	}
}
