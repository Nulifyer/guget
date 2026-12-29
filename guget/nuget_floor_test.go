package main

import (
	"path/filepath"
	"strings"
	"testing"

	ui "github.com/nulifyer/guget/internal/ui"
)

// floorFeed: Sink and Deep, through Mid, need Log 4.0.0, and Capper allows Log
// below 4.0.0 only.
var floorFeed = []goldenFeedPackage{
	nugetPackage("Log", "2.0.0", "3.0.0", "4.0.0", "5.0.0"),
	nugetPackage("Sink", "1.0.0 Log=[2.0.0,)", "2.0.0 Log=[4.0.0,)"),
	nugetPackage("Mid", "1.0.0 Log=[4.0.0,)"),
	nugetPackage("Deep", "1.0.0 Mid=[1.0.0,)"),
	nugetPackage("Capper", "1.0.0 Log=[2.0.0,4.0.0)"),
}

// A NuGet version named for add, update or v that restore refuses because of
// another package is written with a warning: one lower than a package needs
// (NU1605), and one above what a package allows where the project makes that
// warning (NU1608) an error. What restore installs is written without a word.
func TestANamedNuGetVersionAnotherPackageRulesOutWarns(t *testing.T) {
	const fails = "; restore may fail"
	one := func(content string) map[string]string { return map[string]string{"one/one.csproj": content} }
	with := func(properties, content string) map[string]string {
		return one(strings.Replace(content, "<PropertyGroup>", "<PropertyGroup>"+properties, 1))
	}
	lib := func(refs ...string) map[string]string {
		return map[string]string{"one/one.csproj": droppedProject("net8.0", []string{"Log 5.0.0"}, "lib"), "lib/lib.csproj": netProject(refs...)}
	}
	const all, sink = "<TreatWarningsAsErrors>true</TreatWarningsAsErrors>", "Log 3.0.0: Sink 2.0.0 allows Log >= 4.0.0 only (one.csproj)" + fails
	const quiet = "<NoWarn>$(NoWarn);NU1605</NoWarn>"
	const cap = "Log 4.0.0: Capper 1.0.0 allows Log < 4.0.0 only (one.csproj)" + fails
	shared := with("<V>5.0.0</V>", shapeProject(`<ItemGroup><PackageReference Include="Log" Version="$(V)"/><PackageReference Include="Sink" Version="2.0.0"/></ItemGroup>`))
	for _, tc := range []struct {
		name, command, version string
		files                  map[string]string
		want                   string // or empty when nothing is said
	}{
		{"add, lower than needed", "add", "3.0.0", one(netProject("Sink", "2.0.0")), sink},
		{"add, a float below it", "add", "3.*", one(netProject("Sink", "2.0.0")), strings.Replace(sink, "3.0.0", "3.*", 1)},
		{"add, as needed", "add", "4.0.0", one(netProject("Sink", "2.0.0")), ""},
		{"add, a package that needs less", "add", "3.0.0", one(netProject("Sink", "1.0.0")), ""},
		{"update, lower than needed", "update", "3.0.0", one(netProject("Sink", "2.0.0", "Log", "5.0.0")), sink},
		{"update, through a package nothing declares", "update", "3.0.0", one(netProject("Deep", "1.0.0", "Log", "5.0.0")), "Log 3.0.0: Deep 1.0.0 allows Log >= 4.0.0 only (one.csproj)" + fails},
		{"update, a property", "update", "3.0.0", shared, sink},
		{"update, as needed", "update", "4.0.0", one(netProject("Sink", "2.0.0", "Log", "5.0.0")), ""},
		{"update, a package of a referenced project", "update", "3.0.0", lib("Sink", "2.0.0"), "Log 3.0.0: Sink 2.0.0 allows Log >= 4.0.0 only (lib.csproj)" + fails},
		{"update, a referenced project's own", "update", "3.0.0", lib("Log", "4.0.0"), "Log 3.0.0: lib/lib.csproj pins Log to 4.0.0" + fails},
		{"update, a project that accepts downgrades", "update", "3.0.0", with(quiet, netProject("Sink", "2.0.0", "Log", "5.0.0")), ""},
		{"update, a reference that accepts them", "update", "3.0.0", one(strings.Replace(netProject("Sink", "2.0.0", "Log", "5.0.0"), `Version="5.0.0"`, `Version="5.0.0" NoWarn="NU1605"`, 1)), ""},
		{"update, a referenced project that accepts them for itself", "update", "3.0.0", map[string]string{
			"one/one.csproj": droppedProject("net8.0", []string{"Log 5.0.0"}, "lib"), "lib/lib.csproj": strings.Replace(netProject("Sink", "2.0.0"), "<PropertyGroup>", "<PropertyGroup>"+quiet, 1)},
			"Log 3.0.0: Sink 2.0.0 allows Log >= 4.0.0 only (lib.csproj)" + fails},
		{"update, a cap of a referenced project's package", "update", "4.0.0", map[string]string{
			"one/one.csproj": strings.Replace(droppedProject("net8.0", []string{"Log 3.0.0"}, "lib"), "<PropertyGroup>", "<PropertyGroup>"+all, 1), "lib/lib.csproj": netProject("Capper", "1.0.0")},
			strings.Replace(cap, "one.csproj", "lib.csproj", 1)},
		{"update, a cap in a project that builds against it", "update", "4.0.0", map[string]string{
			"one/one.csproj": netProject("Log", "3.0.0"), "app/app.csproj": droppedProject("net8.0", []string{"Capper 1.0.0"}, "one")},
			strings.Replace(cap, "one.csproj", "app.csproj", 1)},
		{"add, a cap restore warns of", "add", "4.0.0", one(netProject("Capper", "1.0.0")), ""},
		{"add, a cap that is an error", "add", "4.0.0", with(all, netProject("Capper", "1.0.0")), cap},
		{"update, a cap that is an error", "update", "4.0.0", with("<WarningsAsErrors>$(WarningsAsErrors);NU1608</WarningsAsErrors>", netProject("Capper", "1.0.0", "Log", "3.0.0")), cap},
		{"add, a cap left a warning", "add", "4.0.0", with(all+"<WarningsNotAsErrors>NU1608</WarningsNotAsErrors>", netProject("Capper", "1.0.0")), ""},
		{"add, within the cap", "add", "3.0.0", with(all, netProject("Capper", "1.0.0")), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work := bulkCase{feeds: oneFeed(floorFeed...), files: tc.files}
			work.serve(t)
			root := work.write(t)
			path := filepath.Join(root, "one", "one.csproj")
			code, _, stderr := runHermetic(t, tc.command, "Log", "--version", tc.version, "--file", path, "--project", root)
			var said []string
			for _, line := range strings.Split(stderr, "\n") {
				if strings.Contains(line, "may fail") {
					said = append(said, strings.TrimPrefix(line, "guget: warning: "))
				}
			}
			if got := strings.Join(said, "\n"); code != ExitSuccess || got != tc.want || !strings.Contains(readFile(t, path), `"`+tc.version+`"`) && !strings.Contains(readFile(t, path), "<V>"+tc.version) {
				t.Errorf("exit %d, warns %q, want %q:\n%s\n%s", code, got, tc.want, stderr, readFile(t, path))
			}
			if tc.command != "update" {
				return
			}
			g := newGoldenApp(t, work.write(t), 240, 40)
			g.selectProject("one.csproj")
			g.m.focus = focusPackages
			g.selectPackage("Log")
			g.run(g.m.applyEcoVersion(selectedRow(g.m), tc.version, scopeSelected))
			g.settle()
			if g.m.confirmUpdate.active {
				g.handle(ui.KeyPress(ui.Key{Code: 'y', Text: "y"}))
				g.settle()
			}
			if log := g.m.logPlainText() + g.m.ctx.StatusLine; tc.want != "" && !strings.Contains(log, tc.want) || tc.want == "" && strings.Contains(log, "may fail") {
				t.Errorf("v says:\n%s", log)
			}
		})
	}
}

