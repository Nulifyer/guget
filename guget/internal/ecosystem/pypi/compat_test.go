package pypi

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

// pyFile is one file of a JSON project page.
type pyFile struct {
	version, requiresPython, uploaded string
	yanked                            bool
}

func pageWith(name string, files ...pyFile) string {
	var out []string
	for _, f := range files {
		entry := fmt.Sprintf(`{"filename":"%s-%s-py3-none-any.whl","url":"x","hashes":{},"yanked":%v`, wheelName(name), f.version, f.yanked)
		if f.requiresPython != "" {
			entry += fmt.Sprintf(`,"requires-python":%q`, f.requiresPython)
		}
		if f.uploaded != "" {
			entry += fmt.Sprintf(`,"upload-time":%q`, f.uploaded)
		}
		out = append(out, entry+"}")
	}
	return fmt.Sprintf(`{"meta":{"api-version":"1.1"},"name":%q,"files":[%s]}`, name, strings.Join(out, ","))
}

// htmlPage serves a PEP 503 page for one project.
func htmlPage(body string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, body)
	})
}

// Wanted is the newest version within the spec whose Requires-Python
// admits the project's lowest Python; Latest is not filtered. A version
// whose Requires-Python admits it is compatible, and one that states none
// is unknown, as npm treats a version with no engines.node.
func TestRequiresPython(t *testing.T) {
	page := pageWith("lib",
		pyFile{version: "0.9"},
		pyFile{version: "1.0", requiresPython: ">=3.7"},
		pyFile{version: "1.5", requiresPython: ">=3.8"},
		// 1.8's only live file needs 3.10; a yanked one does not count.
		pyFile{version: "1.8", requiresPython: ">=3.10"},
		pyFile{version: "1.8", requiresPython: ">=3.6", yanked: true},
		pyFile{version: "2.0", requiresPython: ">=3.11"},
	)
	for _, tc := range []struct {
		name, pyproject, wanted string
		// platforms is Project.Platforms; incompatible lists the versions
		// whose Requires-Python excludes the project's lowest Python, and
		// compatible those whose Requires-Python admits it.
		platforms, incompatible, compatible string
	}{
		{"requires-python", "[project]\nname = \"p\"\nrequires-python = \">=3.9\"\ndependencies = [\"lib>=1\"]\n[tool.uv]\n", "1.5", ">=3.9", "2.0 1.8", "1.5 1.0"},
		{"no requires-python", "[project]\nname = \"p\"\ndependencies = [\"lib>=1\"]\n[tool.uv]\n", "2.0", "", "", ""},
		{"newer floor", "[project]\nname = \"p\"\nrequires-python = \">=3.11,<4\"\ndependencies = [\"lib>=1\"]\n[tool.uv]\n", "2.0", ">=3.11,<4", "", "2.0 1.8 1.5 1.0"},
		{"poetry python", "[tool.poetry]\nname = \"p\"\n[tool.poetry.dependencies]\npython = \"^3.8\"\nlib = \">=1\"\n", "1.5", "^3.8", "2.0 1.8", "1.5 1.0"},
		{"no spec", "[project]\nname = \"p\"\nrequires-python = \"~=3.10\"\ndependencies = [\"lib\"]\n[tool.uv]\n", "1.8", "~=3.10", "2.0", "1.8 1.5 1.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pypi := &jsonPages{pages: map[string]string{"lib": page}}
			doer := hostsDoer(t, map[string]http.Handler{"pypi.org": pypi, "api.osv.dev": noAdvisories})
			dir := writeTree(t, map[string]string{"pyproject.toml": tc.pyproject})
			a := New(Options{HTTP: doer, OSV: osv.New(osv.Options{HTTP: doer}), Env: noEnv, Home: filepath.Join(dir, "home"), GOOS: "linux"})
			projects, _ := a.Load(dir, []string{filepath.Join(dir, "pyproject.toml")})
			got := ecosystem.AssessAll(context.Background(), a, projects)[0][0]
			if wantedFor(projects[0].Dependencies[0].EffectiveSpec, got) != tc.wanted || latestFor(got) != "2.0" {
				t.Errorf("Assess = %+v, want wanted %s latest 2.0", got, tc.wanted)
			}
			if g := strings.Join(projects[0].Platforms, " "); g != tc.platforms {
				t.Errorf("Platforms = %q, want %q", g, tc.platforms)
			}
			var listed, incompatible, compatible []string
			for _, v := range got.Versions {
				listed = append(listed, v.Version)
				switch v.Compat {
				case ecosystem.Incompatible:
					incompatible = append(incompatible, v.Version)
				case ecosystem.Compatible:
					compatible = append(compatible, v.Version)
				}
			}
			if g := strings.Join(compatible, " "); g != tc.compatible {
				t.Errorf("compatible = %q, want %q", g, tc.compatible)
			}
			if g := strings.Join(listed, " "); g != "2.0 1.8 1.5 1.0 0.9" {
				t.Errorf("Versions = %s", g)
			}
			if g := strings.Join(incompatible, " "); g != tc.incompatible {
				t.Errorf("incompatible = %q, want %q", g, tc.incompatible)
			}
			// What add chooses from is judged the same way.
			info, err := a.Package(context.Background(), projects[0], "lib")
			if err != nil {
				t.Fatal(err)
			}
			incompatible = nil
			for _, v := range info.Versions {
				if v.Compat == ecosystem.Incompatible {
					incompatible = append(incompatible, v.Version)
				}
			}
			if g := strings.Join(incompatible, " "); g != tc.incompatible {
				t.Errorf("Package: incompatible = %q, want %q", g, tc.incompatible)
			}
		})
	}
}

