package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ui/text"
)

// downgradeFeed has packages that need Y: X newer with each version, Deep
// through a package nothing declares, and Only in every version.
var downgradeFeed = []goldenFeedPackage{
	nugetPackage("Y", "1.0.0", "2.1.0", "3.0.0"),
	nugetPackage("X", "1.0.0 Y=[1.0.0,)", "1.5.0 Y=[2.0.0,)", "2.0.0 Y=[3.0.0,)"),
	nugetPackage("Mid", "1.0.0 Y=[3.0.0,)"),
	nugetPackage("Deep", "1.0.0", "2.0.0 Mid=[1.0.0,)"),
	nugetPackage("Only", "1.0.0 Y=[3.0.0,)"),
}

// add leaves a NuGet version that needs a package newer than the project
// declares it, which restore refuses (NU1605), and says why. --version writes
// it with the same reason.
func TestAddLeavesAVersionThatNeedsADeclaredPackageNewer(t *testing.T) {
	const passed = " stops at 1.5.0, not 2.0.0: it needs Y >=3.0.0, declared as 2.1.0 "
	one := func(content string) map[string]string { return map[string]string{"one/one.csproj": content} }
	declared := one(netProject("Y", "2.1.0"))
	reference := shapeProject(`<ItemGroup><PackageReference Include="Y"/></ItemGroup>`)
	for _, tc := range []struct {
		name, pkg string
		files     map[string]string
		args      []string
		want      string // what is written, or empty
		in        string // the file it is written in, when not the project
		says      string // or empty when no reason is given
	}{
		{name: "its own version", pkg: "X", files: declared, want: "1.5.0", says: "X" + passed + "(one.csproj)"},
		{name: "new enough", pkg: "X", files: one(netProject("Y", "3.0.0")), want: "2.0.0"},
		{name: "not declared", pkg: "X", files: one(netProject()), want: "2.0.0"},
		{name: "through a package nothing declares", pkg: "Deep", files: declared, want: "1.0.0",
			says: "Deep stops at 1.0.0, not 2.0.0: it needs Y >=3.0.0, declared as 2.1.0 (one.csproj)"},
		{name: "a central version", pkg: "X", want: "1.5.0", in: "Directory.Packages.props", says: "X" + passed + "(one.csproj)",
			files: map[string]string{"one/one.csproj": reference, "Directory.Packages.props": `<Project>` + testCPMOn + `<ItemGroup><PackageVersion Include="Y" Version="2.1.0"/></ItemGroup></Project>`}},
		{name: "a transitive pin", pkg: "X", want: "1.5.0", in: "Directory.Packages.props", says: "X" + passed + "(Directory.Packages.props)",
			files: map[string]string{"one/one.csproj": netProject(), "Directory.Packages.props": fmt.Sprintf(pinnedCentral, "", `<PackageVersion Include="Y" Version="2.1.0"/>`)}},
		{name: "a central version that pins nothing", pkg: "X", want: "2.0.0", in: "Directory.Packages.props",
			files: map[string]string{"one/one.csproj": netProject(), "Directory.Packages.props": `<Project>` + testCPMOn + `<ItemGroup><PackageVersion Include="Y" Version="2.1.0"/></ItemGroup></Project>`}},
		{name: "a version from a property", pkg: "X", want: "1.5.0", says: "X" + passed + "(one.csproj)",
			files: map[string]string{"one/one.csproj": netProject("Y", "$(V)"), "Directory.Build.props": `<Project><PropertyGroup><V>2.1.0</V></PropertyGroup></Project>`}},
		{name: "several frameworks", pkg: "X", want: "1.5.0", says: "X" + passed + "(one.csproj)",
			files: one(fmt.Sprintf(twoFrameworks, `<ItemGroup><PackageReference Include="Y" Version="2.1.0"/></ItemGroup>`))},
		{name: "a version for each framework", pkg: "X", want: "1.5.0", says: "X" + passed + "(one.csproj)",
			files: one(fmt.Sprintf(twoFrameworks, `<ItemGroup Condition="'$(TargetFramework)' == 'net8.0'"><PackageReference Include="Y" Version="2.1.0"/></ItemGroup><ItemGroup Condition="'$(TargetFramework)' == 'net10.0'"><PackageReference Include="Y" Version="3.0.0"/></ItemGroup>`))},
		{name: "a float below it", pkg: "X", files: one(netProject("Y", "2.*")), want: "1.5.0",
			says: "X stops at 1.5.0, not 2.0.0: it needs Y >=3.0.0, declared as 2.* (one.csproj)"},
		{name: "a float in one minor", pkg: "X", files: one(netProject("Y", "2.1.*")), want: "1.5.0",
			says: "X stops at 1.5.0, not 2.0.0: it needs Y >=3.0.0, declared as 2.1.* (one.csproj)"},
		{name: "a range below it", pkg: "X", files: one(netProject("Y", "[2.0.0,3.0.0)")), want: "1.5.0",
			says: "X stops at 1.5.0, not 2.0.0: it needs Y >=3.0.0, declared as [2.0.0,3.0.0) (one.csproj)"},
		{name: "an open range, which restore takes the lowest of", pkg: "X", files: one(netProject("Y", "[2.0.0,)")), want: "1.5.0",
			says: "X stops at 1.5.0, not 2.0.0: it needs Y >=3.0.0, declared as [2.0.0,) (one.csproj)"},
		{name: "an exact version", pkg: "X", files: one(netProject("Y", "[2.1.0]")), want: "1.5.0",
			says: "X stops at 1.5.0, not 2.0.0: it needs Y >=3.0.0, declared as [2.1.0] (one.csproj)"},
		{name: "a float that reaches it", pkg: "X", files: one(netProject("Y", "3.*")), want: "2.0.0"},
		{name: "a float over every version", pkg: "X", files: one(netProject("Y", "*")), want: "2.0.0"},
		{name: "a range that starts high enough", pkg: "X", files: one(netProject("Y", "(2.1.0,4.0.0)")), want: "2.0.0"},
		{name: "a float, through a package nothing declares", pkg: "Deep", files: one(netProject("Y", "2.*")), want: "1.0.0",
			says: "Deep stops at 1.0.0, not 2.0.0: it needs Y >=3.0.0, declared as 2.* (one.csproj)"},
		{name: "a version named beside a float", pkg: "X", files: one(netProject("Y", "2.*")), args: []string{"--version", "2.0.0"}, want: "2.0.0",
			says: "X 2.0.0: it needs Y >=3.0.0, declared as 2.* (one.csproj); restore may fail"},
		{name: "a project that builds against it", pkg: "X", want: "1.5.0", says: "X" + passed + "(app.csproj)",
			files: map[string]string{"one/one.csproj": netProject(), "app/app.csproj": droppedProject("net8.0", []string{"Y 2.1.0"}, "one")}},
		{name: "another project that reads the file", pkg: "X", args: []string{"--kind", "Directory.Build.props"}, want: "1.5.0", in: "Directory.Build.props", says: "X" + passed + "(two.csproj)",
			files: map[string]string{"one/one.csproj": netProject(), "two/two.csproj": netProject("Y", "2.1.0"), "Directory.Build.props": `<Project></Project>`}},
		{name: "no version fits", pkg: "Only", files: declared,
			says: "edit refused: no version of Only fits; 1.0.0: it needs Y >=3.0.0, declared as 2.1.0 (one.csproj); --version 1.0.0 adds it anyway"},
		{name: "a version named", pkg: "X", files: declared, args: []string{"--version", "2.0.0"}, want: "2.0.0",
			says: "X 2.0.0: it needs Y >=3.0.0, declared as 2.1.0 (one.csproj); restore may fail"},
		{name: "a range named", pkg: "X", files: declared, args: []string{"--version", "[2.0.0,3.0.0)"}, want: "[2.0.0,3.0.0)",
			says: "X [2.0.0,3.0.0): it needs Y >=3.0.0, declared as 2.1.0 (one.csproj); restore may fail"},
		{name: "a named version that fits", pkg: "X", files: declared, args: []string{"--version", "1.5.0"}, want: "1.5.0"},
		{name: "the stable target", pkg: "X", files: declared, args: []string{"--update-target", "stable"}, want: "2.0.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work := bulkCase{file: "one/one.csproj", feeds: oneFeed(downgradeFeed...), files: tc.files}
			work.serve(t)
			root := work.write(t)
			written := filepath.Join(root, filepath.FromSlash("one/one.csproj"))
			if tc.in != "" {
				written = filepath.Join(root, tc.in)
			}
			before := readFile(t, written)
			code, _, stderr := runHermetic(t, append([]string{"add", tc.pkg, "--file", filepath.Join(root, "one", "one.csproj"), "--project", root}, tc.args...)...)
			got, after := versionsIn(t, written), readFile(t, written)
			t.Logf("add exits %d, writes %s, says:\n%s", code, got, stderr)
			if tc.want == "" {
				if code != ExitRefused || after != before {
					t.Errorf("exit %d, want %d and no change:\n%s", code, ExitRefused, after)
				}
			} else if code != ExitSuccess || !slices.Contains(strings.Split(got, ", "), tc.pkg+" "+tc.want) {
				t.Errorf("exit %d, want %s %s:\n%s", code, tc.pkg, tc.want, after)
			}
			if tc.says != "" && strings.Count(stderr, tc.says) != 1 || tc.says == "" && strings.Contains(stderr, "it needs") {
				t.Errorf("add does not say %q once:\n%s", tc.says, stderr)
			}
			if tc.want == "" || len(tc.args) > 0 {
				return
			}
			root = work.write(t)
			g := versionsToAdd(t, root, "one/one.csproj", tc.pkg, "")
			if starts := g.m.ecoPicker.info.Versions[g.m.ecoPicker.cursor].Version; starts != tc.want {
				t.Errorf("/ opens on %s, want %s", starts, tc.want)
			}
		})
	}
}

