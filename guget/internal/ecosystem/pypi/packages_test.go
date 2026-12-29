package pypi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// twoIndexes serves pypi.org from public and corp.test from private, and
// fails the test on a request to any other host.
func twoIndexes(t *testing.T, public, private http.Handler) ecosystem.HTTPDoer {
	pub := httptest.NewServer(public)
	t.Cleanup(pub.Close)
	priv := httptest.NewServer(private)
	t.Cleanup(priv.Close)
	return doerFunc(func(req *http.Request) (*http.Response, error) {
		var srv *httptest.Server
		switch req.URL.Host {
		case "pypi.org":
			srv = pub
		case "corp.test":
			srv = priv
		default:
			t.Errorf("unexpected request to %s", req.URL)
			return nil, http.ErrNotSupported
		}
		req = req.Clone(req.Context())
		req.URL.Scheme, req.URL.Host = "http", strings.TrimPrefix(srv.URL, "http://")
		return srv.Client().Do(req)
	})
}

// managerAdapter loads the project at dir/<manifest> with doer for HTTP and
// no machine configuration.
func managerAdapter(t *testing.T, doer ecosystem.HTTPDoer, files map[string]string, manifest string) (*Adapter, ecosystem.Project) {
	t.Helper()
	dir := writeTree(t, files)
	a := New(Options{HTTP: doer, Env: func(string) string { return "" },
		Home: filepath.Join(dir, "home"), SystemConfigDir: filepath.Join(dir, "etc"), GOOS: "linux"})
	path := filepath.Join(dir, filepath.FromSlash(manifest))
	projects, warnings := a.Load(dir, []string{path})
	if warnings = unexpected(warnings); len(warnings) > 0 {
		t.Fatal(warnings)
	}
	for _, p := range projects {
		if p.Manifest == path {
			return a, p
		}
	}
	t.Fatalf("no project at %s", path)
	return nil, ecosystem.Project{}
}

func corpPackages() map[string][]release {
	return map[string][]release{
		"Corp.Utils": {
			{version: "1.0", uploaded: "2024-01-02T03:04:05Z", meta: []string{"Author: Ada Lovelace", "License-Expression: MIT", "Project-URL: Source, https://git.corp.test/utils", "Project-URL: Homepage, https://docs.corp.test/utils"},
				requires: []string{"requests>=2", `rich; python_version < "3.12" and extra == "pretty"`, `PySocks; extra == "socks" or extra == "all"`}},
			{version: "1.1", yanked: "broken build", uploaded: "2024-02-02T03:04:05Z"},
			{version: "2.0b1", uploaded: "2024-03-02T03:04:05Z", meta: []string{"Author-email: \"Grace Hopper\" <grace@corp.test>, ops@corp.test"}},
			{version: "2.0b2", noMetadata: true},
		},
	}
}

func TestPackageFromPrivateIndex(t *testing.T) {
	for _, html := range []bool{false, true} {
		t.Run(map[bool]string{false: "json", true: "html"}[html], func(t *testing.T) {
			private := newWheelIndex(t, corpPackages())
			private.htmlOnly = html
			public := newWheelIndex(t, map[string][]release{"corp-utils": {{version: "9.9"}}})
			a, p := managerAdapter(t, twoIndexes(t, public, private), map[string]string{
				"requirements.txt": "--extra-index-url https://corp.test/simple\ncorp-utils==1.1\n",
			}, "requirements.txt")

			info, err := a.Package(context.Background(), p, "corp_utils")
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, v := range info.Versions {
				got = append(got, v.Version+"|"+v.Deprecated+"|"+map[bool]string{true: "pre"}[v.Prerelease])
			}
			// 1.1 is yanked but pinned, so it stays, marked.
			want := []string{"2.0b2||pre", "2.0b1||pre", "1.1|yanked: broken build|", "1.0||"}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("versions = %v, want %v", got, want)
			}
			if info.Source != "https://corp.test/simple/" || info.Name != "Corp.Utils" {
				t.Errorf("Source %q, Name %q", info.Source, info.Name)
			}
			// Metadata comes from the latest final release, 1.0.
			if !reflect.DeepEqual(info.Authors, []string{"Ada Lovelace"}) || info.License != "MIT" ||
				info.Repository != "https://git.corp.test/utils" || info.Homepage != "https://docs.corp.test/utils" {
				t.Errorf("metadata = %+v", info)
			}
			wantTime := time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)
			if html {
				wantTime = time.Time{} // HTML pages carry no upload times
			}
			if !info.Versions[3].Published.Equal(wantTime) {
				t.Errorf("1.0 published %v, want %v", info.Versions[3].Published, wantTime)
			}
			if public.count("/simple/corp-utils/") != 0 {
				t.Error("the private package was looked up on PyPI")
			}
		})
	}
}

