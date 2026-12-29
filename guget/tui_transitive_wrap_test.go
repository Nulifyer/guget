package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/remediation"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// In a narrow T overlay, why a fix cannot be made and the notes wrap
// whole; a line that must stay one line ends in "…" where it is cut.
func TestTransitiveReportWrapsReasonsAndMarksCuts(t *testing.T) {
	initTheme("auto-dark", false)
	refused := "the lockfile pins the parent and the package manager cannot move it without a manifest edit"
	note := "the resolved graph does not say what requires very.long.package.name, so no parent update can be planned"
	r := ecoTransitiveReport{assessed: 3, findings: []ecoTransitiveFinding{{
		name: "very.long.package.name.that.goes.on.and.on", version: "1.2.3", severity: "high",
		paths: []string{"app → parent.package.with.a.long.name 2.0.0 → very.long.package.name.that.goes.on.and.on 1.2.3"},
		steps: []remediation.Step{{Fix: remediation.Fix{Kind: ecosystem.FixLockMove, Package: "very.long.package.name", From: "1.2.3", To: "1.2.4"}, Refused: refused}},
		notes: []string{note},
	}}}
	const width = 50
	out := text.Strip(strings.Join(transitiveFindingLines(r.findings[0], "guget update very.long.package.name --file src/app/package.json", "", width), "\n") + "\n")
	for i, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		if w := text.StringWidth(line); w > width {
			t.Errorf("line %d is %d wide: %q", i, w, line)
		}
	}
	flat := strings.Join(strings.Fields(out), " ")
	for _, whole := range []string{refused, note} {
		if !strings.Contains(flat, whole) {
			t.Errorf("%q was cut:\n%s", whole, out)
		}
	}
	if !strings.Contains(out, "via app → parent") || !strings.Contains(out, "…\n") {
		t.Errorf("the cut path does not end in …:\n%s", out)
	}
}

// The fix u applies is marked with the key, then the command that does the
// same: it names its project, so it runs as printed from the workspace's
// folder. Where the command does not fit whole, the key stands alone.
func TestTransitiveFixCommandRunsAsPrinted(t *testing.T) {
	initTheme("auto-dark", false)
	feed := nugetFixFeed(t)
	root, app := nugetFixWorkspace(t, feed.indexURL(), false, false)
	r := ecoTransitiveReport{assessed: 1, findings: []ecoTransitiveFinding{{
		name: "Leaf", version: "1.0.0", severity: "high",
		steps: []remediation.Step{{Fix: remediation.Fix{Kind: ecosystem.FixOverride, Package: "Leaf", From: "1.0.0", To: "1.2.0"},
			Changes: []edit.Change{{Path: app}}}},
	}}}
	const command = "guget update Leaf --file App/App.csproj"
	if out := text.Strip(strings.Join(transitiveFindingLines(r.findings[0], command, "", 140), "\n")); !strings.Contains(out, "1.2.0  ← u fixes · "+command) {
		t.Fatalf("140 columns:\n%s", out)
	}
	narrow := text.Strip(strings.Join(transitiveFindingLines(r.findings[0], command, "", 40), "\n"))
	for i, line := range strings.Split(strings.TrimRight(narrow, "\n"), "\n") {
		if w := text.StringWidth(line); w > 40 {
			t.Errorf("line %d is %d wide: %q", i, w, line)
		}
	}
	if !strings.Contains(narrow, "← u fixes") || strings.Contains(narrow, "guget") {
		t.Errorf("40 columns lack the key or cut the command:\n%s", narrow)
	}

	// From the workspace's folder, the command does what T says.
	t.Chdir(root)
	args := strings.Fields(strings.TrimPrefix(command, "guget "))
	code, stdout, stderr := runHermetic(t, append(args, "--dry-run", "--format", "json")...)
	if doc := decodePlan(t, stdout); code != ExitSuccess || len(doc.Fixes) != 1 || doc.Fixes[0].To != "1.2.0" {
		t.Fatalf("%v: code=%d stderr=%s", args, code, stderr)
	}
}

// A fix that would change a central version every project using it shares
// is the update to make in the central file, in TUI terms, not the CLI's
// add refusal; the CLI's own refusal no longer asks to repeat an add
// nobody made.
func TestTransitiveFixOfASharedCentralVersionNamesTheUpdate(t *testing.T) {
	initTheme("auto-dark", false)
	noDotnet(t)
	feed := nugetFixFeed(t)
	root, app := nugetFixWorkspace(t, feed.indexURL(), true, false)
	// Another project references Leaf, so the central file versions it.
	mustWriteFile(t, filepath.Join(root, "Directory.Packages.props"), `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup>`+
		`<ItemGroup><PackageVersion Include="Top" Version="1.0.0" /><PackageVersion Include="Leaf" Version="1.0.0" /></ItemGroup></Project>`)
	writeCLIProject(t, root, "Other", `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="Leaf" /></ItemGroup></Project>`)
	g := newGoldenApp(t, root, 140, 40)
	g.selectProject("App.csproj")
	g.press("T")
	out := fixText(g.m.depTree.gv, 130)
	if want := "1. update Leaf to 1.2.0 in Directory.Packages.props (u or v on its row)"; !strings.Contains(out, want) {
		t.Fatalf("T lacks %q:\n%s", want, out)
	}
	if strings.Contains(out, "repeat the add") || strings.Contains(out, "--all --project") {
		t.Fatalf("T shows the CLI's refusal:\n%s", out)
	}
	_, _, stderr := runHermetic(t, "update", "Leaf", "--project", root, "--file", app, "--dry-run")
	if !strings.Contains(stderr, "guget update Leaf --version 1.2.0 --all --project") || strings.Contains(stderr, "repeat the add") {
		t.Fatalf("CLI refusal:\n%s", stderr)
	}
}
