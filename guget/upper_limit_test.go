package main

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	ui "github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// limitFeed is Bitwarden's AutoFixture.AutoNSubstitute in small: Auto
// 1.0.0 allows Sub < 2.0.0 only. With lifted, Auto 2.0.0 allows Sub 2.x.
// With between, Sub 1.5.0 is listed too, the newest version Auto 1.0.0
// allows.
func limitFeed(lifted, between bool) []goldenFeedPackage {
	auto := goldenFeedPackage{id: "Auto", versions: []goldenFeedVersion{
		{version: "1.0.0", frameworks: []string{"net8.0"}, deps: map[string]string{"Sub": "[1.0.0, 2.0.0)"}},
	}}
	if lifted {
		auto.versions = append(auto.versions, goldenFeedVersion{version: "2.0.0", frameworks: []string{"net8.0"}, deps: map[string]string{"Sub": "[2.0.0, 3.0.0)"}})
	}
	sub := goldenFeedPackage{id: "Sub", versions: []goldenFeedVersion{
		{version: "1.0.0", frameworks: []string{"net8.0"}},
		{version: "2.0.0", frameworks: []string{"net8.0"}},
	}}
	if between {
		sub.versions = append(sub.versions, goldenFeedVersion{version: "1.5.0", frameworks: []string{"net8.0"}})
	}
	return []goldenFeedPackage{auto, sub}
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

// limitCase is one feed for the upper-limit tests and what an update
// writes on it: want, the files' versions, and u's target, empty when u
// has nothing below the limit.
type limitCase struct {
	name            string
	lifted, between bool
	want, u         string
}

var limitCases = []limitCase{
	{"capped", false, true, "Auto 1.0.0, Sub 1.5.0", "1.5.0"},
	{"nothing fits", false, false, "Auto 1.0.0, Sub 1.0.0", ""},
	{"lifted", true, true, "Auto 2.0.0, Sub 2.0.0", ""},
}

// An installed package whose dependency range has an upper limit no
// version of it lifts stops an update below the limit, as a pin's range
// does: Auto 1.0.0 allows Sub < 2.0.0 only, so list --outdated, the row,
// u, Ctrl+U and update --all take Sub to 1.5.0, the newest version it
// allows, and say why it stops there; a second update changes nothing.
// When nothing below the limit is newer, Sub stays and is not outdated.
// When a newer Auto allows Sub 2.0.0, both move together.
func TestUpperLimitStopsTheMoveBelowIt(t *testing.T) {
	for _, tc := range limitCases {
		t.Run(tc.name+"/update --all", func(t *testing.T) {
			root := linkedCLIRoot(t, limitFiles(), limitFeed(tc.lifted, tc.between))
			if !tc.lifted {
				target, limit := "", ""
				_, stdout, _ := runHermetic(t, "list", "--outdated", "--project", root, "--format", "json")
				for _, row := range decodeList(t, stdout).Packages {
					if row.Package == "Sub" {
						target, limit = *row.UpdateTarget, *row.UpdateTargetLimit
					}
				}
				if target != tc.u || tc.u != "" && limit != "dependency" {
					t.Fatalf("list --outdated: Sub to %q (limit %q), want %q", target, limit, tc.u)
				}
			}
			for run := 1; run <= 2; run++ {
				code, stdout, stderr := runHermetic(t, "update", "--all", "--project", root)
				if code != ExitSuccess {
					t.Fatalf("run %d: code=%d\nstdout=%s\nstderr=%s", run, code, stdout, stderr)
				}
				if got := limitVersionsIn(t, root); got != tc.want {
					t.Fatalf("run %d: %s, want %s\nstdout=%s\nstderr=%s", run, got, tc.want, stdout, stderr)
				}
				if run == 2 && !strings.Contains(stderr, "no outdated packages") {
					t.Fatalf("second run changed something\nstdout=%s\nstderr=%s", stdout, stderr)
				}
				// The run says what the limit passed over, once.
				stops := "Sub stops at 1.5.0 in T.csproj, not 2.0.0: Auto 1.0.0 allows Sub < 2.0.0 only (T.csproj)"
				if want := run == 1 && !tc.lifted && tc.u != ""; strings.Count(stderr, stops) != map[bool]int{true: 1}[want] || !want && strings.Contains(stderr, "stops at") {
					t.Fatalf("run %d: note %q shown %d times\nstderr=%s", run, stops, strings.Count(stderr, stops), stderr)
				}
			}
		})
		t.Run(tc.name+"/u", func(t *testing.T) {
			m, messages, root := newActionTestAppFiles(t, limitFiles(), limitFeed(tc.lifted, tc.between))
			m.selectProjectByKey("")
			m.rebuildPackageRows()
			m.focus = focusPackages
			m.selectPackageByName("Sub")
			row := selectedRow(m)
			if tc.lifted {
				if !strings.Contains(availableVersionText(row), "2.0.0 [deps]") {
					t.Fatalf("available %q", availableVersionText(row))
				}
				return
			}
			available := "1.5.0 (2.0.0)"
			if tc.u == "" {
				available = "(2.0.0)"
			}
			if got := availableVersionText(row); got != available {
				t.Fatalf("available %q, want %q", got, available)
			}
			detail := text.Strip(m.renderEcoDetail(row))
			keys := "v 2.0.0 major"
			if tc.u != "" {
				keys = "u 1.5.0 minor v 2.0.0 major"
			}
			if !strings.Contains(detail, "! Auto 1.0.0 allows Sub < 2.0.0") || !strings.Contains(strings.Join(strings.Fields(detail), " "), keys) {
				t.Fatalf("detail lacks %q or the limit: %s", keys, detail)
			}
			cmd := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"}))
			if tc.u == "" {
				if cmd != nil || m.ctx.Saving || !strings.Contains(m.ctx.StatusLine, "Nothing newer that Auto allows; v can update Sub to 2.0.0") {
					t.Fatalf("u: status %q", m.ctx.StatusLine)
				}
				return
			}
			executeActionCmd(t, m, cmd)
			finishActionReload(t, m, messages)
			if got := limitVersionsIn(t, root); got != tc.want {
				t.Fatalf("%s, want %s; status %q", got, tc.want, m.ctx.StatusLine)
			}
		})
		t.Run(tc.name+"/ctrl+u", func(t *testing.T) {
			m, messages, root := newActionTestAppFiles(t, limitFiles(), limitFeed(tc.lifted, tc.between))
			m.selectProjectByKey("")
			m.rebuildPackageRows()
			m.focus = focusPackages
			m.HandleEvent(ctrl('u'))
			executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'})))
			finishActionReload(t, m, messages)
			if got := limitVersionsIn(t, root); got != tc.want {
				t.Fatalf("%s, want %s; status %q", got, tc.want, m.ctx.StatusLine)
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

// A cap that reaches a project only through a ProjectReference stops the
// move as one in the project itself does, in both directions: update
// --all, the row, its detail (which names the project of the limit) and
// Ctrl+U take Sub to 1.5.0, the newest version the referenced or
// referencing project's Auto allows.
func TestUpperLimitThroughAProjectReference(t *testing.T) {
	for _, layout := range []string{"T1", "T2"} {
		limiter := "L/L.csproj"
		want := "L Auto 1.0.0, T Sub 1.5.0"
		if layout == "T2" {
			limiter = "T/T.csproj"
			want = "L Sub 1.5.0, T Auto 1.0.0"
		}
		t.Run(layout+"/update --all", func(t *testing.T) {
			root := linkedCLIRoot(t, limitRefFiles(layout), limitFeed(false, true))
			code, stdout, stderr := runHermetic(t, "update", "--all", "--project", root)
			if code != ExitSuccess {
				t.Fatalf("code=%d\nstdout=%s\nstderr=%s", code, stdout, stderr)
			}
			if got := limitRefVersionsIn(t, root); got != want {
				t.Fatalf("%s, want %s\nstdout=%s\nstderr=%s", got, want, stdout, stderr)
			}
		})
		t.Run(layout+"/ctrl+u", func(t *testing.T) {
			m, messages, root := newActionTestAppFiles(t, limitRefFiles(layout), limitFeed(false, true))
			m.selectProjectByKey("")
			m.rebuildPackageRows()
			m.focus = focusPackages
			m.selectPackageByName("Sub")
			row := selectedRow(m)
			if got := availableVersionText(row); got != "1.5.0 (2.0.0)" {
				t.Fatalf("available %q", got)
			}
			detail := text.Strip(m.renderEcoDetail(row))
			if !strings.Contains(detail, "Auto 1.0.0 allows Sub < 2.0.0") || !strings.Contains(detail, limiter) {
				t.Fatalf("detail: %s", detail)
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

// Ctrl+U stops below a limit no version lifts: Auto 1.0.0 in T allows
// Sub < 2.0.0 only, so Sub goes to 1.5.0 in T, the newest version Auto
// allows, and to 2.0.0 in U, and the log says where it stopped. Under the
// stable policy, whose target ignores the limit, the move waits, worded as
// a limit, not as a package to update first: Sub stays in T, moves in U,
// and the status says "Auto allows Sub < 2.0.0 only"; with Sub in T alone,
// the question's count says the row is capped.
func TestBulkWordsALimitAsALimit(t *testing.T) {
	files := limitFiles()
	files["U/U.csproj"] = `<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>
  <ItemGroup><PackageReference Include="Sub" Version="1.0.0" /></ItemGroup>
</Project>
`
	for _, between := range []bool{true, false} {
		m, messages, root := newActionTestAppFiles(t, files, limitFeed(false, between))
		if !between {
			setRowPolicy(m, UpdateTargetStable)
		}
		m.selectProjectByKey("")
		m.rebuildPackageRows()
		m.focus = focusPackages
		m.HandleEvent(ctrl('u'))
		executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'})))
		finishActionReload(t, m, messages)
		want := map[bool]string{true: "Auto 1.0.0, Sub 1.5.0", false: "Auto 1.0.0, Sub 1.0.0"}[between]
		if got := limitVersionsIn(t, root); got != want {
			t.Fatalf("between %v: T: %s, want %s; status %q\nlog:\n%s", between, got, want, m.ctx.StatusLine, m.logPlainText())
		}
		if got := readFile(t, filepath.Join(root, "U", "U.csproj")); !strings.Contains(got, `Version="2.0.0"`) {
			t.Fatalf("between %v: U:\n%s", between, got)
		}
		executeActionCmd(t, m, m.settleShown())
		all := m.ctx.StatusLine + "\n" + m.logPlainText()
		if between {
			if stops := "Sub stops at 1.5.0 in T.csproj, not 2.0.0: Auto 1.0.0 allows Sub < 2.0.0 only (T.csproj)"; !strings.Contains(all, stops) || strings.Contains(all, "Sub stays in T") {
				t.Fatalf("want %q\nstatus %q\nlog:\n%s", stops, m.ctx.StatusLine, m.logPlainText())
			}
			continue
		}
		if !strings.Contains(all, "Sub (Auto allows Sub < 2.0.0 only)") || strings.Contains(all, "needs Auto first") {
			t.Fatalf("status %q\nlog:\n%s", m.ctx.StatusLine, m.logPlainText())
		}
	}

	m, _, _ := newActionTestAppFiles(t, limitFiles(), limitFeed(false, false))
	setRowPolicy(m, UpdateTargetStable)
	m.selectProjectByKey("")
	m.rebuildPackageRows()
	m.focus = focusPackages
	m.HandleEvent(ctrl('u'))
	if m.confirmShown.active {
		t.Fatalf("asks %q", m.confirmShown.plan.question())
	}
	if !strings.Contains(m.ctx.StatusLine, "1 capped by another package") || strings.Contains(m.ctx.StatusLine, "needs another package first") {
		t.Fatalf("status %q", m.ctx.StatusLine)
	}
}

// The note names the limit that holds after the run. Auto 1.0.0 allows
// Sub < 2.0.0, and Auto 2.0.0 allows Sub < 3.0.0, so update --all moves
// Auto to 2.0.0 and Sub to 2.5.0, not 3.0.0. The note reads Auto 2.0.0's
// limit, not 1.0.0's, which the move to 2.5.0 is already past.
func TestCappedNoteReadsTheLimitAfterTheRun(t *testing.T) {
	packages := []goldenFeedPackage{
		{id: "Auto", versions: []goldenFeedVersion{
			{version: "1.0.0", frameworks: []string{"net8.0"}, deps: map[string]string{"Sub": "[1.0.0, 2.0.0)"}},
			{version: "2.0.0", frameworks: []string{"net8.0"}, deps: map[string]string{"Sub": "[2.0.0, 3.0.0)"}},
		}},
		{id: "Sub", versions: []goldenFeedVersion{
			{version: "1.0.0", frameworks: []string{"net8.0"}},
			{version: "2.5.0", frameworks: []string{"net8.0"}},
			{version: "3.0.0", frameworks: []string{"net8.0"}},
		}},
	}
	root := linkedCLIRoot(t, limitFiles(), packages)
	code, stdout, stderr := runHermetic(t, "update", "--all", "--project", root)
	if code != ExitSuccess {
		t.Fatalf("code=%d\nstdout=%s\nstderr=%s", code, stdout, stderr)
	}
	if got := limitVersionsIn(t, root); got != "Auto 2.0.0, Sub 2.5.0" {
		t.Fatalf("versions %s\nstderr=%s", got, stderr)
	}
	want := "Sub stops at 2.5.0 in T.csproj, not 3.0.0: Auto 2.0.0 allows Sub < 3.0.0 only (T.csproj)"
	if strings.Count(stderr, want) != 1 || strings.Count(stderr, "stops at") != 1 {
		t.Fatalf("want one note %q\nstderr=%s", want, stderr)
	}
}

// update --all reads each package's metadata for the limits once: its
// nested updates take the packages that may cap them from the outer run
// instead of fetching them again. Auto is current, so only the outer
// run reads it; Sub, X and Y each get a nested update.
func TestUpdateAllReadsLimitMetadataOnce(t *testing.T) {
	isolateNuGetUser(t)
	packages := append(limitFeed(false, true),
		goldenFeedPackage{id: "X", versions: []goldenFeedVersion{{version: "1.0.0", frameworks: []string{"net8.0"}}, {version: "2.0.0", frameworks: []string{"net8.0"}}}},
		goldenFeedPackage{id: "Y", versions: []goldenFeedVersion{{version: "1.0.0", frameworks: []string{"net8.0"}}, {version: "2.0.0", frameworks: []string{"net8.0"}}}},
	)
	feed := newGoldenFeed(t, packages, false)
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "T", "T.csproj"), `<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>
  <ItemGroup>
    <PackageReference Include="Auto" Version="1.0.0" />
    <PackageReference Include="Sub" Version="1.0.0" />
    <PackageReference Include="X" Version="1.0.0" />
    <PackageReference Include="Y" Version="1.0.0" />
  </ItemGroup>
</Project>
`)
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+feed.indexURL()+`"/></packageSources></configuration>`)
	code, stdout, stderr := runHermetic(t, "update", "--all", "--project", root)
	if code != ExitSuccess {
		t.Fatalf("code=%d\nstdout=%s\nstderr=%s", code, stdout, stderr)
	}
	if got := limitVersionsIn(t, root); got != "Auto 1.0.0, Sub 1.5.0" {
		t.Fatalf("versions %s\nstderr=%s", got, stderr)
	}
	if got := feed.registrationReadsOf("Auto"); got != 1 {
		t.Fatalf("Auto's metadata read %d times, want 1", got)
	}
}

// update PACKAGE says what a limit passed over, as update without
// PACKAGE does, whether it names every project or one: on stderr once,
// and in the JSON warnings.
func TestUpdatePackageNotesTheLimit(t *testing.T) {
	stops := "Sub stops at 1.5.0 in T.csproj, not 2.0.0: Auto 1.0.0 allows Sub < 2.0.0 only (T.csproj)"
	for _, scope := range [][]string{{"--all"}, {"--file", "T/T.csproj"}} {
		t.Run(strings.Join(scope, " "), func(t *testing.T) {
			root := linkedCLIRoot(t, limitFiles(), limitFeed(false, true))
			argv := append(append([]string{"update", "Sub"}, scope...), "--project", root)
			if scope[0] == "--file" {
				argv[3] = filepath.Join(root, "T", "T.csproj")
			}
			code, stdout, stderr := runHermetic(t, append(argv, "--dry-run")...)
			if code != ExitSuccess || strings.Count(stderr, stops) != 1 {
				t.Fatalf("code=%d; want one note %q\nstdout=%s\nstderr=%s", code, stops, stdout, stderr)
			}
			code, stdout, stderr = runHermetic(t, append(argv, "--format", "json")...)
			if code != ExitSuccess {
				t.Fatalf("code=%d\nstdout=%s\nstderr=%s", code, stdout, stderr)
			}
			if got := limitVersionsIn(t, root); got != "Auto 1.0.0, Sub 1.5.0" {
				t.Fatalf("versions %s\nstderr=%s", got, stderr)
			}
			if doc := decodePlan(t, stdout); !slices.Contains(doc.Warnings, stops) {
				t.Fatalf("warnings %q", doc.Warnings)
			}
			// Nothing left to stop: no note.
			_, _, stderr = runHermetic(t, argv...)
			if strings.Contains(stderr, "stops at") {
				t.Fatalf("second run: %s", stderr)
			}
		})
	}
}

// add stops below a limit as update does: Auto 1.0.0 in T allows Sub <
// 2.0.0 only, so add Sub writes 1.5.0, the newest version Auto allows,
// and says why; --version writes 2.0.0. When nothing below the limit is
// listed, add is refused with the reason and the version that gets past it.
func TestAddStopsBelowALimit(t *testing.T) {
	files := map[string]string{"T/T.csproj": `<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>
  <ItemGroup>
    <PackageReference Include="Auto" Version="1.0.0" />
  </ItemGroup>
</Project>
`}
	reason := "Auto 1.0.0 allows Sub < 2.0.0 only (T.csproj)"
	root := linkedCLIRoot(t, files, limitFeed(false, true))
	add := []string{"add", "Sub", "--project", root, "--file", filepath.Join(root, "T", "T.csproj")}
	code, stdout, stderr := runHermetic(t, append(add, "--dry-run", "--version", "2.0.0")...)
	if code != ExitSuccess || !strings.Contains(stdout, "2.0.0") || strings.Contains(stderr, "stops at") {
		t.Fatalf("--version: code=%d\nstdout=%s\nstderr=%s", code, stdout, stderr)
	}
	code, stdout, stderr = runHermetic(t, append(add, "--format", "json")...)
	if code != ExitSuccess {
		t.Fatalf("code=%d\nstdout=%s\nstderr=%s", code, stdout, stderr)
	}
	if got := limitVersionsIn(t, root); got != "Auto 1.0.0, Sub 1.5.0" {
		t.Fatalf("versions %s\nstderr=%s", got, stderr)
	}
	note := "Sub stops at 1.5.0, not 2.0.0: " + reason
	if !strings.Contains(stderr, note) || !slices.Contains(decodePlan(t, stdout).Warnings, note) {
		t.Fatalf("want note %q\nstdout=%s\nstderr=%s", note, stdout, stderr)
	}

	only2 := limitFeed(false, false)
	only2[1].versions = only2[1].versions[1:] // Sub 2.0.0 alone
	root = linkedCLIRoot(t, files, only2)
	code, stdout, stderr = runHermetic(t, "add", "Sub", "--project", root, "--file", filepath.Join(root, "T", "T.csproj"))
	if code != ExitRefused || !strings.Contains(stderr, reason+"; --version 2.0.0 adds it anyway") {
		t.Fatalf("nothing allowed: code=%d\nstdout=%s\nstderr=%s", code, stdout, stderr)
	}
}

// update PACKAGE asks for the installed package whose range keeps the new
// version out, when a newer version of it allows it: Auto 1.0.0 allows Sub
// < 2.0.0 only, and Auto 2.0.0 allows Sub 2.x. u asks the same.
func TestUpdatePackageAsksForThePackageThatLimitsIt(t *testing.T) {
	const before, after = "Auto 1.0.0, Sub 1.0.0", "Auto 2.0.0, Sub 2.0.0"
	t.Run("u", func(t *testing.T) {
		m, _, _ := newActionTestAppFiles(t, limitFiles(), limitFeed(true, false))
		m.selectPackageByName("Sub")
		executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"})))
		if asked := askedNeeded(m); asked != "Auto 1.0.0 → 2.0.0" {
			t.Fatalf("asks %q, status %q", asked, m.ctx.StatusLine)
		}
	})
	for _, tc := range []struct {
		name string
		args []string
		code ExitCode
		want string
	}{
		{"refused", []string{"--all"}, ExitRefused, before},
		{"one project", []string{"--file", "T/T.csproj"}, ExitRefused, before},
		{"flag", []string{"--all", "--include-needed"}, ExitSuccess, after},
		{"dry run", []string{"--all", "--dry-run"}, ExitSuccess, before},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := linkedCLIRoot(t, limitFiles(), limitFeed(true, false))
			code, stdout, stderr := runHermetic(t, append([]string{"update", "Sub", "--project", root, "--format", "json"}, tc.args...)...)
			if got := limitVersionsIn(t, root); code != tc.code || got != tc.want {
				t.Fatalf("code %d, versions %s, want %d, %s\n%s", code, got, tc.code, tc.want, stderr)
			}
			var doc neededDoc
			if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
				t.Fatal(err)
			}
			if got := neededText(doc.AlsoUpdates); got != "Auto 1.0.0 > 2.0.0" {
				t.Errorf("alsoUpdates %q", got)
			}
		})
	}
	// The package that limits it can be a linked project's. --file changes
	// the project named only.
	for _, tc := range []struct {
		name string
		args []string
		code ExitCode
		want string
	}{
		{"linked refused", []string{"--all"}, ExitRefused, "L Auto 1.0.0, T Sub 1.0.0"},
		{"linked flag", []string{"--all", "--include-needed"}, ExitSuccess, "L Auto 2.0.0, T Sub 2.0.0"},
		{"linked one project", []string{"--file", "T/T.csproj"}, ExitSuccess, "L Auto 1.0.0, T Sub 2.0.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := linkedCLIRoot(t, limitRefFiles("T1"), limitFeed(true, false))
			code, _, stderr := runHermetic(t, append([]string{"update", "Sub", "--project", root}, tc.args...)...)
			if got := limitRefVersionsIn(t, root); code != tc.code || got != tc.want {
				t.Fatalf("code %d, versions %s, want %d, %s\n%s", code, got, tc.code, tc.want, stderr)
			}
		})
	}
}