func TestPackageLeavesOutYankedUnlessPinned(t *testing.T) {
	private := newWheelIndex(t, corpPackages())
	a, p := managerAdapter(t, twoIndexes(t, newWheelIndex(t, nil), private), map[string]string{
		"requirements.txt": "--index-url https://corp.test/simple\ncorp-utils>=1.0\n",
	}, "requirements.txt")
	info, err := a.Package(context.Background(), p, "corp-utils")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range info.Versions {
		if v.Version == "1.1" {
			t.Errorf("yanked 1.1 listed: %+v", v)
		}
	}
	if len(info.Versions) != 3 {
		t.Errorf("versions = %+v", info.Versions)
	}
}

func TestPackageFromPyPIUsesTheJSONAPI(t *testing.T) {
	public := newWheelIndex(t, map[string][]release{
		"requests": {{version: "2.31.0", uploaded: "2023-05-22T15:12:44Z"}, {version: "2.32.0", summary: "HTTP for Humans."}},
	})
	public.jsonAPI = true
	public.status = map[string]string{"requests": "deprecated"}
	a, p := managerAdapter(t, twoIndexes(t, public, newWheelIndex(t, nil)), map[string]string{
		"requirements.txt": "requests>=2\n",
	}, "requirements.txt")
	info, err := a.Package(context.Background(), p, "Requests")
	if err != nil {
		t.Fatal(err)
	}
	if info.Name != "requests" || info.Description != "HTTP for Humans." || info.License != "MIT" ||
		!reflect.DeepEqual(info.Authors, []string{"Ada"}) || info.Repository != "https://github.com/example/requests" {
		t.Errorf("info = %+v", info)
	}
	if info.Source != DefaultIndex || info.Deprecated != "project is deprecated: see the docs" {
		t.Errorf("Source %q, Deprecated %q", info.Source, info.Deprecated)
	}
	if n := public.count("/pypi/requests/json"); n != 1 {
		t.Errorf("JSON API asked %d times", n)
	}
	for path := range public.hits {
		if strings.HasSuffix(path, ".metadata") {
			t.Errorf("fetched %s; PyPI's metadata comes from the JSON API", path)
		}
	}
}

