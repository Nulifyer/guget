package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// TestListLockedMarksEveryEcosystemsExactPin checks that list's locked is
// true for each ecosystem's exact pin, the form update --all skips, and
// false for an exact version a tool writes by default.
func TestListLockedMarksEveryEcosystemsExactPin(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	for name, content := range map[string]string{
		"rs/Cargo.toml":      "[package]\nname = \"rs\"\nversion = \"0.1.0\"\n\n[dependencies]\nserde = \"=1.0.150\"\nclap = \"4.0\"\n",
		"py/pyproject.toml":  "[project]\nname = \"svc\"\nversion = \"0.1.0\"\ndependencies = [\"numpy===1.24.0\", \"requests==2.28.0\"]\n",
		"mvn/pom.xml":        "<project><groupId>g</groupId><artifactId>app</artifactId><version>1</version><dependencies>\n<dependency><groupId>m</groupId><artifactId>bracket</artifactId><version>[1.0]</version></dependency>\n<dependency><groupId>m</groupId><artifactId>plain</artifactId><version>1.0</version></dependency>\n</dependencies></project>\n",
		"gr/build.gradle":    "dependencies {\n    implementation 'g:bang:1.0!!'\n    implementation('g:strictly') { version { strictly '1.0' } }\n    implementation 'g:plain:1.0'\n}\n",
		"gr/settings.gradle": "rootProject.name = 'gr'\n",
		"web/package.json":   `{"name":"web","version":"1.0.0","dependencies":{"left-pad":"1.3.0"}}`,
		"cs/cs.csproj":       `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="Newtonsoft.Json" Version="[13.0.1]" /><PackageReference Include="Serilog" Version="3.0.0" /></ItemGroup></Project>`,
	} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	_, stdout, stderr := runHermetic(t, "list", "--project", root, "--format", "json")
	var doc listDocument
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatalf("%v: %s\n%s", err, stdout, stderr)
	}
	want := map[string]bool{
		"serde": true, "clap": false,
		"numpy": true, "requests": false,
		"m:bracket": true, "m:plain": false,
		"g:bang": true, "g:strictly": true, "g:plain": false,
		"left-pad":        false,
		"Newtonsoft.Json": true, "Serilog": false,
	}
	seen := map[string]bool{}
	for _, row := range doc.Packages {
		w, ok := want[row.Package]
		if !ok {
			continue
		}
		seen[row.Package] = true
		if row.Locked != w {
			t.Errorf("%s %s (%v): locked = %v, want %v", row.Ecosystem, row.Package, deref(row.RequestedExpression), row.Locked, w)
		}
	}
	for name := range want {
		if !seen[name] {
			t.Errorf("no row for %s: %s", name, stderr)
		}
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
