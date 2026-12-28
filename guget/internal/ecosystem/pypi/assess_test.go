package pypi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

type file struct {
	Filename string `json:"filename"`
	Yanked   any    `json:"yanked"`
}

// fakeIndex serves PEP 691 JSON project pages and counts requests.
type fakeIndex struct {
	t     *testing.T
	mu    sync.Mutex
	hits  map[string]int
	pages map[string]map[string]any
	auth  string
}

func (f *fakeIndex) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name := strings.Trim(strings.TrimPrefix(r.URL.Path, "/simple/"), "/")
	f.mu.Lock()
	f.hits[name]++
	f.mu.Unlock()
	if r.Header.Get("User-Agent") != ecosystem.UserAgent {
		f.t.Errorf("User-Agent = %q", r.Header.Get("User-Agent"))
	}
	if strings.HasPrefix(r.URL.Path, "/pypi/") {
		http.NotFound(w, r) // it has no JSON API
		return
	}
	if r.Header.Get("Accept") != simpleAccept {
		f.t.Errorf("Accept = %q", r.Header.Get("Accept"))
	}
	if f.auth != "" && r.Host != "pypi.org" && r.Header.Get("Authorization") != f.auth {
		http.Error(w, "who are you", http.StatusUnauthorized)
		return
	}
	page, ok := f.pages[name]
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", simpleJSON)
	json.NewEncoder(w).Encode(page)
}

func (f *fakeIndex) count(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits[name]
}

func pyPage(name string, versions []string, files ...file) map[string]any {
	page := map[string]any{"meta": map[string]any{"api-version": "1.1"}, "name": name, "files": files}
	if versions != nil {
		page["versions"] = versions
	}
	return page
}

// fakeOSV reports one advisory for requests 2.32.1.
type fakeOSV struct {
	mu      sync.Mutex
	queries []string
}

func (f *fakeOSV) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/v1/querybatch":
		var body struct {
			Queries []struct {
				Package struct{ Name, Ecosystem string } `json:"package"`
				Version string                           `json:"version"`
			} `json:"queries"`
		}
		data, _ := io.ReadAll(r.Body)
		json.Unmarshal(data, &body)
		var results []map[string]any
		for _, q := range body.Queries {
			f.mu.Lock()
			f.queries = append(f.queries, q.Package.Ecosystem+":"+q.Package.Name+"@"+q.Version)
			f.mu.Unlock()
			vulns := []map[string]string{}
			if q.Package.Name == "requests" && q.Version == "2.32.1" {
				vulns = append(vulns, map[string]string{"id": "GHSA-9wx4-h78v-vm56"})
			}
			results = append(results, map[string]any{"vulns": vulns})
		}
		json.NewEncoder(w).Encode(map[string]any{"results": results})
	case r.URL.Path == "/v1/vulns/GHSA-9wx4-h78v-vm56":
		fmt.Fprint(w, `{"id":"GHSA-9wx4-h78v-vm56","summary":"Requests Session object does not verify requests after making first request with verify=False","database_specific":{"severity":"MODERATE"},
		"affected":[{"package":{"ecosystem":"PyPI","name":"requests"},"ranges":[{"type":"ECOSYSTEM","events":[{"introduced":"0"},{"fixed":"2.32.2"}]}]}]}`)
	default:
		http.NotFound(w, r)
	}
}

