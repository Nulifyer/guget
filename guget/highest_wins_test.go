package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// highestCase is a version named for a package with something else in the
// project asking for more, in a tool that takes the highest version.
type highestCase struct {
	name, command, version string
	files                  func(files map[string]string)
	file, has              string // what is written, or
	refused                string
	want                   string // the warning, or empty when nothing is said
}

// runHighest runs tc on manifest, one of base's files, from the command line and, for update, as v
// on project in the TUI.
func runHighest(t *testing.T, base, manifest string, tc highestCase, project string) {
	bubble(func(t *testing.T) {
		isolateNuGetUser(t)
		isolateEcosystemHome(t)
		resetEcosystemsAfter(t)
		var c exactCase
		for _, one := range exactCases() {
			if one.name == base {
				c = one
			}
		}
		root := t.TempDir()
		files := c.files(t, root, false)
		tc.files(files)
		write := func() {
			for name, body := range files {
				mustWriteFile(t, filepath.Join(root, filepath.FromSlash(name)), body)
			}
		}
		check := func(by, said string) {
			t.Helper()
			for name, body := range files {
				got := readFile(t, filepath.Join(root, filepath.FromSlash(name)))
				if tc.refused != "" && got != body || tc.refused == "" && name == tc.file && !strings.Contains(got, tc.has) {
					t.Errorf("%s: %s is\n%s", by, name, got)
				}
			}
			for _, part := range []string{tc.want, tc.refused} {
				if !strings.Contains(said, part) {
					t.Errorf("%s: no %q in %s", by, part, said)
				}
			}
			if strings.Count(said, " only ") != strings.Count(tc.want, " only ") || tc.want == "" && (strings.Contains(said, "Gradle installs") || strings.Contains(said, "could not check")) {
				t.Errorf("%s: want only %q in %s", by, tc.want, said)
			}
		}
		write()
		exit := ExitSuccess
		if tc.refused != "" {
			exit = ExitRefused
		}
		code, _, stderr := runHermetic(t, tc.command, c.leaf, "--version", tc.version, "--project", root, "--file", filepath.Join(root, manifest))
		if code != exit {
			t.Errorf("exit %d, want %d: %s", code, exit, stderr)
		}
		check(tc.command, stderr)
		if tc.command != "update" {
			return
		}
		write()
		g := newGoldenApp(t, root, 240, 40)
		g.selectProject(project)
		g.m.focus = focusPackages
		g.selectPackage(c.leaf)
		g.run(g.m.applyEcoVersion(selectedRow(g.m), tc.version, scopeSelected))
		g.settle()
		check("v", g.m.ctx.StatusLine)
	})(t)
}

// A Go version named below what another module needs is written with a warning
// that names the module and the version go raises it to: go build refuses the
// go.mod until then.
func TestANamedGoVersionBelowWhatAnotherModuleNeedsWarns(t *testing.T) {
	const want = "example.com/leaf v1.1.0: example.com/lib v1.0.0 allows example.com/leaf >= v1.2.0 only (go.mod); go refuses go.mod until a restore raises it to v1.2.0"
	require := func(lines string) func(map[string]string) {
		return func(files map[string]string) { files["go.mod"] += lines }
	}
	const direct = "require example.com/leaf v1.3.0\n"
	for _, tc := range []highestCase{
		{"add", "add", "v1.1.0", require(""), "go.mod", "example.com/leaf v1.1.0", "", want},
		{"add, as needed", "add", "v1.2.0", require(""), "go.mod", "example.com/leaf v1.2.0", "", ""},
		{"update", "update", "v1.1.0", require(direct), "go.mod", "example.com/leaf v1.1.0", "", want},
		{"update, an indirect line", "update", "v1.1.0", require("require example.com/leaf v1.3.0 // indirect\n"), "go.mod", "example.com/leaf v1.1.0", "", want},
		{"update, as needed", "update", "v1.2.0", require(direct), "go.mod", "example.com/leaf v1.2.0", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) { runHighest(t, "go", "go.mod", tc, "example.com/app") })
	}
}

