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

// runHighest runs tc on manifest, one of base's files, from the command line and, on project in
// the TUI, as / or v.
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
			if strings.Count(said, " only ") != strings.Count(tc.want, " only ") || tc.want == "" && (strings.Contains(said, "Gradle installs") || strings.Contains(said, " gets ") || strings.Contains(said, "builds with") || strings.Contains(said, "could not check")) {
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
		write()
		g := newGoldenApp(t, root, 240, 40)
		g.selectProject(project)
		if tc.command == "add" {
			g.run(g.m.addEcoPackage(c.leaf, tc.version, "", []*ecoProject{g.m.selectedEco()}))
			g.settle()
			check("/", g.m.ctx.StatusLine)
			return
		}
		g.m.focus = focusPackages
		g.selectPackage(c.leaf)
		g.run(g.m.applyEcoVersion(selectedRow(g.m), tc.version, scopeSelected))
		g.settle()
		check("v", g.m.ctx.StatusLine)
	})(t)
}

// A Go version named below what another module needs is raised to the version
// go accepts, with a warning that names the module, or refused when that leaves
// nothing to write. In a workspace, one below what another member needs is
// written as named, since go accepts it, with the version builds use.
func TestANamedGoVersionBelowWhatAnotherModuleNeeds(t *testing.T) {
	const (
		direct   = "require example.com/leaf v1.3.0\n"
		indirect = "require example.com/leaf v1.3.0 // indirect\n"
		raised   = "example.com/leaf v1.1.0 (go.mod): example.com/lib v1.0.0 needs v1.2.0, so go.mod gets v1.2.0"
		inM      = "example.com/leaf v1.1.0 (m/go.mod): example.com/lib v1.0.0 needs v1.2.0, so go.mod gets v1.2.0"
		needs    = "example.com/leaf v1.1.0: example.com/lib v1.0.0 needs v1.2.0, which "
		has      = "example.com/leaf v1.2.0"
	)
	require := func(lines string) func(map[string]string) {
		return func(files map[string]string) { files["go.mod"] += lines }
	}
	// member moves the project to m, with lines in place of lib when alone, and
	// has n, which other makes.
	member := func(alone bool, lines, other string) func(map[string]string) {
		return func(files map[string]string) {
			mod := files["go.mod"]
			if alone {
				mod = strings.Replace(mod, "require example.com/lib v1.0.0\n", "", 1)
			}
			delete(files, "go.mod")
			delete(files, "main.go")
			files["go.work"] = "go 1.22\n\nuse (\n\t./m\n\t./n\n)\n"
			files["m/go.mod"] = mod + lines
			files["n/go.mod"] = "module example.com/n\n\ngo 1.22\n\n" + other
		}
	}
	const uses = "example.com/leaf v1.1.0 (m/go.mod): builds with go.work use v1.2.0, which "
	for _, tc := range []highestCase{
		{"add", "add", "v1.1.0", require(""), "", "", needs + "the build uses already", ""},
		{"add, as needed", "add", "v1.2.0", require(""), "go.mod", has, "", ""},
		{"update", "update", "v1.1.0", require(direct), "go.mod", has, "", raised},
		{"update, an indirect line", "update", "v1.1.0", require(indirect), "go.mod", has + " // indirect", "", raised},
		{"update, as needed", "update", "v1.2.0", require(direct), "go.mod", has, "", ""},
		{"update, at the need", "update", "v1.1.0", require(strings.Replace(direct, "1.3", "1.2", 1)), "", "", needs + "go.mod has already", ""},
		{"update, a member", "update", "v1.1.0", member(false, direct, ""), "m/go.mod", has, "", inM},
		{"update, below another member's", "update", "v1.1.0", member(true, direct, "require example.com/leaf v1.2.0\n"), "m/go.mod", "example.com/leaf v1.1.0", "", uses + "example.com/n needs"},
		{"update, below what another member needs", "update", "v1.1.0", member(true, direct, "require example.com/lib v1.0.0\n"), "m/go.mod", "example.com/leaf v1.1.0", "", uses + "example.com/lib v1.0.0 needs"},
		{"add, below what another member needs", "add", "v1.1.0", member(true, "", "require example.com/lib v1.0.0\n"), "m/go.mod", "example.com/leaf v1.1.0", "", uses + "example.com/lib v1.0.0 needs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manifest := "go.mod"
			if strings.HasPrefix(tc.file, "m/") {
				manifest = tc.file
			}
			runHighest(t, "go", manifest, tc, "example.com/app")
		})
	}
}