// Each of several targets is judged by what it declares: they get the version
// that suits them all, and one that no version suits is left out.
func TestAddJudgesEachTargetByItsDeclarations(t *testing.T) {
	for _, tc := range []struct {
		pkg, two, want string
		code           ExitCode
		says           string
	}{
		{"X", "2.1.0", "one: X 1.5.0, Y 3.0.0 | two: X 1.5.0, Y 2.1.0", ExitSuccess, "X stops at 1.5.0, not 2.0.0: it needs Y >=3.0.0, declared as 2.1.0 (two.csproj)"},
		{"Only", "2.1.0", "one: Only 1.0.0, Y 3.0.0 | two: Y 2.1.0", ExitPartial, "no version of Only fits; 1.0.0: it needs Y >=3.0.0, declared as 2.1.0 (two.csproj)"},
	} {
		files := map[string]string{"one/one.csproj": netProject("Y", "3.0.0"), "two/two.csproj": netProject("Y", tc.two)}
		root := linkedCLIRoot(t, files, downgradeFeed)
		code, _, stderr := runHermetic(t, "add", tc.pkg, "--file", filepath.Join(root, "one", "one.csproj"), "--file", filepath.Join(root, "two", "two.csproj"), "--project", root)
		if got := writtenVersions(t, root, files); code != tc.code || got != tc.want || strings.Count(stderr, tc.says) != 1 {
			t.Errorf("add %s: exit %d, wrote %s, want %d, %s and %q:\n%s", tc.pkg, code, got, tc.code, tc.want, tc.says, stderr)
		}
	}
}

