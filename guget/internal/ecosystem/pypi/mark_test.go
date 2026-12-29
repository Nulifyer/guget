package pypi

import (
	"context"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv/osvtest"
)

func TestMarkVersions(t *testing.T) {
	page := &jsonPages{pages: map[string]string{"some-lib": pageWith("some-lib",
		pyFile{version: "1.0", requiresPython: ">=3.7"}, pyFile{version: "1.1", requiresPython: ">=3.8"}, pyFile{version: "2.0", requiresPython: ">=3.11"})}}
	mark := func(t *testing.T, fake *osvtest.Fake, extra string, declared bool) ecosystem.PackageInfo {
		t.Helper()
		dir := writeTree(t, map[string]string{"pyproject.toml": "[project]\nname = \"p\"\nrequires-python = \">=3.9\"\ndependencies = [\"Some_Lib==1.0\"]\n[tool.uv]\n" + extra})
		a := New(Options{HTTP: hostsDoer(t, map[string]http.Handler{"pypi.org": page, "corp.test": page}), OSV: fake.Client,
			Env: noEnv, Home: filepath.Join(dir, "home"), GOOS: "linux"})
		projects, _ := a.Load(dir, []string{filepath.Join(dir, "pyproject.toml")})
		project := projects[0]
		dep := project.Dependencies[0]
		if !declared {
			project.Dependencies = nil
		}
		info, err := a.Package(context.Background(), project, "Some_Lib")
		if err != nil {
			t.Fatal(err)
		}
		if !declared {
			dep = ecosystem.Dependency{Name: "Some_Lib", Source: info.Source}
		}
		return a.MarkVersions(context.Background(), project, dep, info)
	}
	record := osvtest.Record("PYSEC-1", "PyPI", "some-lib", "0", "1.1.0")
	for _, declared := range []bool{true, false} {
		fake := osvtest.New(t, record)
		info := mark(t, fake, "", declared)
		if got, want := osvtest.Marks(info.Versions), "2.0✗ 1.1✓ 1.0▲✓"; got != want || info.AdvisoryErr != "" {
			t.Errorf("declared %v: marked %q (%s), want %q", declared, got, info.AdvisoryErr, want)
		}
		if got := osvtest.Reason(info.Versions, "2.0"); got != "2.0 needs Python >=3.11, but this project supports Python 3.9." {
			t.Errorf("reason %q", got)
		}
		if got := fake.Asked(); !slices.Equal(got, []string{"PyPI:some-lib"}) {
			t.Errorf("OSV was asked %q", got)
		}

		for _, private := range []string{"index-url = \"https://corp.test/simple\"\n", "extra-index-url = [\"https://corp.test/simple\"]\n"} {
			fake = osvtest.New(t, record)
			info = mark(t, fake, private, declared)
			if got := fake.Asked(); len(got) != 0 || !ecosystem.Deliberate(info.AdvisoryErr) || strings.Contains(osvtest.Marks(info.Versions), "▲") {
				t.Errorf("declared %v, %s: OSV was asked %q; %q, %s", declared, private, got, info.AdvisoryErr, osvtest.Marks(info.Versions))
			}
		}
	}
	info := mark(t, osvtest.Down(t), "", true)
	if got := osvtest.Marks(info.Versions); info.AdvisoryErr == "" || ecosystem.Deliberate(info.AdvisoryErr) || got != "2.0✗ 1.1✓ 1.0✓" {
		t.Errorf("OSV down: %q, %s", info.AdvisoryErr, got)
	}
}
