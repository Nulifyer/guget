package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	ui "github.com/nulifyer/guget/internal/ui"
)

// A file outside the workspace that MSBuild imports can Update the package,
// so the TUI's static owner is not trustworthy and the save needs MSBuild
// evaluation. Without dotnet on PATH that evaluation fails, and nothing is
// written.
func TestTUIStaticOwnershipYieldsToUnmodeledImports(t *testing.T) {
	for _, test := range []struct {
		name  string
		setup func(t *testing.T)
	}{
		{name: "none configured"},
		{name: "environment property", setup: func(t *testing.T) {
			t.Setenv("CustomAfterMicrosoftCommonTargets", filepath.Join(t.TempDir(), "custom.targets"))
		}},
		{name: "user extension ImportAfter", setup: func(t *testing.T) {
			data := t.TempDir()
			t.Setenv("XDG_DATA_HOME", data)
			t.Setenv("LOCALAPPDATA", data)
			mustWriteFile(t, filepath.Join(data, "Microsoft", "MSBuild", "Current", "Microsoft.Common.targets", "ImportAfter", "custom.targets"),
				`<Project><ItemGroup><PackageReference Update="A" Version="9.0.0"/></ItemGroup></Project>`)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := t.TempDir()
			t.Setenv("XDG_DATA_HOME", data)
			t.Setenv("LOCALAPPDATA", data)
			m, _, path := newActionTestApp(t, "")
			project, err := msbuild.ParseCsproj(path)
			if err != nil || !project.RequiresEvaluation || !nuget.CanEditLiteralDeclaration(project, "A") {
				t.Fatal("fixture must use the static owner")
			}
			before := readFile(t, path)
			t.Setenv("PATH", t.TempDir())
			if test.setup == nil {
				// The control: the same save takes the static owner.
				cmd := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'}))
				if written, ok := cmd().(writeResultMsg); !ok || written.err != nil || written.problem != "" || written.written != 1 {
					t.Fatalf("the static owner was not used: %+v", written)
				}
				return
			}
			test.setup(t)
			cmd := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'}))
			if cmd == nil {
				t.Fatalf("update did not start: %s", m.ctx.StatusLine)
			}
			msg, ok := cmd().(writeResultMsg)
			if !ok || !strings.Contains(msg.problem, "requires MSBuild evaluation") {
				t.Fatalf("update did not need MSBuild evaluation: %+v", msg)
			}
			if readFile(t, path) != before {
				t.Fatal("refused update changed the project")
			}
		})
	}
}