func TestSearchIsAnExactLookup(t *testing.T) {
	private := newWheelIndex(t, corpPackages())
	public := newWheelIndex(t, map[string][]release{"rich": {{version: "13.7.1", summary: "Rich text"}, {version: "14.0b1", summary: "Rich text"}}})
	public.jsonAPI = true
	a, p := managerAdapter(t, twoIndexes(t, public, private), map[string]string{
		"pyproject.toml": "[project]\nname = \"p\"\ndependencies = []\n[tool.uv]\nextra-index-url = [\"https://corp.test/simple\"]\n",
		"uv.lock":        "version = 1\n",
	}, "pyproject.toml")
	ctx := context.Background()

	got, err := a.Search(ctx, p, "corp-utils", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Latest != "1.0" || got[0].Source != "https://corp.test/simple/" || got[0].Name != "Corp.Utils" {
		t.Errorf("corp-utils = %+v", got)
	}
	if public.count("/simple/corp-utils/") != 0 {
		t.Error("a package the private index has was looked up on PyPI")
	}

	got, err = a.Search(ctx, p, " rich ", 20)
	if err != nil || len(got) != 1 || got[0].Latest != "13.7.1" || got[0].Source != DefaultIndex || got[0].Description != "Rich text" {
		t.Errorf("rich = %+v, %v", got, err)
	}
	if private.count("/simple/rich/") != 1 {
		t.Error("the private index was not asked first")
	}

	got, err = a.Search(ctx, p, "nothing-here", 20)
	if err != nil || len(got) != 0 {
		t.Errorf("missing package = %+v, %v", got, err)
	}
	_, err = a.Search(ctx, p, "http client", 20)
	if err == nil || !strings.Contains(err.Error(), "no search service") {
		t.Errorf("free-text query: %v", err)
	}
}

func TestDependenciesSplitExtrasAndMarkers(t *testing.T) {
	private := newWheelIndex(t, corpPackages())
	a, p := managerAdapter(t, twoIndexes(t, newWheelIndex(t, nil), private), map[string]string{
		"requirements.txt": "--index-url https://corp.test/simple\ncorp-utils\n",
	}, "requirements.txt")
	ctx := context.Background()
	deps, err := a.Dependencies(ctx, p, "corp-utils", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	want := []ecosystem.DeclaredDependency{
		{Name: "requests", Spec: ">=2", Kind: "dependencies"},
		{Name: "rich", Kind: "pretty", Condition: `python_version < "3.12"`},
		{Name: "PySocks", Kind: "socks"},
		{Name: "PySocks", Kind: "all"},
	}
	if !reflect.DeepEqual(deps, want) {
		t.Errorf("deps = %+v\nwant %+v", deps, want)
	}
	if _, err := a.Dependencies(ctx, p, "corp-utils", "2.0b2"); err == nil || !strings.Contains(err.Error(), "PEP 658") {
		t.Errorf("no metadata: %v", err)
	}
	if _, err := a.Package(ctx, p, "nothing-here"); !errors.Is(err, ecosystem.ErrPackageNotFound) {
		t.Errorf("missing project: %v", err)
	}
	if _, err := a.Dependencies(ctx, p, "corp-utils", "3.0"); err == nil || !strings.Contains(err.Error(), "is not on corp.test") {
		t.Errorf("missing version: %v", err)
	}
}

func TestDependenciesFromPyPI(t *testing.T) {
	public := newWheelIndex(t, map[string][]release{"requests": {{version: "2.31.0", requires: []string{"idna>=2.5", `PySocks!=1.5.7,>=1.5.6; extra == "socks"`}}, {version: "2.32.0"}}})
	public.jsonAPI = true
	a, p := managerAdapter(t, twoIndexes(t, public, newWheelIndex(t, nil)), map[string]string{"requirements.txt": "requests\n"}, "requirements.txt")
	deps, err := a.Dependencies(context.Background(), p, "requests", "2.31.0")
	if err != nil {
		t.Fatal(err)
	}
	want := []ecosystem.DeclaredDependency{{Name: "idna", Spec: ">=2.5", Kind: "dependencies"}, {Name: "PySocks", Spec: "!=1.5.7,>=1.5.6", Kind: "socks"}}
	if !reflect.DeepEqual(deps, want) {
		t.Errorf("deps = %+v", deps)
	}
	if public.count("/pypi/requests/2.31.0/json") != 1 {
		t.Errorf("hits = %v", public.hits)
	}
}

func TestCoreMetadataCredentialsStayOnTheIndexHost(t *testing.T) {
	var sawAuth []string
	files := newWheelIndex(t, corpPackages())
	index := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth = append(sawAuth, r.URL.Path+" "+r.Header.Get("Authorization"))
		if strings.HasPrefix(r.URL.Path, "/simple/") {
			w.Header().Set("Content-Type", simpleJSON)
			w.Write([]byte(`{"meta":{"api-version":"1.1"},"name":"corp-utils","files":[{"filename":"Corp_Utils-1.0-py3-none-any.whl","url":"https://pypi.org/files/Corp_Utils-1.0-py3-none-any.whl","hashes":{},"core-metadata":true}]}`))
			return
		}
		http.NotFound(w, r)
	})
	// The file lives on another host, pypi.org here, which must not see
	// the index's credentials.
	var fileAuth []string
	fileHost := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fileAuth = append(fileAuth, r.Header.Get("Authorization"))
		files.ServeHTTP(w, r)
	})
	a, p := managerAdapter(t, twoIndexes(t, fileHost, index), map[string]string{
		"requirements.txt": "--index-url https://u:secret@corp.test/simple\ncorp-utils\n",
	}, "requirements.txt")
	if _, err := a.Dependencies(context.Background(), p, "corp-utils", "1.0"); err != nil {
		t.Fatal(err)
	}
	if len(sawAuth) != 1 || !strings.HasSuffix(sawAuth[0], "Basic dTpzZWNyZXQ=") {
		t.Errorf("index requests: %v", sawAuth)
	}
	if !reflect.DeepEqual(fileAuth, []string{""}) {
		t.Errorf("file host saw Authorization %q", fileAuth)
	}
	if n := files.count("/files/Corp_Utils-1.0-py3-none-any.whl.metadata"); n != 1 {
		t.Errorf("metadata fetched %d times", n)
	}
}

