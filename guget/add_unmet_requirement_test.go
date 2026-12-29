package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// limitedAdd is a package added to a project whose declaration it may not
// install beside.
type limitedAdd struct {
	name, declares string
	args           []string
	want           string // what the manifest gets, or empty when nothing
	code           ExitCode
	says           string // or empty when no reason is given
}

// run adds pkg to the project of manifest, which write returns the text of
// for a declaration, and compares what / opens on. beside are the names and
// texts of other files.
func (tc limitedAdd) run(t *testing.T, manifest, pkg string, write func(declares string) string, beside ...string) {
	t.Helper()
	root := t.TempDir()
	for i := 0; i+1 < len(beside); i += 2 {
		mustWriteFile(t, filepath.Join(root, filepath.FromSlash(beside[i])), beside[i+1])
	}
	path := filepath.Join(root, manifest)
	before := write(tc.declares)
	mustWriteFile(t, path, before)
	code, _, stderr := runHermetic(t, append([]string{"add", pkg, "--project", root}, tc.args...)...)
	after := readFile(t, path)
	if code != tc.code || tc.want == "" && after != before || !strings.Contains(after, tc.want) {
		t.Errorf("exit %d, want %d and %q:\n%s", code, tc.code, tc.want, after)
	}
	if tc.says != "" && strings.Count(stderr, tc.says) != 1 || tc.says == "" && strings.Contains(stderr, "it needs") {
		t.Errorf("add does not say %q once:\n%s", tc.says, stderr)
	}
	if len(tc.args) > 0 || tc.want == "" {
		return
	}
	mustWriteFile(t, path, before)
	g := versionsToAdd(t, root, manifest, pkg, "")
	if starts := g.m.ecoPicker.info.Versions[g.m.ecoPicker.cursor].Version; !strings.Contains(tc.want, starts) {
		t.Errorf("/ opens on %s, want %s", starts, tc.want)
	}
}

// add leaves a crate version that needs a release of a declared crate its
// requirement leaves out, when both name the one series Cargo takes a single
// version of. Two series resolve side by side.
func TestAddLeavesACrateThatCannotResolve(t *testing.T) {
	crates := map[string][][2]string{
		"rt":   {{"0.9.0", ""}, {"1.20.0", ""}, {"1.51.0", ""}},
		"util": {{"0.6.0", "^1.0"}, {"0.7.0", "^1.51.0"}},
		"only": {{"1.0.0", "^1.51.0"}},
		// A build takes the newest version "1.0.0" allows.
		"eased": {{"1.0.0", "^1.51.0"}, {"1.1.0", "^1.0"}},
	}
	index := serveCrates(t, crates)
	for _, tc := range []struct {
		pkg string
		limitedAdd
	}{
		{"util", limitedAdd{"an exact version", "=1.20.0", nil, `util = "0.6.0"`, ExitSuccess, "util stops at 0.6.0, not 0.7.0: it needs rt ^1.51.0, declared as =1.20.0 (Cargo.toml)"}},
		{"util", limitedAdd{"a requirement a build can move in", "1.20", nil, `util = "0.7.0"`, ExitSuccess, ""}},
		{"util", limitedAdd{"another series", "=0.9.0", nil, `util = "0.7.0"`, ExitSuccess, ""}},
		{"only", limitedAdd{"no version fits", "=1.20.0", nil, "", ExitRefused, "edit refused: no version of only fits; 1.0.0: it needs rt ^1.51.0, declared as =1.20.0 (Cargo.toml); --version 1.0.0 adds it anyway"}},
		{"util", limitedAdd{"a version named", "=1.20.0", []string{"--version", "0.7.0"}, `util = "0.7.0"`, ExitSuccess, "util 0.7.0: it needs rt ^1.51.0, declared as =1.20.0 (Cargo.toml); restore may fail"}},
		{"util", limitedAdd{"a version named that fits", "=1.20.0", []string{"--version", "0.6.0"}, `util = "0.6.0"`, ExitSuccess, ""}},
		{"eased", limitedAdd{"a build past the version named", "=1.20.0", []string{"--version", "1.0.0"}, `eased = "1.0.0"`, ExitSuccess, ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateEcosystemHome(t)
			resetEcosystemsAfter(t)
			config := cratesFrom(index)
			tc.run(t, "Cargo.toml", tc.pkg, func(declares string) string {
				return "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\nrt = \"" + declares + "\"\n"
			}, ".cargo/config.toml", config)
		})
	}
}