func TestAssess(t *testing.T) {
	index := &fakeIndex{t: t, hits: map[string]int{}, auth: "Basic dTpw", pages: map[string]map[string]any{
		"requests": pyPage("requests", []string{"2.30.0", "2.31.0", "2.32.0", "2.32.1", "3.0.0b1"},
			file{"requests-2.31.0-py3-none-any.whl", false},
			file{"requests-2.32.0-py3-none-any.whl", "bad wheel"},
			file{"requests-2.32.0.tar.gz", false},
			file{"requests-2.32.1-py3-none-any.whl", "broken release"},
			file{"requests-2.32.1.tar.gz", true},
			file{"requests-3.0.0b1-py3-none-any.whl", false},
		),
		"old-api": pyPage("old-api", nil,
			file{"old_api-1.0.tar.gz", false},
			file{"old_api-1.1-py3-none-any.whl", false},
			file{"old-api-2.0a1.tar.gz", false},
		),
		"archived-thing": func() map[string]any {
			p := pyPage("archived-thing", []string{"1.0"}, file{"archived_thing-1.0.tar.gz", false})
			p["project-status"] = map[string]any{"status": "archived", "reason": "moved to new-thing"}
			return p
		}(),
		"flask": pyPage("flask", []string{"2.0.0", "2.3.3", "3.0.0"}),
	}}
	srv := httptest.NewServer(index)
	defer srv.Close()
	osvFake := &fakeOSV{}
	osvSrv := httptest.NewServer(osvFake)
	defer osvSrv.Close()

	host := strings.TrimPrefix(srv.URL, "http://")
	credentialed := "http://u:p@" + host + "/simple"
	dir := writeTree(t, map[string]string{
		"a/requirements.txt": "requests==2.32.1\nold_api\narchived-thing>=1.0\nmissing-pkg>=1\nflask>=2.0\n",
		"b/requirements.txt": "--index-url=" + credentialed + "\nRequests>=2.31,<3\n",
	})
	a := New(Options{
		HTTP: pypiAt(srv),
		OSV:  osv.New(osv.Options{HTTP: osvSrv.Client(), API: osvSrv.URL}),
		Env:  func(string) string { return "" },
		Home: t.TempDir(), SystemConfigDir: t.TempDir(), GOOS: "linux",
	})
	projects, warnings := a.Load(dir, []string{filepath.Join(dir, "a/requirements.txt"), filepath.Join(dir, "b/requirements.txt")})
	if len(warnings) > 0 || len(projects) != 2 {
		t.Fatalf("projects %d warnings %v", len(projects), warnings)
	}
	if projects[0].Dependencies[0].Source != DefaultIndex {
		t.Fatalf("Source = %q, want PyPI", projects[0].Dependencies[0].Source)
	}
	if projects[1].Dependencies[0].Source != "http://"+host+"/simple/" {
		t.Fatalf("Source = %q, want credentials removed", projects[0].Dependencies[0].Source)
	}

	out := ecosystem.AssessAll(context.Background(), a, projects)
	type row struct{ Wanted, Latest, Deprecated, Err string }
	got := func(i, j int) row {
		r := out[i][j]
		return row{wantedFor(projects[i].Dependencies[j].EffectiveSpec, r), latestFor(r), r.Deprecated, r.Err}
	}
	cases := []struct {
		i, j int
		want row
	}{
		// An exact pin may select a yanked release, which then stays listed
		// for it, so the stable policy does not move it either.
		{0, 0, row{"2.32.1", "2.32.1", "yanked: broken release", ""}},
		{0, 1, row{"1.1", "1.1", "", ""}}, // no spec: the newest release
		{0, 2, row{"1.0", "1.0", "project is archived: moved to new-thing", ""}},
		{0, 3, row{"", "", "", "missing-pkg is not on pypi.org"}},
		{0, 4, row{"3.0.0", "3.0.0", "", ""}},
		{1, 0, row{"2.32.0", "2.32.0", "", ""}}, // 2.32.1 is yanked, 3.0.0b1 is a pre-release
	}
	for _, tc := range cases {
		if g := got(tc.i, tc.j); g != tc.want {
			t.Errorf("out[%d][%d] = %+v, want %+v", tc.i, tc.j, g, tc.want)
		}
	}
	// The exact pin keeps its yanked 2.32.1 listed (PEP 592); for the
	// range, a yanked version is Unlisted.
	for _, tc := range []struct {
		i    int
		want bool
	}{{0, false}, {1, true}} {
		for _, v := range out[tc.i][0].Versions {
			if v.Version == "2.32.1" && (v.Unlisted != tc.want || !strings.HasPrefix(v.Deprecated, "yanked")) {
				t.Errorf("out[%d][0] 2.32.1 = %+v, want Unlisted %v and yanked", tc.i, v, tc.want)
			}
		}
	}
	adv := out[0][0].Advisories
	if len(adv) != 1 || adv[0].Severity != "moderate" || adv[0].Fixed != "2.32.2" || adv[0].URL != "https://github.com/advisories/GHSA-9wx4-h78v-vm56" {
		t.Errorf("advisories = %+v", adv)
	}
	if out[1][0].Advisories == nil || len(out[1][0].Advisories) != 0 {
		t.Errorf("Requests>=2.31 advisories = %#v, want empty", out[1][0].Advisories)
	}
	// Names are normalized.
	// Packages from the private index are never sent to OSV.
	// A package no lockfile pins is checked at the newest version it allows.
	wantQueries := []string{"PyPI:requests@2.32.1", "PyPI:old-api@1.1", "PyPI:archived-thing@1.0", "PyPI:flask@3.0.0"}
	if !reflect.DeepEqual(osvFake.queries, wantQueries) {
		t.Errorf("OSV queries = %v, want %v", osvFake.queries, wantQueries)
	}
	if n := index.count("requests"); n != 2 {
		t.Errorf("requests fetched %d times, want once per index", n)
	}

	// A second Assess answers from the cache, but retries failures.
	ecosystem.AssessAll(context.Background(), a, projects)
	if n := index.count("requests"); n != 2 {
		t.Errorf("requests fetched %d times after a second Assess", n)
	}
	if n := index.count("missing-pkg"); n != 1 {
		t.Errorf("missing-pkg fetched %d times, want the not-found answer cached", n)
	}
}

