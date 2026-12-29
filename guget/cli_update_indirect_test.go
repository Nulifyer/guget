package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/nuget"
)

const indirectGoMod = "module example.com/app\n\ngo 1.22\n\nrequire example.com/a %a\n\nrequire example.com/s %s // indirect\n"

func goModAt(a, s string) string {
	return strings.NewReplacer("%a", a, "%s", s).Replace(indirectGoMod)
}

// serveIndirect serves a and s, where a v1.1.0 requires a newer s than
// goModAt("v1.0.0", "v1.0.0") has, and s has a newer one still.
func serveIndirect(t *testing.T) {
	t.Helper()
	isolateEcosystemHome(t)
	serveGoModules(t, map[string]string{
		"a@v1.0.0": "module example.com/a\n\ngo 1.22\n\nrequire example.com/s v1.0.0\n",
		"a@v1.1.0": "module example.com/a\n\ngo 1.22\n\nrequire example.com/s v1.1.0\n",
		"s@v1.0.0": "module example.com/s\n\ngo 1.22\n",
		"s@v1.1.0": "module example.com/s\n\ngo 1.22\n",
		"s@v1.2.0": "module example.com/s\n\ngo 1.22\n",
	}, map[string]string{"a": "v1.1.0", "s": "v1.2.0"})
}

func writeGoApp(t *testing.T, dir, goMod string) string {
	t.Helper()
	path := filepath.Join(dir, "go.mod")
	mustWriteFile(t, path, goMod)
	mustWriteFile(t, filepath.Join(dir, "main.go"), "package main\n\nimport _ \"example.com/a\"\n\nfunc main() {}\n")
	return path
}

// The dry run and the result list an indirect module as any other package,
// once, also when another update raises it part of the way.
func TestCLIUpdateListsTheIndirectModulesItMoves(t *testing.T) {
	serveIndirect(t)
	root := t.TempDir()
	goMod := writeGoApp(t, root, goModAt("v1.0.0", "v1.0.0"))
	want := []nuget.PlanRow{
		{Operation: "update version", Package: "example.com/a", Version: "v1.1.0", Path: goMod},
		{Operation: "update version", Package: "example.com/s", Version: "v1.2.0", Path: goMod},
	}
	for _, args := range [][]string{{"--dry-run"}, nil} {
		args = append([]string{"update", "--project", root}, args...)
		if len(args) > 3 {
			code, text, stderr := runHermetic(t, args...)
			if code != ExitSuccess || !strings.Contains(text, "example.com/s") || !strings.Contains(text, "v1.2.0") {
				t.Errorf("%v: exit %d\n%s%s", args, code, text, stderr)
			}
		}
		code, stdout, stderr := runHermetic(t, append(args, "--format", "json")...)
		if doc := decodePlan(t, stdout); code != ExitSuccess || !slices.Equal(doc.Changes, want) {
			t.Errorf("%v: exit %d, changes %+v\n%s", args, code, doc.Changes, stderr)
		}
	}
	if got := readFile(t, goMod); got != goModAt("v1.1.0", "v1.2.0") {
		t.Errorf("go.mod:\n%s", got)
	}
}

// Several --file targets are covered as All Projects covers them, and the
// project left out is not.
func TestCLIUpdateOfSeveralFilesMovesTheirIndirectModules(t *testing.T) {
	serveIndirect(t)
	root := t.TempDir()
	args := []string{"update", "--project", root}
	for _, dir := range []string{"one", "two", "three"} {
		path := writeGoApp(t, filepath.Join(root, dir), strings.Replace(goModAt("v1.0.0", "v1.0.0"), "/app", "/"+dir, 1))
		if dir != "three" {
			args = append(args, "--file", path)
		}
	}
	if code, _, stderr := runHermetic(t, args...); code != ExitSuccess {
		t.Fatalf("exit %d\n%s", code, stderr)
	}
	for dir, want := range map[string]string{"one": goModAt("v1.1.0", "v1.2.0"), "two": goModAt("v1.1.0", "v1.2.0"), "three": goModAt("v1.0.0", "v1.0.0")} {
		if got := readFile(t, filepath.Join(root, dir, "go.mod")); got != strings.Replace(want, "/app", "/"+dir, 1) {
			t.Errorf("%s/go.mod:\n%s", dir, got)
		}
	}
}

// An indirect module the proxy does not have makes the run partial, as any
// package does, and the others still move.
func TestCLIUpdateSaysWhichIndirectModuleItCouldNotCheck(t *testing.T) {
	serveIndirect(t)
	root := t.TempDir()
	goMod := writeGoApp(t, root, goModAt("v1.0.0", "v1.0.0")+"\nrequire example.com/gone v1.0.0 // indirect\n")
	code, _, stderr := runHermetic(t, "update", "--project", root)
	if code != ExitPartial || !strings.Contains(stderr, "(example.com/gone)") {
		t.Errorf("exit %d\n%s", code, stderr)
	}
	if got := readFile(t, goMod); !strings.Contains(got, "example.com/a v1.1.0") || !strings.Contains(got, "example.com/gone v1.0.0 //") {
		t.Errorf("go.mod:\n%s", got)
	}
}
