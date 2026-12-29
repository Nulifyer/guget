package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
	"github.com/nulifyer/guget/internal/ecosystem/pypi"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/updates"
)

// requiringPyPI answers as PyPI and OSV: the versions of each package, and
// what each version requires ("flask 3.0.3").
type requiringPyPI struct {
	versions map[string][]string
	requires map[string][]string
}

func (f requiringPyPI) Do(req *http.Request) (*http.Response, error) {
	answer := func(status int, doc any) (*http.Response, error) {
		data, err := json.Marshal(doc)
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/vnd.pypi.simple.v1+json"}},
			Body: io.NopCloser(strings.NewReader(string(data))), Request: req}, err
	}
	parts := strings.Split(strings.Trim(req.URL.Path, "/"), "/")
	switch {
	case req.URL.Host == "pypi.org" && len(parts) == 2 && f.versions[parts[1]] != nil:
		return answer(http.StatusOK, map[string]any{"meta": map[string]string{"api-version": "1.1"}, "name": parts[1], "files": []any{}, "versions": f.versions[parts[1]]})
	case req.URL.Host == "pypi.org" && len(parts) == 4:
		return answer(http.StatusOK, map[string]any{"info": map[string]any{"name": parts[1], "version": parts[2], "requires_dist": f.requires[parts[1]+" "+parts[2]]}})
	case strings.HasSuffix(req.URL.Path, "/querybatch"):
		var asked struct{ Queries []any }
		json.NewDecoder(req.Body).Decode(&asked)
		return answer(http.StatusOK, map[string]any{"results": make([]struct{}, len(asked.Queries))})
	}
	return answer(http.StatusNotFound, nil)
}

// flaskProject is a uv project that declares flask>=2.2 and click as given,
// locked at 2.2.5 and 8.0.4, with an index where flask 3.0.3 needs click
// >=8.1.3.
func flaskProject(t *testing.T, click string) string {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	index := requiringPyPI{
		versions: map[string][]string{"idna": {"3.0", "3.7"}, "flask": {"2.2.5", "3.0.3"}, "click": {"8.0.4", "8.1.7"}},
		requires: map[string][]string{"flask 2.2.5": {"click>=8.0"}, "flask 3.0.3": {"click>=8.1.3"}},
	}
	useFakeManagers(t, func(a ecosystem.Adapter) ecosystem.Adapter {
		if _, ok := a.(*pypi.Adapter); ok {
			return pypi.New(pypi.Options{HTTP: index, OSV: osv.New(osv.Options{HTTP: index})})
		}
		return a
	})
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "pyproject.toml"), "[project]\nname = \"app\"\nversion = \"1.0\"\ndependencies = [\"flask==2.2.5\", \"click"+click+"\"]\n")
	lock := "version = 1\n\n[[package]]\nname = \"app\"\nversion = \"1.0\"\nsource = { virtual = \".\" }\ndependencies = [{ name = \"flask\" }, { name = \"click\" }]\n"
	for _, pkg := range [][2]string{{"flask", "2.2.5"}, {"click", "8.0.4"}} {
		lock += "\n[[package]]\nname = \"" + pkg[0] + "\"\nversion = \"" + pkg[1] + "\"\nsource = { registry = \"https://pypi.org/simple\" }\n"
	}
	mustWriteFile(t, filepath.Join(root, "uv.lock"), lock)
	return root
}

// An update another package of the project rules out is not offered, and an
// update of everything says why it left it.
func TestUpdateLeavesWhatTheProjectCannotResolve(t *testing.T) {
	root := flaskProject(t, ">=8.0,<8.1")
	code, stdout, stderr := runHermetic(t, "update", "--all", "--project", root, "--format", "json")
	doc := decodePlan(t, stdout)
	if code != ExitSuccess || len(doc.Changed) != 0 {
		t.Errorf("code %d, changed %q", code, doc.Changed)
	}
	for _, want := range []string{"flask (pypi) left unchanged in app", "click >=8.0,<8.1", "flask <3.0.3"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q:\n%s", want, stderr)
		}
	}
}