func TestRequiresPythonFromHTML(t *testing.T) {
	doer := hostsDoer(t, map[string]http.Handler{"api.osv.dev": noAdvisories, "pypi.org": htmlPage(`<a href="lib-1.0-py3-none-any.whl" data-requires-python="&gt;=3.7">lib-1.0-py3-none-any.whl</a>
<a href="lib-2.0-py3-none-any.whl" data-requires-python="&gt;=3.12">lib-2.0-py3-none-any.whl</a>`)})
	dir := writeTree(t, map[string]string{"pyproject.toml": "[project]\nname = \"p\"\nrequires-python = \">=3.9\"\ndependencies = [\"lib\"]\n"})
	a := New(Options{HTTP: doer, OSV: osv.New(osv.Options{HTTP: doer}), Env: noEnv, Home: filepath.Join(dir, "home"), GOOS: "linux"})
	projects, _ := a.Load(dir, []string{filepath.Join(dir, "pyproject.toml")})
	if got := ecosystem.AssessAll(context.Background(), a, projects)[0][0]; wantedFor(projects[0].Dependencies[0].EffectiveSpec, got) != "1.0" || latestFor(got) != "2.0" {
		t.Errorf("Assess = %+v", got)
	}
}

func TestLowerBound(t *testing.T) {
	for spec, want := range map[string]string{
		">=3.9":            "3.9",
		">=3.8, <4":        "3.8",
		"~=3.10":           "3.10",
		"^3.8":             "3.8",
		"==3.*":            "3",
		">=3.8,>=3.9":      "3.9",
		"^3.8 || ^4.1":     "3.8",
		"<4":               "",
		"*":                "",
		"":                 "",
		">=3.7,!=3.8.*,<4": "3.7",
		"nonsense!!":       "",
	} {
		got := lowerBound(spec)
		if (got == nil) != (want == "") || got != nil && got.String() != want {
			t.Errorf("lowerBound(%q) = %v, want %q", spec, got, want)
		}
	}
}