func TestPackageOfAnUnloadedProjectReadsItsManifest(t *testing.T) {
	private := newWheelIndex(t, corpPackages())
	dir := writeTree(t, map[string]string{"requirements.txt": "--index-url https://corp.test/simple\n"})
	a := New(Options{HTTP: twoIndexes(t, newWheelIndex(t, nil), private), Env: func(string) string { return "" },
		Home: filepath.Join(dir, "home"), SystemConfigDir: filepath.Join(dir, "etc"), GOOS: "linux"})
	p := ecosystem.Project{Ecosystem: ecosystem.PyPI, Manifest: filepath.Join(dir, "requirements.txt"), Tool: "pip"}
	info, err := a.Package(context.Background(), p, "corp-utils")
	if err != nil || info.Source != "https://corp.test/simple/" {
		t.Errorf("info = %+v, %v", info, err)
	}
}

func TestSplitExtras(t *testing.T) {
	cases := []struct {
		marker    string
		extras    []string
		condition string
	}{
		{`extra == "socks"`, []string{"socks"}, ""},
		{`extra=='socks'`, []string{"socks"}, ""},
		{`python_version < "3.8" and extra == "test"`, []string{"test"}, `python_version < "3.8"`},
		{`extra == "a" or extra == "b"`, []string{"a", "b"}, ""},
		{`(extra == "a" or extra == "b") and sys_platform == "win32"`, []string{"a", "b"}, `sys_platform == "win32"`},
		{`sys_platform == "win32" and (python_version < "3.8" or python_version > "3.11") and extra == "x"`, []string{"x"}, `sys_platform == "win32" and (python_version < "3.8" or python_version > "3.11")`},
		{`python_version < "3.8"`, nil, `python_version < "3.8"`},
		{`python_version < "3.8" or extra == "x"`, nil, `python_version < "3.8" or extra == "x"`},
		{`"linux" in sys_platform and extra == "x"`, []string{"x"}, `"linux" in sys_platform`},
		{`os_name not in "nt" and extra == "x"`, []string{"x"}, `os_name not in "nt"`},
		{`this is not a marker`, nil, `this is not a marker`},
		{``, nil, ``},
	}
	for _, tc := range cases {
		extras, condition := splitExtras(tc.marker)
		if !reflect.DeepEqual(extras, tc.extras) || condition != tc.condition {
			t.Errorf("splitExtras(%q) = %q, %q; want %q, %q", tc.marker, extras, condition, tc.extras, tc.condition)
		}
	}
}