// update writes a line for a module go.mod does not name, above the version the
// build uses. At that version it writes nothing, and below it refuses, as add
// does. The plan shows the
// version written.
func TestUpdateOfAGoModuleWithoutALine(t *testing.T) {
	for _, tc := range []struct{ name, lines, version, has, said string }{
		{"below", "", "v1.1.0", "", "guget: edit refused: example.com/leaf v1.1.0: example.com/lib v1.0.0 needs v1.2.0, which the build uses already"},
		{"at", "", "v1.2.0", "", alreadyThere},
		{"above", "", "v1.3.0", "example.com/leaf v1.3.0", ""},
		{"above, beside an indirect line", "require example.com/other v1.0.0 // indirect\n", "v1.3.0", "example.com/leaf v1.3.0 // indirect", ""},
		{"a line, raised", "require example.com/leaf v1.3.0\n", "v1.1.0", "example.com/leaf v1.2.0", "so go.mod gets v1.2.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bubble(func(t *testing.T) {
				isolateNuGetUser(t)
				isolateEcosystemHome(t)
				resetEcosystemsAfter(t)
				mods := map[string]string{"lib@v1.0.0": "module example.com/lib\n\ngo 1.22\n\nrequire example.com/leaf v1.2.0\n", "other@v1.0.0": "module example.com/other\n\ngo 1.22\n"}
				for _, v := range []string{"v1.1.0", "v1.2.0", "v1.3.0"} {
					mods["leaf@"+v] = "module example.com/leaf\n\ngo 1.22\n"
				}
				serveGoModules(t, mods, map[string]string{"lib": "v1.0.0", "leaf": "v1.3.0", "other": "v1.0.0"})
				t.Setenv("GOMODCACHE", t.TempDir())
				root := t.TempDir()
				file := filepath.Join(root, "go.mod")
				before := "module example.com/app\n\ngo 1.22\n\nrequire example.com/lib v1.0.0\n\n" + tc.lines
				mustWriteFile(t, file, before)
				code, stdout, stderr := runHermetic(t, "update", "example.com/leaf", "--version", tc.version, "--project", root, "--file", file, "--format", "json")
				got := readFile(t, file)
				if tc.has == "" {
					exit := ExitRefused
					if tc.said == alreadyThere {
						exit = ExitSuccess
					}
					if code != exit || got != before {
						t.Errorf("exit %d:\n%s", code, got)
					}
				} else if _, written, _ := strings.Cut(tc.has, " "); code != ExitSuccess || !strings.Contains(got, tc.has) || !strings.Contains(stdout, `"version": "`+strings.Fields(written)[0]+`"`) {
					t.Errorf("exit %d: %s\n%s\n%s", code, stderr, stdout, got)
				}
				if !strings.Contains(stderr, tc.said) {
					t.Errorf("no %q in %s", tc.said, stderr)
				}
			})(t)
		})
	}
}

