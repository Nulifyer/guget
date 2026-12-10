package main

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	ui "github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// limitFeed is Bitwarden's AutoFixture.AutoNSubstitute in small: Auto
// 1.0.0 allows Sub < 2.0.0 only. With lifted, Auto 2.0.0 allows Sub 2.x.
func limitFeed(lifted bool) []goldenFeedPackage {
	auto := goldenFeedPackage{id: "Auto", versions: []goldenFeedVersion{
		{version: "1.0.0", frameworks: []string{"net8.0"}, deps: map[string]string{"Sub": "[1.0.0, 2.0.0)"}},
	}}
	if lifted {
		auto.versions = append(auto.versions, goldenFeedVersion{version: "2.0.0", frameworks: []string{"net8.0"}, deps: map[string]string{"Sub": "[2.0.0, 3.0.0)"}})
	}
	return []goldenFeedPackage{auto, {id: "Sub", versions: []goldenFeedVersion{
		{version: "1.0.0", frameworks: []string{"net8.0"}},
		{version: "2.0.0", frameworks: []string{"net8.0"}},
	}}}
}

func limitFiles() map[string]string {
	return map[string]string{"T/T.csproj": `<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>
  <ItemGroup>
    <PackageReference Include="Auto" Version="1.0.0" />
    <PackageReference Include="Sub" Version="1.0.0" />
  </ItemGroup>
</Project>
`}
}

var limitVersions = regexp.MustCompile(`Include="(Auto|Sub)" Version="([^"]+)"`)

func limitVersionsIn(t *testing.T, root string) string {
	t.Helper()
	var out []string
	for _, m := range limitVersions.FindAllStringSubmatch(readFile(t, filepath.Join(root, "T", "T.csproj")), -1) {
		out = append(out, m[1]+" "+m[2])
	}
	return strings.Join(out, ", ")
}

// An installed package whose dependency range has an upper limit holds a
// bulk update of that dependency, as a prerequisite does: Auto 1.0.0
// allows Sub < 2.0.0 only, so update --all and Ctrl+U leave Sub at 1.0.0
// and say why, the row shows [deps], and u refuses. When a newer Auto
// allows Sub 2.0.0, both move together.
func TestUpperLimitHoldsTheMove(t *testing.T) {
	for _, lifted := range []bool{false, true} {
		want := "Auto 1.0.0, Sub 1.0.0"
		if lifted {
			want = "Auto 2.0.0, Sub 2.0.0"
		}
		t.Run(map[bool]string{false: "capped", true: "lifted"}[lifted]+"/update --all", func(t *testing.T) {
			root := linkedCLIRoot(t, limitFiles(), limitFeed(lifted))
			code, stdout, stderr := runHermetic(t, "update", "--all", "--project", root)
			if code != ExitSuccess {
				t.Fatalf("code=%d\nstdout=%s\nstderr=%s", code, stdout, stderr)
			}
			if got := limitVersionsIn(t, root); got != want {
				t.Fatalf("%s, want %s\nstdout=%s\nstderr=%s", got, want, stdout, stderr)
			}
			if !lifted && !strings.Contains(stdout+stderr, "Sub left unchanged in T.csproj: Auto 1.0.0 allows Sub < 2.0.0 only (T.csproj)") {
				t.Fatalf("no reason\nstdout=%s\nstderr=%s", stdout, stderr)
			}
		})
		t.Run(map[bool]string{false: "capped", true: "lifted"}[lifted]+"/ctrl+u", func(t *testing.T) {
			m, messages, root := newActionTestAppFiles(t, limitFiles(), limitFeed(lifted))
			m.selectProjectByKey("")
			m.rebuildPackageRows()
			m.focus = focusPackages
			if !lifted {
				m.selectPackageByName("Sub")
				row := selectedRow(m)
				if !strings.Contains(availableVersionText(row), "2.0.0 [deps]") {
					t.Fatalf("available %q", availableVersionText(row))
				}
				detail := text.Strip(m.renderEcoDetail(row))
				if !strings.Contains(detail, "Auto 1.0.0 allows Sub < 2.0.0 only") {
					t.Fatalf("detail: %s", detail)
				}
				if cmd := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"})); cmd != nil || m.ctx.Saving {
					t.Fatal("u went ahead")
				}
				if !m.ctx.StatusIsErr || !strings.Contains(m.ctx.StatusLine, "Auto 1.0.0 allows Sub < 2.0.0 only (T.csproj)") {
					t.Fatalf("status %q", m.ctx.StatusLine)
				}
			}
			m.HandleEvent(ctrl('u'))
			executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'})))
			finishActionReload(t, m, messages)
			if got := limitVersionsIn(t, root); got != want {
				t.Fatalf("%s, want %s; status %q", got, want, m.ctx.StatusLine)
			}
		})
	}
}