func TestParseSimpleHTML(t *testing.T) {
	doc := parseSimpleHTML([]byte(`<!DOCTYPE html><html><head>
<meta name="pypi:project-status" content="quarantined">
<meta name="pypi:project-status-reason" content="malware &amp; more">
</head><body><!-- <a href="nope.whl">nope</a> -->
<a href="/f/x-1.0.tar.gz#sha256=1" data-requires-python="&gt;=3.8">x-1.0.tar.gz</a>
<a data-yanked href='x-1.1-py3-none-any.whl' data-dist-info-metadata="sha256=ab">x-1.1-py3-none-any.whl</a>
<a href=x-1.2.zip data-yanked="bad &quot;tag&quot;" data-core-metadata=false></a>
<a name="anchor">no href</a>
</body></html>`))
	var got []string
	for _, f := range doc.Files {
		got = append(got, f.Filename+"|"+f.URL+"|"+string(f.Yanked)+"|"+string(f.CoreMetadata))
	}
	want := []string{
		"x-1.0.tar.gz|/f/x-1.0.tar.gz#sha256=1||",
		"x-1.1-py3-none-any.whl|x-1.1-py3-none-any.whl|true|true",
		`x-1.2.zip|x-1.2.zip|"bad \"tag\""|`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("files = %q", got)
	}
	if doc.ProjectStatus == nil || doc.ProjectStatus.Status != "quarantined" || doc.ProjectStatus.Reason != "malware & more" {
		t.Errorf("status = %+v", doc.ProjectStatus)
	}
}

func TestRegistries(t *testing.T) {
	cases := []struct {
		name, manifest string
		files          map[string]string
		want           []ecosystem.Registry
	}{
		{
			name: "uv", manifest: "pyproject.toml",
			files: map[string]string{
				"pyproject.toml": "[project]\nname = \"p\"\n\n[[tool.uv.index]]\nname = \"corp\"\nurl = \"https://u:p@corp.test/simple\"\n\n[[tool.uv.index]]\nname = \"pinned\"\nurl = \"https://pinned.test/simple\"\nexplicit = true\n",
				"uv.lock":        "version = 1\n",
			},
			want: []ecosystem.Registry{
				{Name: "pypi", URL: DefaultIndex, Scope: "all", Public: true},
				{Name: "corp", URL: "https://corp.test/simple/", Scope: "all", Authenticated: true, ConfiguredIn: "@/pyproject.toml"},
				{Name: "pinned", URL: "https://pinned.test/simple/", Scope: "only packages that name it", ConfiguredIn: "@/pyproject.toml"},
			},
		},
		{
			name: "poetry", manifest: "pyproject.toml",
			files: map[string]string{
				"pyproject.toml": "[tool.poetry]\nname = \"p\"\n[tool.poetry.dependencies]\npython = \"^3.9\"\n\n[[tool.poetry.source]]\nname = \"corp\"\nurl = \"https://corp.test/simple\"\npriority = \"supplemental\"\n",
			},
			want: []ecosystem.Registry{
				{Name: "pypi", URL: DefaultIndex, Scope: "all", Public: true},
				{Name: "corp", URL: "https://corp.test/simple/", Scope: "packages the primary sources do not have", ConfiguredIn: "@/pyproject.toml"},
			},
		},
		{
			name: "requirements", manifest: "requirements.txt",
			files: map[string]string{
				"requirements.txt":          "-i https://corp.test/simple\n--extra-index-url https://pypi.org/simple\nx\n",
				"home/.config/pip/pip.conf": "[global]\nextra-index-url = https://other.test/simple\n",
			},
			want: []ecosystem.Registry{
				{Name: "pypi", URL: DefaultIndex, Scope: "all", Public: true, ConfiguredIn: "@/requirements.txt"},
				{URL: "https://corp.test/simple/", Scope: "all, searched together with PyPI (dependency confusion risk)", ConfiguredIn: "@/requirements.txt"},
				{URL: "https://other.test/simple/", Scope: "all, searched together with PyPI (dependency confusion risk)", ConfiguredIn: "@/home/.config/pip/pip.conf"},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, p := managerAdapter(t, nil, tc.files, tc.manifest)
			dir := filepath.Dir(p.Manifest)
			got := a.Registries(p)
			for i := range tc.want {
				tc.want[i].ConfiguredIn = filepath.FromSlash(strings.Replace(tc.want[i].ConfiguredIn, "@", filepath.ToSlash(dir), 1))
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Registries =\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}
}