// uv's exclude-newer and pip's uploaded-prior-to hide versions uploaded
// after the cutoff from Latest and Wanted, and from Package, as the tools
// would not install them. A file with no upload time does not count.
func TestUploadLimits(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	old := timeNow
	timeNow = func() time.Time { return now }
	defer func() { timeNow = old }()
	page := pageWith("lib",
		pyFile{version: "1.0", uploaded: "2026-01-01T00:00:00Z"},
		pyFile{version: "1.1", uploaded: "2026-11-30T00:00:00Z"},
		pyFile{version: "1.2", uploaded: "2026-12-03T00:00:00Z"},
		pyFile{version: "1.3"},
	)
	for _, tc := range []struct {
		name     string
		files    map[string]string
		env      map[string]string
		manifest string
		latest   string
	}{
		{"no limit", map[string]string{"pyproject.toml": "[project]\nname = \"p\"\ndependencies = [\"lib>=1\"]\n[tool.uv]\n"}, nil, "pyproject.toml", "1.3"},
		{"exclude-newer date", map[string]string{"pyproject.toml": "[project]\nname = \"p\"\ndependencies = [\"lib>=1\"]\n[tool.uv]\nexclude-newer = \"2026-12-01T00:00:00Z\"\n"}, nil, "pyproject.toml", "1.1"},
		{"exclude-newer friendly duration", map[string]string{"pyproject.toml": "[project]\nname = \"p\"\ndependencies = [\"lib>=1\"]\n[tool.uv]\nexclude-newer = \"7 days\"\n"}, nil, "pyproject.toml", "1.0"},
		{"UV_EXCLUDE_NEWER", map[string]string{"pyproject.toml": "[project]\nname = \"p\"\ndependencies = [\"lib>=1\"]\n[tool.uv]\nexclude-newer = \"7 days\"\n"}, map[string]string{"UV_EXCLUDE_NEWER": "P2D"}, "pyproject.toml", "1.1"},
		{"user uv.toml", map[string]string{"pyproject.toml": "[project]\nname = \"p\"\ndependencies = [\"lib>=1\"]\n[tool.uv]\n", "home/.config/uv/uv.toml": "exclude-newer = \"PT36H\"\n"}, nil, "pyproject.toml", "1.1"},
		{"exclude-newer-package exempts", map[string]string{"pyproject.toml": "[project]\nname = \"p\"\ndependencies = [\"lib>=1\"]\n[tool.uv]\nexclude-newer = \"7 days\"\nexclude-newer-package = { Lib = false }\n"}, nil, "pyproject.toml", "1.3"},
		{"exclude-newer-package date", map[string]string{"pyproject.toml": "[project]\nname = \"p\"\ndependencies = [\"lib>=1\"]\n[tool.uv]\nexclude-newer-package = { lib = \"2026-12-02T00:00:00Z\" }\n"}, nil, "pyproject.toml", "1.1"},
		{"exclude-newer false", map[string]string{"pyproject.toml": "[project]\nname = \"p\"\ndependencies = [\"lib>=1\"]\n[tool.uv]\nexclude-newer = false\n", "home/.config/uv/uv.toml": "exclude-newer = \"7 days\"\n"}, nil, "pyproject.toml", "1.3"},
		{"pip uploaded-prior-to", map[string]string{"requirements.txt": "lib>=1\n"}, map[string]string{"PIP_UPLOADED_PRIOR_TO": "P3D"}, "requirements.txt", "1.1"},
		{"pip.conf uploaded-prior-to", map[string]string{"requirements.txt": "lib>=1\n", "home/.config/pip/pip.conf": "[install]\nuploaded-prior-to = 2026-06-01T00:00:00Z\n"}, nil, "requirements.txt", "1.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pypi := &jsonPages{pages: map[string]string{"lib": page}}
			doer := hostsDoer(t, map[string]http.Handler{"pypi.org": pypi, "api.osv.dev": noAdvisories})
			dir := writeTree(t, tc.files)
			a := New(Options{HTTP: doer, OSV: osv.New(osv.Options{HTTP: doer}), Env: func(k string) string { return tc.env[k] },
				Home: filepath.Join(dir, "home"), SystemConfigDir: filepath.Join(dir, "etc"), GOOS: "linux"})
			projects, _ := a.Load(dir, []string{filepath.Join(dir, tc.manifest)})
			got := ecosystem.AssessAll(context.Background(), a, projects)[0][0]
			if latestFor(got) != tc.latest || wantedFor(projects[0].Dependencies[0].EffectiveSpec, got) != tc.latest {
				t.Errorf("Assess = %+v, want %s", got, tc.latest)
			}
			// Versions keeps what the limit leaves out, marked Unlisted:
			// here, every version newer than the latest one allowed.
			if len(got.Versions) != 4 {
				t.Errorf("Versions = %+v, want all four", got.Versions)
			}
			for _, v := range got.Versions {
				if newer := newerVersion(v.Version, tc.latest); v.Unlisted != newer {
					t.Errorf("%s: Unlisted = %v, want %v", v.Version, v.Unlisted, newer)
				}
			}
			info, err := a.Package(context.Background(), projects[0], "lib")
			if err != nil || len(info.Versions) == 0 || info.Versions[0].Version != tc.latest {
				t.Errorf("Package = %+v, %v", info.Versions, err)
			}
		})
	}
}

// newerVersion reports whether a is a newer Python version than b.
func newerVersion(a, b string) bool { return ecosystem.Newer(Versioning{}, a, b) }

func TestParseCutoffs(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		in   string
		want time.Time
		ok   bool
	}{
		{"2006-12-02T02:07:43Z", time.Date(2006, 12, 2, 2, 7, 43, 0, time.UTC), true},
		{"2006-12-02", time.Date(2006, 12, 3, 0, 0, 0, 0, time.Local), true},
		{"24 hours", now.Add(-24 * time.Hour), true},
		{"1 week", now.Add(-7 * 24 * time.Hour), true},
		{"30 days", now.Add(-30 * 24 * time.Hour), true},
		{"1 day, 12 hours", now.Add(-36 * time.Hour), true},
		{"P7D", now.Add(-7 * 24 * time.Hour), true},
		{"PT24H", now.Add(-24 * time.Hour), true},
		{"P1W", now.Add(-7 * 24 * time.Hour), true},
		{"P1M", time.Time{}, false},
		{"2 months", time.Time{}, false},
		{"soon", time.Time{}, false},
	} {
		got, ok := parseUVCutoff(tc.in, now)
		if ok != tc.ok || !got.Equal(tc.want) {
			t.Errorf("parseUVCutoff(%q) = %v, %v; want %v, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
	for _, tc := range []struct {
		in   string
		want time.Time
		ok   bool
	}{
		{"P3D", now.Add(-72 * time.Hour), true},
		{"2023-01-01T00:00:00Z", time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC), true},
		{"2023-01-01", time.Date(2023, 1, 1, 0, 0, 0, 0, time.Local), true},
		{"PT3H", time.Time{}, false},
		{"3 days", time.Time{}, false},
	} {
		got, ok := parsePipCutoff(tc.in, now)
		if ok != tc.ok || !got.Equal(tc.want) {
			t.Errorf("parsePipCutoff(%q) = %v, %v; want %v, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}