// limitRefFiles split limitFiles across a ProjectReference: in the T1
// layout T has Sub and references L, which has Auto (NuGet's NU1608 in
// T); in the T2 layout T has Auto and references L, which has Sub
// (NU1107 in T).
func limitRefFiles(layout string) map[string]string {
	project := func(pkg, ref string) string {
		items := `<PackageReference Include="` + pkg + `" Version="1.0.0" />`
		if ref != "" {
			items += `<ProjectReference Include="` + ref + `" />`
		}
		return "<Project Sdk=\"Microsoft.NET.Sdk\">\n  <PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>\n  <ItemGroup>" + items + "</ItemGroup>\n</Project>\n"
	}
	top, below := "Sub", "Auto"
	if layout == "T2" {
		top, below = "Auto", "Sub"
	}
	return map[string]string{
		"T/T.csproj": project(top, "../L/L.csproj"),
		"L/L.csproj": project(below, ""),
	}
}

func limitRefVersionsIn(t *testing.T, root string) string {
	t.Helper()
	var out []string
	for _, name := range []string{"L", "T"} {
		for _, m := range limitVersions.FindAllStringSubmatch(readFile(t, filepath.Join(root, name, name+".csproj")), -1) {
			out = append(out, name+" "+m[1]+" "+m[2])
		}
	}
	return strings.Join(out, ", ")
}

// A cap that reaches a project only through a ProjectReference holds the
// move as one in the project itself does, in both directions: the
// project that would move Sub is told which project's Auto caps it, in
// update --all, the row's [deps] tag and detail, u's refusal, and Ctrl+U.
func TestUpperLimitThroughAProjectReference(t *testing.T) {
	for _, layout := range []string{"T1", "T2"} {
		mover, limiter := "T.csproj", "L.csproj"
		want := "L Auto 1.0.0, T Sub 1.0.0"
		if layout == "T2" {
			mover, limiter = "L.csproj", "T.csproj"
			want = "L Sub 1.0.0, T Auto 1.0.0"
		}
		reason := "Auto 1.0.0 allows Sub < 2.0.0 only (" + limiter + ")"
		t.Run(layout+"/update --all", func(t *testing.T) {
			root := linkedCLIRoot(t, limitRefFiles(layout), limitFeed(false))
			code, stdout, stderr := runHermetic(t, "update", "--all", "--project", root)
			if code != ExitSuccess {
				t.Fatalf("code=%d\nstdout=%s\nstderr=%s", code, stdout, stderr)
			}
			if got := limitRefVersionsIn(t, root); got != want {
				t.Fatalf("%s, want %s\nstdout=%s\nstderr=%s", got, want, stdout, stderr)
			}
			if !strings.Contains(stdout+stderr, "Sub left unchanged in "+mover+": "+reason) {
				t.Fatalf("no reason\nstdout=%s\nstderr=%s", stdout, stderr)
			}
		})
		t.Run(layout+"/ctrl+u", func(t *testing.T) {
			m, messages, root := newActionTestAppFiles(t, limitRefFiles(layout), limitFeed(false))
			m.selectProjectByKey("")
			m.rebuildPackageRows()
			m.focus = focusPackages
			m.selectPackageByName("Sub")
			row := selectedRow(m)
			if !strings.Contains(availableVersionText(row), "2.0.0 [deps]") {
				t.Fatalf("available %q", availableVersionText(row))
			}
			detail := text.Strip(m.renderEcoDetail(row))
			if !strings.Contains(detail, "Auto 1.0.0 allows Sub < 2.0.0 only") || !strings.Contains(detail, limiter) {
				t.Fatalf("detail: %s", detail)
			}
			if cmd := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"})); cmd != nil || m.ctx.Saving {
				t.Fatal("u went ahead")
			}
			if !m.ctx.StatusIsErr || !strings.Contains(m.ctx.StatusLine, reason) {
				t.Fatalf("status %q", m.ctx.StatusLine)
			}
			m.HandleEvent(ctrl('u'))
			executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'})))
			finishActionReload(t, m, messages)
			if got := limitRefVersionsIn(t, root); got != want {
				t.Fatalf("%s, want %s; status %q", got, want, m.ctx.StatusLine)
			}
		})
	}
}