// A Gradle version named below what another module needs is written with a
// warning that names the module and the version Gradle installs. A constraint is
// refused instead, since it would do nothing, also one that the root script
// gives other projects.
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
	// set declares line beside lib, which wants 1.2.0, and a platform that
	// sets 1.2.0.
	const (
		enforced = "enforcedPlatform(project(':bom'))"
		sets     = "com.example:leaf 1.1.0 in app: bom/build.gradle sets com.example:leaf 1.2.0"
	)
	set := func(line, by string) func(map[string]string) {
		return func(files map[string]string) {
			declared("implementation " + by + "\n    " + line)(files)
			files["settings.gradle"] += "include 'bom'\n"
			files["bom/build.gradle"] = "plugins { id 'java-platform' }\ndependencies { constraints { api 'com.example:leaf:1.2.0' } }\n"
		}
	}
	managed := func(line, management string) func(map[string]string) {
		return func(files map[string]string) {
			declared(line)(files)
			files["build.gradle"] = strings.Replace(files["build.gradle"], "dependencies {", management+"dependencies {", 1)
			files["build.gradle"] = "plugins { id 'io.spring.dependency-management' }\n" + files["build.gradle"]
		}
	}
	constraint := func(line string) string { return "constraints { " + line + " }" }
	inCore := strings.Replace(warns, "(build.gradle)", "in core", 1)
	for _, tc := range []highestCase{
		{"add", "add", "1.1.0", declared(""), "build.gradle", lowered, "", warns},
		{"update", "update", "1.1.0", declared(leaf), "build.gradle", lowered, "", warns},
		{"update, as needed", "update", "1.2.0", declared(leaf), "build.gradle", "leaf:1.2.0'", "", ""},
		{"update, a compile-only one", "update", "1.1.0", declared("compileOnly 'com.example:leaf:2.0.0'"), "build.gradle", "leaf:1.1.0'", "", warns},
		{"update, given to subprojects", "update", "1.1.0", given("subprojects", leaf, nil), "build.gradle", lowered, "", inCore},
		{"update, a constraint for subprojects", "update", "1.1.0", given("subprojects", constraint(leaf), nil), "", "", refuses, ""},
		{"update, a constraint for allprojects", "update", "1.1.0", given("allprojects", constraint(leaf), nil), "", "", refuses, ""},
		{"update, a constraint one subproject takes", "update", "1.1.0", given("subprojects", constraint(leaf), map[string]string{"web": "implementation 'com.example:leaf'"}), "build.gradle", lowered, "", inCore},
		{"update, given to one project", "update", "1.1.0", given("project(':core')", leaf, nil), "build.gradle", lowered, "", inCore},
		{"update, a constraint for one project", "update", "1.1.0", given("project(':core')", constraint(leaf), nil), "", "", refuses, ""},
		{"update, a constraint for listed projects", "update", "1.1.0", given("configure([project(':core'), project(':web')])", constraint(leaf), map[string]string{"web": "implementation 'com.example:leaf'"}), "build.gradle", lowered, "", inCore},
		{"update, a constraint for no project with the package", "update", "1.1.0", given("configure(subprojects - project(':core'))", constraint(leaf), map[string]string{"web": ""}), "build.gradle", lowered, "", ""},
		{"update, a constraint for projects code chooses", "update", "1.1.0", given("configure(subprojects.findAll { it.name == 'core' })", constraint(leaf), nil), "build.gradle", lowered, "",
			"could not check what else asks for com.example:leaf in app: guget cannot tell which projects build.gradle:16 is for"},
		{"update, a constraint for a project without a script", "update", "1.1.0", func(files map[string]string) {
			given("project(':bare')", lib+"        "+constraint(leaf), nil)(files)
			files["settings.gradle"] += "include 'bare'\n"
		}, "", "", "com.example:lib 1.0.0 needs com.example:leaf 1.2.0", ""},
		{"update, needed to compile only", "update", "1.1.0", func(files map[string]string) {
			declared(leaf)(files)
			files["build.gradle"] = strings.Replace(files["build.gradle"], lib, "compileOnly"+strings.TrimPrefix(lib, "implementation"), 1)
		}, "build.gradle", lowered, "", warns + " on the compile classpath"},
		{"update, needed by tests only", "update", "1.1.0", func(files map[string]string) {
			declared("compileOnly 'com.example:leaf:2.0.0'")(files)
			files["build.gradle"] = strings.Replace(files["build.gradle"], lib, "testImplementation"+strings.TrimPrefix(lib, "implementation"), 1)
		}, "build.gradle", "leaf:1.1.0'", "", ""},
		{"add, managed by a platform", "add", "1.1.0", func(files map[string]string) {
			declared("implementation platform(project(':bom'))")(files)
			files["build.gradle"] = strings.Replace(files["build.gradle"], lib, "", 1)
			files["settings.gradle"] += "include 'bom'\n"
			files["bom/build.gradle"] = "plugins { id 'java-platform' }\ndependencies { constraints { api 'com.example:leaf:2.0.0' } }\n"
		}, "build.gradle", lowered, "", "com.example:leaf 1.1.0: bom/build.gradle pins com.example:leaf to 2.0.0; Gradle installs 2.0.0"},
		{"update, below an enforced platform", "update", "1.1.0", set(leaf, enforced), "build.gradle", lowered, "", "com.example:leaf 1.1.0: bom/build.gradle sets com.example:leaf 1.2.0 in app; Gradle installs 1.2.0"},
		{"update, above an enforced platform", "update", "2.0.0", set(lowered, enforced), "build.gradle", leaf, "", "com.example:leaf 2.0.0: bom/build.gradle sets com.example:leaf 1.2.0 in app; Gradle installs 1.2.0"},
		{"update, what an enforced platform sets", "update", "1.2.0", set(leaf, enforced), "build.gradle", "leaf:1.2.0'", "", ""},
		{"add, above an enforced platform", "add", "2.0.0", set("", enforced), "build.gradle", leaf, "", "com.example:leaf 2.0.0: bom/build.gradle sets com.example:leaf 1.2.0 in app; Gradle installs 1.2.0"},
		{"update, a constraint below an enforced platform", "update", "1.1.0", set(constraint(leaf), enforced), "", "", sets, ""},
		{"update, a constraint above an enforced platform", "update", "2.0.0", set(constraint(lowered), enforced), "", "", strings.Replace(sets, "1.1.0", "2.0.0", 1), ""},
		{"update, with a resolution rule", "update", "1.2.0", func(files map[string]string) {
			declared(leaf)(files)
			files["build.gradle"] += "configurations.all { resolutionStrategy.force 'com.example:leaf:1.1.0' }\n"
		}, "build.gradle", "leaf:1.2.0'", "", "could not check what else asks for com.example:leaf in app: guget does not read the resolutionStrategy at build.gradle:"},
		{"update, with Spring's plugin", "update", "1.1.0", managed(leaf, ""), "build.gradle", lowered, "", ""},
		{"update, a constraint and a dependencyManagement entry", "update", "1.1.0", managed(constraint(leaf), "dependencyManagement { dependencies { dependency 'com.example:leaf:2.0.0' } }\n"), "build.gradle", "dependency 'com.example:leaf:1.1.0'", "", ""},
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

// TestAGradleConstraintAPlatformOverridesIsRefused covers what only the command
// line reaches: a new constraint for a package the project does not declare, and
// one of two entries named by its kind.
func TestAGradleConstraintAPlatformOverridesIsRefused(t *testing.T) {
	const platform = "    implementation enforcedPlatform(project(':bom'))\n"
	const plugin = "plugins { id 'io.spring.dependency-management' }\n"
	const entry = "dependencyManagement { dependencies { dependency 'com.example:leaf:1.2.0' } }\n"
	for _, tc := range []struct{ name, version, head, body, kind, want string }{
		{"new", "2.0.0", "", platform, "", "no fix gives com.example:leaf 2.0.0: com.example:leaf 1.2.0 in app: bom/build.gradle sets com.example:leaf 1.2.0"},
		{"new, below", "1.1.0", "", platform, "", "no fix gives com.example:leaf 1.1.0: com.example:leaf 1.2.0 in app: bom/build.gradle sets com.example:leaf 1.2.0"},
		{"new, no platform", "2.0.0", "", "", "", ""},
		{"beside an entry", "2.0.0", plugin + entry, "    constraints { implementation 'com.example:leaf:1.2.0' }\n", "implementation", "com.example:leaf 2.0.0 in app: dependencyManagement sets com.example:leaf 1.2.0"},
	} {
		t.Run(tc.name, bubble(func(t *testing.T) {
			isolateNuGetUser(t)
			isolateEcosystemHome(t)
			resetEcosystemsAfter(t)
			root := t.TempDir()
			var files map[string]string
			for _, c := range exactCases() {
				if c.name == "gradle" {
					files = c.files(t, root, false)
				}
			}
			const lib = "implementation 'com.example:lib:1.0.0'\n"
			files["build.gradle"] = tc.head + strings.Replace(files["build.gradle"], lib, lib+tc.body, 1)
			files["settings.gradle"] += "include 'bom'\n"
			files["bom/build.gradle"] = "plugins { id 'java-platform' }\ndependencies { constraints { api 'com.example:leaf:1.2.0' } }\n"
			for name, body := range files {
				mustWriteFile(t, filepath.Join(root, filepath.FromSlash(name)), body)
			}
			manifest := filepath.Join(root, "build.gradle")
			args := []string{"update", "com.example:leaf", "--version", tc.version, "--project", root, "--file", manifest}
			if tc.kind != "" {
				args = append(args, "--kind", tc.kind)
			}
			exit := ExitRefused
			if tc.want == "" {
				exit = ExitSuccess
			}
			code, _, stderr := runHermetic(t, args...)
			if code != exit || !strings.Contains(stderr, tc.want) || strings.Contains(stderr, "highest version") {
				t.Errorf("exit %d, want %d with %q: %s", code, exit, tc.want, stderr)
			}
			if got := readFile(t, manifest); (got == files["build.gradle"]) != (tc.want != "") {
				t.Errorf("build.gradle is\n%s", got)
			}
		}))
	}
}