// Projects that share a limit share a line, and a package that another
// declaration of it keeps back names the file that does.
func TestLimitNotes(t *testing.T) {
	listed := func(project, name string, limit model.Blocker) ecoListed {
		return ecoListed{row: cliPackageRow{Ecosystem: "pypi", Package: name, Project: project, ProjectPath: "/w/" + project + "/pyproject.toml", Direct: true, EditSupported: true},
			model: &model.Row{Offer: updates.Offer{Capped: "2.0"}, Limits: []model.Blocker{limit}}}
	}
	shared := model.Blocker{Name: "client", Requested: "4.0", Limit: "httpx <2", Project: "/w/lib/pyproject.toml"}
	own := model.Blocker{Name: "ruff", Requested: "~=0.13.1", Limit: "ruff ~=0.13.1", Project: "/w/lib/pyproject.toml"}
	rows := []ecoListed{listed("a", "httpx", shared), listed("b", "httpx", shared), listed("b", "httpx", shared), listed("a", "ruff", own)}
	want := []string{
		"httpx (pypi) left unchanged in a and 1 other project: client 4.0 allows httpx <2 only (pyproject.toml)",
		"ruff (pypi) left unchanged in a: " + filepath.Join("lib", "pyproject.toml") + " pins ruff to ~=0.13.1",
	}
	if got := ecoLimitNotes(nil, rows, nil, nil); !slices.Equal(got, want) {
		t.Errorf("notes = %q", got)
	}
	rows = append(rows, listed("c", "httpx", shared), listed("d", "httpx", shared))
	if got := ecoLimitNotes(nil, rows, nil, nil); len(got) != 2 || !strings.Contains(got[0], "in a and 3 other projects:") {
		t.Errorf("notes = %q", got)
	}
}

// A lockfile behind its manifest is assessed twice; the second pass, for the
// installed versions' advisories, leaves the limits as the first found them.
func TestLimitsHoldWithALockfileBehind(t *testing.T) {
	root := flaskProject(t, ">=8.0,<8.1")
	manifest := filepath.Join(root, "pyproject.toml")
	mustWriteFile(t, manifest, "[project]\nname = \"app\"\nversion = \"1.0\"\ndependencies = [\"flask==2.2.5\", \"click>=8.0,<8.1\", \"idna==3.7\"]\n")
	lock, err := os.ReadFile(filepath.Join(root, "uv.lock"))
	if err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, filepath.Join(root, "uv.lock"), string(lock)+"\n[[package]]\nname = \"idna\"\nversion = \"3.0\"\nsource = { registry = \"https://pypi.org/simple\" }\n")
	code, stdout, stderr := runHermetic(t, "update", "--all", "--project", root, "--format", "json")
	if doc := decodePlan(t, stdout); code != ExitSuccess || len(doc.Changed) != 0 || !strings.Contains(stderr, "flask (pypi) left unchanged") {
		t.Errorf("code %d, changed %q: %s", code, doc.Changed, stderr)
	}
}

// An update that needs another one names it, and writes nothing unless
// --include-needed takes both or the version is given. An update of
// everything moves both.
func TestUpdateOfOnePackageThatNeedsAnotherFirst(t *testing.T) {
	root := flaskProject(t, "==8.0.4")
	code, _, stderr := runHermetic(t, "update", "flask", "--project", root, "--file", "pyproject.toml")
	if code != ExitRefused || !strings.Contains(stderr, "click 8.0.4 -> 8.1.7") || !strings.Contains(stderr, "--include-needed") {
		t.Errorf("code %d: %s", code, stderr)
	}
	code, stdout, stderr := runHermetic(t, "update", "flask", "--include-needed", "--project", root, "--file", "pyproject.toml", "--dry-run", "--format", "json")
	if doc := decodePlan(t, stdout); code != ExitSuccess || changeOf(doc, root, "", "flask") != "update version 3.0.3" || changeOf(doc, root, "", "click") != "update version 8.1.7" {
		t.Errorf("code %d, changes %+v: %s", code, doc.Changes, stderr)
	}
	code, stdout, stderr = runHermetic(t, "update", "flask", "--version", "3.0.3", "--project", root, "--file", "pyproject.toml", "--dry-run", "--format", "json")
	if doc := decodePlan(t, stdout); code != ExitSuccess || changeOf(doc, root, "", "flask") != "update version 3.0.3" {
		t.Errorf("code %d, changes %+v: %s", code, doc.Changes, stderr)
	}
	code, stdout, stderr = runHermetic(t, "update", "--all", "--project", root, "--format", "json")
	doc := decodePlan(t, stdout)
	if code != ExitSuccess || changeOf(doc, root, "", "flask") != "update version 3.0.3" || changeOf(doc, root, "", "click") != "update version 8.1.7" {
		t.Errorf("code %d, changes %+v: %s", code, doc.Changes, stderr)
	}
}