// A dependency that cannot be read is said for a version named too, and
// written.
func TestAddSaysWhatItCouldNotCheckOfAVersionNamed(t *testing.T) {
	files := map[string]string{"one/one.csproj": netProject("Y", "2.1.0")}
	root := linkedCLIRoot(t, files, []goldenFeedPackage{downgradeFeed[0], downgradeFeed[3], {id: "Mid", fail: "broken"}})
	code, _, stderr := runHermetic(t, "add", "Deep", "--version", "2.0.0", "--project", root)
	if got := writtenVersions(t, root, files); code != ExitSuccess || got != "one: Deep 2.0.0, Y 2.1.0" || strings.Count(stderr, "could not read Mid to check") != 1 {
		t.Errorf("exit %d, %s:\n%s", code, got, stderr)
	}
}

// / opens on the version that fits, with the reason, and writes a newer one
// picked in the list with a warning.
func TestPickingAVersionThatNeedsADeclaredPackageNewer(t *testing.T) {
	const reason = "2.0.0: it needs Y >=3.0.0, declared as 2.1.0 (one.csproj)"
	files := map[string]string{"one/one.csproj": netProject("Y", "2.1.0")}
	root := linkedCLIRoot(t, files, downgradeFeed)
	g := versionsToAdd(t, root, "one/one.csproj", "X", "")
	frame := strings.Join(strings.Fields(strings.ReplaceAll(text.Strip(g.m.ecoPicker.Render()), "│", " ")), " ")
	if !strings.Contains(frame, reason) {
		t.Errorf("the picker does not say %q:\n%s", reason, frame)
	}
	g.press("up")
	g.press("enter")
	g.settle()
	if g.m.ecoChoice.active { // the section
		g.press("enter")
		g.settle()
	}
	if got := writtenVersions(t, root, files); got != "one: X 2.0.0, Y 2.1.0" {
		t.Errorf("/ wrote %s", got)
	}
	if said := g.m.ctx.StatusLine + g.m.lastWriteNotice; !strings.Contains(said, "X "+reason) {
		t.Errorf("/ says %q", said)
	}
}