// A project whose NoWarn lists NU1605 gets a named version that needs a declared
// package newer without a word too, and one without it a warning.
func TestAProjectThatAcceptsDowngradesGetsNoWarningOfOne(t *testing.T) {
	for _, quiet := range []string{"", "<NoWarn>NU1605</NoWarn>"} {
		work := bulkCase{feeds: oneFeed(floorFeed...), files: map[string]string{"one/one.csproj": strings.Replace(netProject("Log", "3.0.0"), "<PropertyGroup>", "<PropertyGroup>"+quiet, 1)}}
		work.serve(t)
		code, _, stderr := runHermetic(t, "add", "Sink", "--version", "2.0.0", "--project", work.write(t))
		if warns := strings.Contains(stderr, "it needs Log >=4.0.0, declared as 3.0.0 (one.csproj); restore may fail"); code != ExitSuccess || warns != (quiet == "") {
			t.Errorf("%q: exit %d: %s", quiet, code, stderr)
		}
	}
}

// add without a version passes over one a declared package caps, with the reason.
func TestAddLeavesANuGetVersionADeclaredPackageCaps(t *testing.T) {
	work := bulkCase{feeds: oneFeed(floorFeed...), files: map[string]string{"one/one.csproj": netProject("Capper", "1.0.0")}}
	work.serve(t)
	root := work.write(t)
	code, _, stderr := runHermetic(t, "add", "Log", "--project", root)
	if want := "Log stops at 3.0.0, not 5.0.0: Capper 1.0.0 allows Log < 4.0.0 only (one.csproj)"; code != ExitSuccess || !strings.Contains(stderr, want) || !strings.Contains(readFile(t, filepath.Join(root, "one", "one.csproj")), `"Log" Version="3.0.0"`) {
		t.Errorf("exit %d: %s", code, stderr)
	}
}