// TestAssessHTMLIndex reads a PEP 503 HTML page from an index without the
// JSON API, as pip and uv do, and refuses an answer that is neither.
func TestAssessHTMLIndex(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/odd/") {
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, "hello")
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<html><body>
<a href="../../files/rich-13.0.0-py3-none-any.whl#sha256=ab">rich-13.0.0-py3-none-any.whl</a>
<A HREF='/files/rich-13.7.1.tar.gz' data-yanked="">rich-13.7.1.tar.gz</A>
<a href="/files/rich-13.5.0.tar.gz" data-requires-python="&gt;=3.8">rich-13.5.0.tar.gz</a>
</body></html>`)
	}))
	defer srv.Close()
	osvSrv := httptest.NewServer(&fakeOSV{})
	defer osvSrv.Close()
	a := New(Options{HTTP: srv.Client(), Index: srv.URL + "/simple", OSV: osv.New(osv.Options{HTTP: osvSrv.Client(), API: osvSrv.URL}), Env: noEnv, Home: t.TempDir()})
	project := ecosystem.Project{Dependencies: []ecosystem.Dependency{
		{Name: "rich", Spec: ">=13", EffectiveSpec: ">=13", Source: srv.URL + "/simple/"},
		{Name: "odd", Spec: ">=1", EffectiveSpec: ">=1", Source: srv.URL + "/simple/"},
	}}
	out := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{project})
	if r := out[0][0]; r.Err != "" || latestFor(r) != "13.5.0" || wantedFor(">=13", r) != "13.5.0" {
		t.Errorf("rich = %+v, want 13.5.0 with 13.7.1 yanked", r)
	}
	want := "index " + srv.URL + "/simple/ answered odd with \"text/plain\", not a simple API page"
	if out[0][1].Err != want {
		t.Errorf("Err = %q, want %q", out[0][1].Err, want)
	}
}

func TestAssessCanceledAndLocal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()
	osvSrv := httptest.NewServer(&fakeOSV{})
	defer osvSrv.Close()
	a := New(Options{HTTP: srv.Client(), OSV: osv.New(osv.Options{HTTP: osvSrv.Client(), API: osvSrv.URL}), Env: noEnv, Home: t.TempDir()})
	project := ecosystem.Project{Dependencies: []ecosystem.Dependency{
		{Name: "rich", Spec: ">=13", EffectiveSpec: ">=13", Source: srv.URL + "/simple/"},
		{Name: "acme-core", Edit: ecosystem.EditSupport{Reason: "workspace member"}},
	}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	out := ecosystem.AssessAll(ctx, a, []ecosystem.Project{project})
	if out[0][0].Err != "canceled" {
		t.Errorf("Err = %q", out[0][0].Err)
	}
	if r := out[0][1]; r.Err != "" || len(r.Versions) != 0 || r.Advisories == nil {
		t.Errorf("local dependency assessed: %+v", r)
	}
}

func TestFileVersion(t *testing.T) {
	cases := map[string]string{
		"requests-2.31.0-py3-none-any.whl":                 "2.31.0",
		"zope.interface-6.0-cp311-cp311-manylinux.whl":     "6.0",
		"zope.interface-6.0.tar.gz":                        "6.0",
		"django-rest-framework-3.14.0.tar.gz":              "3.14.0",
		"setuptools-0.6c11-py2.7.egg":                      "0.6c11",
		"django_rest_framework-3.15.0.zip":                 "3.15.0",
		"something.exe":                                    "",
		"Django_REST_Framework-3.16.0rc1-py3-none-any.whl": "3.16.0rc1",
	}
	for name, want := range cases {
		project := "zope.interface"
		if strings.Contains(strings.ToLower(name), "rest") {
			project = "django-rest-framework"
		}
		if got := fileVersion(project, name); got != want {
			t.Errorf("fileVersion(%q) = %q, want %q", name, got, want)
		}
	}
}

// pypiAt sends requests for https://pypi.org to srv, as if it were PyPI.
func pypiAt(srv *httptest.Server) ecosystem.HTTPDoer {
	return doerFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "pypi.org" {
			target, _ := url.Parse(srv.URL)
			req = req.Clone(req.Context())
			req.URL.Scheme, req.URL.Host, req.Host = target.Scheme, target.Host, "pypi.org"
		}
		return srv.Client().Do(req)
	})
}

type doerFunc func(*http.Request) (*http.Response, error)

func (f doerFunc) Do(req *http.Request) (*http.Response, error) { return f(req) }

func TestAssessAdvisoryFailureKeepsVersions(t *testing.T) {
	index := &fakeIndex{t: t, hits: map[string]int{}, pages: map[string]map[string]any{
		"rich": pyPage("rich", []string{"13.0.0", "13.7.1"}),
	}}
	srv := httptest.NewServer(index)
	defer srv.Close()
	osvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	defer osvSrv.Close()
	a := New(Options{HTTP: pypiAt(srv), OSV: osv.New(osv.Options{HTTP: osvSrv.Client(), API: osvSrv.URL}), Env: noEnv, Home: t.TempDir()})
	project := ecosystem.Project{Dependencies: []ecosystem.Dependency{{Name: "rich", Spec: ">=13", EffectiveSpec: ">=13", Resolved: "13.0.0", Source: DefaultIndex}}}
	r := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{project})[0][0]
	if r.Err != "" || wantedFor(">=13", r) != "13.7.1" || latestFor(r) != "13.7.1" || !strings.Contains(r.AdvisoryErr, "503") {
		t.Errorf("assessment = %+v", r)
	}
}

func TestPublicIndex(t *testing.T) {
	for index, want := range map[string]bool{
		"https://pypi.org/simple/":           true,
		"https://pypi.org/simple":            true,
		"https://PyPI.org/simple/":           true,
		"https://pypi.python.org/simple/":    true,
		"http://pypi.org/simple/":            false,
		"https://pypi.org.evil.test/simple/": false,
		"https://pypi.example.com/simple/":   false,
		"https://mirror.test/pypi/simple/":   false,
		"https://pypi.org/custom/":           false,
		"https://u:p@pypi.org/simple/":       false,
		"":                                   false,
	} {
		if got := publicIndex(index); got != want {
			t.Errorf("publicIndex(%q) = %v", index, got)
		}
	}
}

// noEnv is an empty environment, so a test never reads the user's.
func noEnv(string) string { return "" }

// Every build takes the newest version of a [build-system] requirement its
// range allows, whatever the lockfile has of the package: the project is at
// that version, and nothing is left to lock.
func TestABuildRequirementIsAtTheNewestVersionItAllows(t *testing.T) {
	lock := lockOf(rootPackage("setuptools"), locked("setuptools", "70.0"))
	for requires, want := range map[string]string{
		`"setuptools"`:            "80.0",
		`"setuptools>=61"`:        "80.0",
		`"setuptools>=61,<75"`:    "70.0",
		`"setuptools==61.0"`:      "61.0",
		`"setuptools>=61,!=80.*"`: "70.0",
	} {
		index := newWheelIndex(t, map[string][]release{"setuptools": {{version: "61.0"}, {version: "70.0"}, {version: "80.0"}}})
		_, p, got := assessed(t, context.Background(), index, http.NotFoundHandler(), map[string]string{
			"pyproject.toml": uvProject(`"setuptools>=61"`, "[build-system]\nrequires = ["+requires+"]\n"), "uv.lock": lock})
		for i, d := range p.Dependencies {
			at := d.Resolved
			if at == "" {
				at = got[i].Resolved
			}
			if d.Kind != "build-system" {
				if at != "70.0" {
					t.Errorf("%s: the declared package is at %q, not the locked 70.0", requires, at)
				}
				continue
			}
			if at != want || got[i].AdvisoryVersion != "" {
				t.Errorf("%s is at %q, want %q (advisory version %q)", requires, at, want, got[i].AdvisoryVersion)
			}
		}
	}
}
