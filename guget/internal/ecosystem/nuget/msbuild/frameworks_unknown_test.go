package msbuild

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFrameworksUnknownNamesTheReason(t *testing.T) {
	for name, test := range map[string]struct{ project, want string }{
		"undefined property":      {`<Project><PropertyGroup><TargetFrameworks>$(MyFrameworks)</TargetFrameworks></PropertyGroup></Project>`, "$(MyFrameworks) is not set"},
		"missing optional import": {`<Project><Import Project="..\opt\Fw.props" Condition="Exists('..\opt\Fw.props')" /><PropertyGroup><TargetFramework>$(Fw)</TargetFramework></PropertyGroup></Project>`, "$(Fw) is not set"},
		"no framework":            {`<Project><ItemGroup><PackageReference Include="Lib" Version="1.0.0" /></ItemGroup></Project>`, "no TargetFramework"},
		"known framework":         {`<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`, ""},
	} {
		dir := filepath.Join(t.TempDir(), "App")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "App.csproj")
		if err := os.WriteFile(path, []byte(test.project), 0o644); err != nil {
			t.Fatal(err)
		}
		parsed, err := ParseCsproj(path)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if parsed.FrameworksUnknown != test.want {
			t.Errorf("%s: FrameworksUnknown = %q, want %q", name, parsed.FrameworksUnknown, test.want)
		}
	}
}