// A package declared on several lines of one file moves on all of them in
// one run: the pins in the manifest, and the range in the lockfile, by the
// restore when guget does not write it.
func TestUpdateWritesEveryLineOfAFile(t *testing.T) {
	for _, args := range [][]string{{"idna"}, nil} {
		root := flaskProject(t, "==8.0.4")
		manifest := filepath.Join(root, "pyproject.toml")
		mustWriteFile(t, manifest, "[project]\nname = \"app\"\nversion = \"1.0\"\ndependencies = []\n\n[project.optional-dependencies]\na = [\"idna==3.0\"]\nb = [\"idna>=3.0\"]\nall = [\"idna==3.0\"]\n")
		mustWriteFile(t, filepath.Join(root, "uv.lock"), "version = 1\n\n[[package]]\nname = \"idna\"\nversion = \"3.0\"\nsource = { registry = \"https://pypi.org/simple\" }\n")
		code, stdout, stderr := runHermetic(t, append(append([]string{"update"}, args...), "--all", "--include-pinned", "--project", root, "--format", "json")...)
		doc := decodePlan(t, stdout)
		var rows []string
		for _, row := range doc.Changes {
			rows = append(rows, row.Operation+" "+row.Package+" "+row.Version)
		}
		if want := []string{"update version idna 3.7"}; code != ExitSuccess || !slices.Equal(rows, want) || len(doc.LockfilesBehind) != 1 || len(doc.LockfilesBehind[0].PendingMoves) != 1 || strings.Contains(stderr, "share a file") {
			t.Errorf("%v: code %d, changes %q: %s", args, code, rows, stderr)
		}
		data, err := os.ReadFile(manifest)
		if err != nil || strings.Count(string(data), "idna==3.7") != 2 || !strings.Contains(string(data), "idna>=3.0") {
			t.Errorf("%v: %v\n%s", args, err, data)
		}
	}
}

// A build requirement whose range allows the newest version is not
// outdated, no lockfile lacks it, and an update of everything leaves its
// floor: the oldest backend the package builds with. One that keeps the
// newest version out updates as any other, without a word on the lockfile.
func TestBuildRequirementsUpdateOnlyPastTheirRange(t *testing.T) {
	root := flaskProject(t, ">=8.0")
	manifest := filepath.Join(root, "pyproject.toml")
	project := func(requires string) string {
		return "[project]\nname = \"app\"\nversion = \"1.0\"\ndependencies = [\"click>=8.0\"]\n\n[build-system]\nrequires = [\"" + requires + "\"]\n"
	}
	mustWriteFile(t, filepath.Join(root, "uv.lock"), "version = 1\n\n[[package]]\nname = \"app\"\nversion = \"1.0\"\nsource = { editable = \".\" }\ndependencies = [{ name = \"click\" }]\n\n[package.metadata]\nrequires-dist = [{ name = \"click\", specifier = \">=8.0\" }]\n\n[[package]]\nname = \"click\"\nversion = \"8.1.7\"\nsource = { registry = \"https://pypi.org/simple\" }\n")

	mustWriteFile(t, manifest, project("idna>=3.0"))
	code, stdout, stderr := runHermetic(t, "list", "--outdated", "--project", root)
	if code != ExitSuccess || strings.Contains(stdout, "idna") || strings.Contains(stderr, "lacks") {
		t.Errorf("list --outdated: code %d\n%s%s", code, stdout, stderr)
	}
	if code, stdout, _ := runHermetic(t, "list", "--project", root); code != ExitSuccess || !strings.Contains(stdout, "idna") {
		t.Errorf("list: code %d\n%s", code, stdout)
	}
	code, stdout, stderr = runHermetic(t, "update", "--all", "--project", root, "--format", "json")
	if doc := decodePlan(t, stdout); code != ExitSuccess || len(doc.Changed) != 0 {
		t.Errorf("update --all: code %d, changed %q\n%s", code, doc.Changed, stderr)
	}

	mustWriteFile(t, manifest, project("idna==3.0"))
	code, stdout, stderr = runHermetic(t, "update", "idna", "--include-pinned", "--all", "--project", root, "--format", "json")
	doc := decodePlan(t, stdout)
	if code != ExitSuccess || planSummary(doc) != "pyproject.toml update version idna 3.7" {
		t.Errorf("update idna: code %d, plan %s\n%s", code, planSummary(doc), stderr)
	}
}