// add leaves a Python release that requires a version of a declared package
// the declaration leaves out, for the tools that resolve a project as a whole.
func TestAddLeavesAPythonReleaseThatCannotResolve(t *testing.T) {
	releases := map[string][][2]string{
		"clicky": {{"8.0.4", ""}, {"8.1.7", ""}},
		"flasky": {{"2.0.0", "clicky>=8.0"}, {"3.0.0", "clicky>=8.1.3"}},
		"only":   {{"1.0.0", "clicky>=8.1.3"}},
		"eased":  {{"1.0.0", "clicky>=8.1.3"}, {"1.1.0", "clicky>=8.0"}},
		"extra":  {{"1.0.0", "clicky>=8.1.3; extra == 'cli'"}},
		"broken": {{"1.0.0", "!"}},
	}
	index := servePython(t, releases)
	const narrow = ">=8.0,<8.1"
	for tool, table := range map[string]string{
		"uv":     "\n[[tool.uv.index]]\nname = \"fake\"\nurl = \"" + index + "/simple/\"\ndefault = true\n",
		"poetry": "\n[[tool.poetry.source]]\nname = \"fake\"\nurl = \"" + index + "/simple/\"\npriority = \"primary\"\n",
		"pdm":    "\n[[tool.pdm.source]]\nname = \"pypi\"\nurl = \"" + index + "/simple/\"\n",
	} {
		for _, tc := range []struct {
			pkg string
			limitedAdd
		}{
			{"flasky", limitedAdd{"a narrowed range", narrow, nil, "2.0.0", ExitSuccess, "flasky stops at 2.0.0, not 3.0.0: it needs clicky >=8.1.3, declared as " + narrow + " (pyproject.toml)"}},
			{"flasky", limitedAdd{"a range that allows it", ">=8.0", nil, "3.0.0", ExitSuccess, ""}},
			{"extra", limitedAdd{"only an extra needs it", narrow, nil, "1.0.0", ExitSuccess, ""}},
			{"only", limitedAdd{"no version fits", narrow, nil, "", ExitRefused, "edit refused: no version of only fits; 1.0.0: it needs clicky >=8.1.3, declared as " + narrow + " (pyproject.toml); --version 1.0.0 adds it anyway"}},
			{"broken", limitedAdd{"its requirements cannot be read", narrow, nil, "1.0.0", ExitPartial, ""}},
			{"flasky", limitedAdd{"a version named", narrow, []string{"--version", "3.0.0"}, "3.0.0", ExitSuccess, "flasky 3.0.0: it needs clicky >=8.1.3, declared as " + narrow + " (pyproject.toml); restore may fail"}},
			{"flasky", limitedAdd{"a version named that fits", narrow, []string{"--version", "2.0.0"}, "2.0.0", ExitSuccess, ""}},
			{"eased", limitedAdd{"a resolution past the version named", narrow, []string{"--version", "1.0.0"}, "1.0.0", ExitSuccess, ""}},
			{"broken", limitedAdd{"a version named that cannot be read", narrow, []string{"--version", "1.0.0"}, "1.0.0", ExitSuccess, "could not read broken to check"}},
		} {
			t.Run(tool+"/"+tc.name, func(t *testing.T) {
				isolateEcosystemHome(t)
				resetEcosystemsAfter(t)
				tc.run(t, "pyproject.toml", tc.pkg, func(declares string) string {
					return "[project]\nname = \"demo\"\nversion = \"0.1.0\"\nrequires-python = \">=3.9\"\ndependencies = [\"clicky" + declares + "\"]\n" + table
				})
			})
		}
	}
}
