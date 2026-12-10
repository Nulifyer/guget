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