// What a float or a range comes to is not known without the package's versions:
// add says so.
func TestAddSaysWhenAFloatCannotBeResolved(t *testing.T) {
	files := map[string]string{"one/one.csproj": netProject("Y", "2.*")}
	for _, tc := range []struct {
		args []string
		code ExitCode
	}{{nil, ExitPartial}, {[]string{"--version", "2.0.0"}, ExitSuccess}} {
		root := linkedCLIRoot(t, files, []goldenFeedPackage{downgradeFeed[1], {id: "Y", fail: "broken"}})
		code, _, stderr := runHermetic(t, append([]string{"add", "X", "--project", root}, tc.args...)...)
		if got := writtenVersions(t, root, files); code != tc.code || got != "one: X 2.0.0, Y 2.*" || strings.Count(stderr, "could not read Y to check") != 1 {
			t.Errorf("%v: exit %d, want %d, %s:\n%s", tc.args, code, tc.code, got, stderr)
		}
	}
}

// update judges a float and a range as add does: without a package it leaves
// the version that needs one newer, and update PACKAGE names the other.
func TestUpdateCountsWhatAFloatComesTo(t *testing.T) {
	for _, tc := range []struct{ y, bulk string }{
		{"2.*", "one: X 1.5.0, Y 2.*"},
		{"[2.0.0,3.0.0)", "one: X 1.5.0, Y [2.1.0,3.0.0)"},
		{"3.*", "one: X 2.0.0, Y 3.*"},
	} {
		files := map[string]string{"one/one.csproj": netProject("X", "1.0.0", "Y", tc.y)}
		root := linkedCLIRoot(t, files, downgradeFeed)
		code, _, stderr := runHermetic(t, "update", "--project", root)
		if got := writtenVersions(t, root, files); code != ExitSuccess || got != tc.bulk {
			t.Errorf("update beside Y %s: exit %d, %s, want %s:\n%s", tc.y, code, got, tc.bulk, stderr)
		}
	}
}