// A Gradle version named below what another module needs is written with a
// warning that names the module and the version Gradle installs. A constraint is
// refused instead, since it would do nothing, also one that the root script
// gives its subprojects.
func TestANamedGradleVersionBelowWhatAnotherModuleNeeds(t *testing.T) {
	const (
		lib     = "implementation 'com.example:lib:1.0.0'\n"
		leaf    = "implementation 'com.example:leaf:2.0.0'"
		lowered = "implementation 'com.example:leaf:1.1.0'"
		warns   = "com.example:leaf 1.1.0: com.example:lib 1.0.0 allows com.example:leaf >= 1.2.0 only (build.gradle); Gradle installs 1.2.0"
		refuses = " in core: com.example:lib 1.0.0 needs com.example:leaf 1.2.0, and the highest version asked for wins"
	)
	declared := func(line string) func(map[string]string) {
		return func(files map[string]string) {
			files["build.gradle"] = strings.Replace(files["build.gradle"], lib, lib+"    "+line+"\n", 1)
		}
	}
	// given has a root script's block give line to core, which has lib, and to
	// more projects with the dependencies named.
	given := func(block, line string, more map[string]string) func(map[string]string) {
		return func(files map[string]string) {
			repositories := files["build.gradle"][strings.Index(files["build.gradle"], "repositories"):strings.Index(files["build.gradle"], "dependencies")]
			files["build.gradle"] = repositories + block + " {\n    apply plugin: 'java'\n" + repositories + "    dependencies {\n        " + line + "\n    }\n}\n"
			files["core/build.gradle"] = "dependencies {\n    " + lib + "}\n"
			files["settings.gradle"] += "include 'core'\n"
			for name, dependency := range more {
				files[name+"/build.gradle"] = "dependencies {\n    " + dependency + "\n}\n"
				files["settings.gradle"] += "include '" + name + "'\n"
			}
		}
	}
	constraint := func(line string) string { return "constraints { " + line + " }" }
	inCore := strings.Replace(warns, "(build.gradle)", "in core", 1)
	for _, tc := range []highestCase{
		{"add", "add", "1.1.0", declared(""), "build.gradle", lowered, "", warns},
		{"update", "update", "1.1.0", declared(leaf), "build.gradle", lowered, "", warns},
		{"update, as needed", "update", "1.2.0", declared(leaf), "build.gradle", "leaf:1.2.0'", "", ""},
		{"update, a compile-only one", "update", "1.1.0", declared("compileOnly 'com.example:leaf:2.0.0'"), "build.gradle", "leaf:1.1.0'", "", ""},
		{"update, given to subprojects", "update", "1.1.0", given("subprojects", leaf, nil), "build.gradle", lowered, "", inCore},
		{"update, a constraint for subprojects", "update", "1.1.0", given("subprojects", constraint(leaf), nil), "", "", refuses, ""},
		{"update, a constraint for allprojects", "update", "1.1.0", given("allprojects", constraint(leaf), nil), "", "", refuses, ""},
		{"update, a constraint one subproject takes", "update", "1.1.0", given("subprojects", constraint(leaf), map[string]string{"web": "implementation 'com.example:leaf'"}), "build.gradle", lowered, "", inCore},
		{"update, a linked project's own", "update", "1.1.0", func(files map[string]string) {
			declared("implementation project(':core')\n    " + leaf)(files)
			files["build.gradle"] = strings.Replace(files["build.gradle"], lib, "", 1)
			files["settings.gradle"] += "include 'core'\n"
			files["core/build.gradle"] = strings.Replace(files["build.gradle"], "implementation project(':core')\n    "+leaf, "implementation 'com.example:leaf:1.2.0'", 1)
		}, "build.gradle", lowered, "", "core/build.gradle pins com.example:leaf to 1.2.0; Gradle installs 1.2.0"},
	} {
		t.Run(tc.name, func(t *testing.T) { runHighest(t, "gradle", "build.gradle", tc, "app") })
	}
}

// Gradle installs a strict version even below what another module needs, so
// nothing is said.
func TestAStrictGradleVersionBelowWhatAnotherModuleNeedsGetsNoWarning(t *testing.T) {
	isolateEcosystemHome(t)
	resetEcosystemsAfter(t)
	root := t.TempDir()
	files := exactJava("build.gradle")(t, root, false)
	files["build.gradle"] = strings.Replace(files["build.gradle"], "lib:1.0.0'\n", "lib:1.0.0'\n    implementation 'com.example:leaf:2.0.0!!'\n", 1)
	for name, body := range files {
		mustWriteFile(t, filepath.Join(root, name), body)
	}
	code, _, stderr := runHermetic(t, "update", "com.example:leaf", "--version", "1.1.0", "--include-pinned", "--project", root)
	if got := readFile(t, filepath.Join(root, "build.gradle")); code != ExitSuccess || !strings.Contains(got, "leaf:1.1.0!!'") || strings.Contains(stderr, "warning") {
		t.Errorf("exit %d: %s\n%s", code, stderr, got)
	}
}
