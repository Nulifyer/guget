package main

import (
	"path/filepath"
	"strings"
	"testing"

	ui "github.com/nulifyer/guget/internal/ui"
)

func TestDeclaredRemovalDoesNotStartSDK(t *testing.T) {
	for _, kind := range []string{"project", "inherited-all", "central"} {
		t.Run(kind, func(t *testing.T) {
			reference := `<PackageReference Include="A" Version="1.0.0"/>`
			body := `<ItemGroup>` + reference + `</ItemGroup>`
			files := map[string]string{}
			owner := "One.csproj"
			if kind == "inherited-all" {
				owner = "Shared.props"
				body = `<Import Project="Shared.props"/>`
				files[owner] = `<Project><ItemGroup>` + reference + `</ItemGroup></Project>`
			}
			if kind == "central" {
				owner = "Directory.Packages.props"
				body = `<ItemGroup><PackageReference Include="A"/></ItemGroup>`
				files[owner] = `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup><PackageVersion Include="A" Version="1.0.0"/></ItemGroup></Project>`
			}
			document := `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>` + body + `</Project>`
			files["One.csproj"], files["Two.csproj"] = document, document
			m, messages, root := newActionTestAppFiles(t, files, actionTestPackages())
			one, two := filepath.Join(root, "One.csproj"), filepath.Join(root, "Two.csproj")
			if kind == "inherited-all" {
				// The shared file's own entry removes the declaration every
				// project importing it gets.
				selectProjectFile(t, m, filepath.Join(root, owner))
			} else {
				selectProjectFile(t, m, one)
			}
			m.selectPackageByName("A")
			ownerBefore, twoBefore := readFile(t, filepath.Join(root, owner)), readFile(t, two)
			t.Setenv("PATH", t.TempDir())
			m.HandleEvent(ui.KeyPress(ui.Key{Code: 'd', Text: "d"}))
			if !m.confirmRemove.active {
				t.Fatal("remove confirmation did not open")
			}
			executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y', Text: "y"})))
			if m.ctx.StatusIsErr || !strings.Contains(m.ctx.StatusLine, "Removed A") {
				t.Fatalf("remove did not finish locally: %q", m.ctx.StatusLine)
			}
			finishActionReload(t, m, messages)
			ownerAfter, twoAfter := readFile(t, filepath.Join(root, owner)), readFile(t, two)
			switch kind {
			case "central":
				if ownerAfter != ownerBefore || twoAfter != twoBefore || strings.Contains(readFile(t, one), `Include="A"`) {
					t.Fatal("central removal changed shared version or another consumer")
				}
			case "inherited-all":
				if strings.Contains(ownerAfter, `Include="A"`) || twoAfter != twoBefore {
					t.Fatal("shared removal did not edit only shared declaration")
				}
				for _, p := range m.eco.projects {
					if declares(p, "A") {
						t.Fatalf("%s still declares the removed reference", p.project.Manifest)
					}
				}
			default:
				if strings.Contains(ownerAfter, `Include="A"`) || twoAfter != twoBefore {
					t.Fatal("project removal changed wrong declaration")
				}
			}
		})
	}
}
