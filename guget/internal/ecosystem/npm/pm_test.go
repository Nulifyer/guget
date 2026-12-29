package npm

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// pmRegistry serves package documents and, when search is set, the search
// endpoint. It records every request path and Authorization header.
type pmRegistry struct {
	*httptest.Server
	mu       sync.Mutex
	requests []string
	auth     []string
}

func newPMRegistry(t *testing.T, docs map[string]string, search string) *pmRegistry {
	t.Helper()
	r := &pmRegistry{}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		r.requests = append(r.requests, req.URL.RequestURI())
		r.auth = append(r.auth, req.Header.Get("Authorization"))
		r.mu.Unlock()
		if req.URL.Path == "/-/v1/search" {
			if search == "" {
				http.NotFound(w, req)
				return
			}
			io.WriteString(w, search)
			return
		}
		name := strings.Replace(strings.TrimPrefix(req.URL.EscapedPath(), "/"), "%2F", "/", 1)
		doc, ok := docs[name]
		if !ok {
			http.NotFound(w, req)
			return
		}
		io.WriteString(w, doc)
	}))
	t.Cleanup(r.Close)
	return r
}

func (r *pmRegistry) saw() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string{}, r.requests...)
}

func TestSearchAsksTheDefaultRegistry(t *testing.T) {
	reg := newPMRegistry(t, nil, `{"objects":[
		{"package":{"name":"left-pad","version":"1.3.0","description":"String left pad"},"downloads":{"monthly":900,"weekly":200}},
		{"package":{"name":"left-pad-x","version":"0.1.0","description":"Old","deprecated":"use left-pad"}},
		{"package":{"name":"third","version":"1.0.0"}}
	],"total":3}`)
	a, p := toolProject(t, "npm", map[string]string{"package.json": `{"name":"p"}`, ".npmrc": "registry=" + reg.URL + "/\n"})
	got, err := a.Search(context.Background(), p, "left pad", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Name != "left-pad" || got[0].Latest != "1.3.0" || got[0].Downloads != 900 || got[0].Source != reg.URL+"/" || got[1].Deprecated != "use left-pad" {
		t.Errorf("results = %+v", got)
	}
	if saw := reg.saw(); len(saw) != 1 || saw[0] != "/-/v1/search?text=left+pad&size=2" {
		t.Errorf("requests = %v", saw)
	}
}

// A search for a package's exact name shows that package first, even when
// the registry's search ranks it low or leaves it out (the third review's
// hunch: "left-pad" offered "pad-left" first).
func TestSearchPutsTheExactNameFirst(t *testing.T) {
	reg := newPMRegistry(t, map[string]string{"left-pad": leftPadFull}, `{"objects":[
		{"package":{"name":"pad-left","version":"2.1.0"}},
		{"package":{"name":"left-pad-x","version":"0.1.0"}}
	],"total":2}`)
	a, p := toolProject(t, "npm", map[string]string{"package.json": `{"name":"p"}`, ".npmrc": "registry=" + reg.URL + "/\n"})
	got, err := a.Search(context.Background(), p, "left-pad", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Name != "left-pad" || got[0].Latest != "1.3.0" || got[0].Source != reg.URL+"/" || got[1].Name != "pad-left" {
		t.Errorf("results = %+v", got)
	}
	// One extra request, for the name, on the registry the search asked.
	if saw := reg.saw(); len(saw) != 2 || saw[0] != "/-/v1/search?text=left-pad&size=2" || saw[1] != "/left-pad" {
		t.Errorf("requests = %v", saw)
	}

	// A name the search did return moves to the top without a lookup.
	reg = newPMRegistry(t, nil, `{"objects":[
		{"package":{"name":"pad-left","version":"2.1.0"}},
		{"package":{"name":"left-pad","version":"1.3.0"}}
	],"total":2}`)
	a, p = toolProject(t, "npm", map[string]string{"package.json": `{"name":"p"}`, ".npmrc": "registry=" + reg.URL + "/\n"})
	got, err = a.Search(context.Background(), p, "left-pad", 10)
	if err != nil || len(got) != 2 || got[0].Name != "left-pad" || got[1].Name != "pad-left" {
		t.Errorf("results = %+v, %v", got, err)
	}
	if saw := reg.saw(); len(saw) != 1 {
		t.Errorf("requests = %v", saw)
	}

	// No such package: the search's own results stay.
	got, err = a.Search(context.Background(), p, "no-such-pad", 10)
	if err != nil || len(got) != 2 || got[0].Name != "pad-left" {
		t.Errorf("results = %+v, %v", got, err)
	}
}

// The exact-name lookup of a scoped query goes to the scope's registry
// only, the one its search went to, with its credential.
func TestSearchLooksUpAnExactScopedNameOnlyOnItsRegistry(t *testing.T) {
	public := newPMRegistry(t, nil, `{"objects":[]}`)
	private := newPMRegistry(t, map[string]string{"@corp/ui": `{"name":"@corp/ui","dist-tags":{"latest":"2.0.0"},"versions":{"2.0.0":{}}}`}, `{"objects":[{"package":{"name":"@corp/ui-kit","version":"1.0.0"}}]}`)
	a, p := toolProject(t, "npm", map[string]string{
		"package.json": `{"name":"p"}`,
		".npmrc":       "registry=" + public.URL + "/\n@corp:registry=" + private.URL + "/\n//" + strings.TrimPrefix(private.URL, "http://") + "/:_authToken=secret\n",
	})
	got, err := a.Search(context.Background(), p, "@corp/ui", 10)
	if err != nil || len(got) != 2 || got[0].Name != "@corp/ui" || got[1].Name != "@corp/ui-kit" {
		t.Errorf("results = %+v, %v", got, err)
	}
	if saw := public.saw(); len(saw) != 0 {
		t.Errorf("the public registry saw %v", saw)
	}
	private.mu.Lock()
	defer private.mu.Unlock()
	for i, auth := range private.auth {
		if auth != "Bearer secret" {
			t.Errorf("%s sent %q", private.requests[i], auth)
		}
	}
}

func TestSearchSendsAScopedQueryOnlyToItsRegistry(t *testing.T) {
	public := newPMRegistry(t, nil, `{"objects":[]}`)
	private := newPMRegistry(t, map[string]string{"@corp/ui": `{"name":"@corp/ui","dist-tags":{"latest":"2.0.0"},"versions":{"2.0.0":{"description":"Corp UI"}}}`}, "")
	a, p := toolProject(t, "npm", map[string]string{
		"package.json": `{"name":"p"}`,
		".npmrc":       "registry=" + public.URL + "/\n@corp:registry=" + private.URL + "/\n//" + strings.TrimPrefix(private.URL, "http://") + "/:_authToken=secret\n",
	})
	// The private registry has no search, so the query is looked up as a
	// name, with its credential, and never reaches the default registry.
	got, err := a.Search(context.Background(), p, "@corp/ui", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "@corp/ui" || got[0].Latest != "2.0.0" || got[0].Description != "Corp UI" || got[0].Source != private.URL+"/" {
		t.Errorf("results = %+v", got)
	}
	got, err = a.Search(context.Background(), p, "@corp/missing", 10)
	if err != nil || len(got) != 0 {
		t.Errorf("missing package: %v, %v", got, err)
	}
	got, err = a.Search(context.Background(), p, "@corp", 10)
	if err != nil || len(got) != 0 {
		t.Errorf("bare scope: %v, %v", got, err)
	}
	if saw := public.saw(); len(saw) != 0 {
		t.Errorf("the public registry saw %v", saw)
	}
	private.mu.Lock()
	defer private.mu.Unlock()
	for i, auth := range private.auth {
		if auth != "Bearer secret" {
			t.Errorf("%s sent %q", private.requests[i], auth)
		}
	}
}

const leftPadFull = `{
  "name": "left-pad",
  "description": "String left pad",
  "dist-tags": {"latest": "1.3.0", "next": "2.0.0-beta.1"},
  "license": "WTFPL",
  "homepage": "https://github.com/stevemao/left-pad#readme",
  "repository": {"type": "git", "url": "git+https://github.com/stevemao/left-pad.git"},
  "author": {"name": "azer"},
  "maintainers": [{"name": "stevemao"}],
  "time": {"created": "2014-03-01T00:00:00.000Z", "1.0.0": "2015-01-01T00:00:00.000Z", "1.1.0": "2016-01-01T00:00:00.000Z", "1.3.0": "2018-04-09T00:00:00.000Z", "2.0.0-beta.1": "2030-01-01T00:00:00.000Z"},
  "versions": {
    "1.0.0": {"deprecated": "use 1.3.0"},
    "1.1.0": {"dependencies": {"a": "^1.0.0", "opt": "^2.0.0"}, "optionalDependencies": {"opt": "^2.0.0"}, "peerDependencies": {"react": ">=17", "vue": "^3"}, "peerDependenciesMeta": {"vue": {"optional": true}}},
    "1.3.0": {},
    "2.0.0-beta.1": {}
  }
}`

func TestPackageListsVersionsNewestFirst(t *testing.T) {
	reg := newPMRegistry(t, map[string]string{"left-pad": leftPadFull}, "")
	a, p := toolProject(t, "npm", map[string]string{"package.json": `{"name":"p"}`, ".npmrc": "registry=" + reg.URL + "/\n"})
	info, err := a.Package(context.Background(), p, "left-pad")
	if err != nil {
		t.Fatal(err)
	}
	var versions []string
	for _, v := range info.Versions {
		versions = append(versions, v.Version)
	}
	if strings.Join(versions, " ") != "2.0.0-beta.1 1.3.0 1.1.0 1.0.0" || info.Recommended != "1.3.0" {
		t.Errorf("versions = %v, recommended %q", versions, info.Recommended)
	}
	if !info.Versions[0].Prerelease || info.Versions[3].Deprecated != "use 1.3.0" || !info.Versions[1].Published.Equal(time.Date(2018, 4, 9, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("version details = %+v", info.Versions)
	}
	if info.Description != "String left pad" || info.License != "WTFPL" || info.Repository != "https://github.com/stevemao/left-pad" ||
		info.Homepage != "" || strings.Join(info.Authors, ",") != "azer" || info.Source != reg.URL+"/" || info.Deprecated != "" {
		t.Errorf("info = %+v", info)
	}
	if _, err := a.Package(context.Background(), p, "missing"); !errors.Is(err, ecosystem.ErrPackageNotFound) || !strings.Contains(err.Error(), "has no package missing") {
		t.Errorf("missing: %v", err)
	}
}

func TestPackageHidesVersionsTheReleaseGateHolds(t *testing.T) {
	reg := newPMRegistry(t, map[string]string{"left-pad": leftPadFull}, "")
	a, p := toolProject(t, "pnpm", map[string]string{"package.json": `{"name":"p"}`, ".npmrc": "registry=" + reg.URL + "/\n", "pnpm-workspace.yaml": "minimumReleaseAge: 1440\n"})
	info, err := a.Package(context.Background(), p, "left-pad")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range info.Versions {
		if v.Version == "2.0.0-beta.1" {
			t.Error("a version published in 2030 passed a one-day gate")
		}
	}
}

func TestPackageDeprecatedWhenEveryVersionIs(t *testing.T) {
	reg := newPMRegistry(t, map[string]string{
		"old":  `{"name":"old","dist-tags":{"latest":"1.0.0"},"versions":{"0.9.0":{"deprecated":"gone"},"1.0.0":{"deprecated":"moved to new"}}}`,
		"gone": `{"name":"gone","time":{"unpublished":{"time":"2020-01-01T00:00:00.000Z"}}}`,
	}, "")
	a, p := toolProject(t, "npm", map[string]string{"package.json": `{"name":"p"}`, ".npmrc": "registry=" + reg.URL + "/\n"})
	if info, err := a.Package(context.Background(), p, "old"); err != nil || info.Deprecated != "moved to new" {
		t.Errorf("old: %+v %v", info, err)
	}
	if info, err := a.Package(context.Background(), p, "gone"); err != nil || info.Deprecated == "" || len(info.Versions) != 0 {
		t.Errorf("gone: %+v %v", info, err)
	}
}

func TestDependenciesFromTheVersionManifest(t *testing.T) {
	reg := newPMRegistry(t, map[string]string{"left-pad": leftPadFull}, "")
	a, p := toolProject(t, "npm", map[string]string{"package.json": `{"name":"p"}`, ".npmrc": "registry=" + reg.URL + "/\n"})
	deps, err := a.Dependencies(context.Background(), p, "left-pad", "1.1.0")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range deps {
		got = append(got, d.Kind+" "+d.Name+" "+d.Spec+" "+d.Condition)
	}
	want := []string{"dependencies a ^1.0.0 ", "optionalDependencies opt ^2.0.0 ", "peerDependencies react >=17 ", "peerDependencies vue ^3 optional"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("got %q\nwant %q", got, want)
	}
	if _, err := a.Dependencies(context.Background(), p, "left-pad", "9.9.9"); err == nil || !strings.Contains(err.Error(), "no version 9.9.9") {
		t.Errorf("unknown version: %v", err)
	}
}

func TestRegistriesNamePublicFirstWithOrigins(t *testing.T) {
	a, p := toolProject(t, "npm", map[string]string{
		"package.json": `{"name":"p"}`,
		".npmrc":       "registry=https://npm.corp.example/\n@corp:registry=https://npm.corp.example/corp/\n@pub:registry=https://registry.npmjs.org/\n//npm.corp.example/corp/:_authToken=x\n",
	})
	got := a.Registries(p)
	if len(got) != 3 {
		t.Fatalf("registries = %+v", got)
	}
	if got[0].Name != "@pub" || !got[0].Public || got[0].Scope != "@pub/*" {
		t.Errorf("first = %+v", got[0])
	}
	if got[1].URL != "https://npm.corp.example/" || got[1].Scope != "all" || got[1].Public || got[1].Authenticated || !strings.HasSuffix(got[1].ConfiguredIn, ".npmrc") {
		t.Errorf("default = %+v", got[1])
	}
	if got[2].Name != "@corp" || !got[2].Authenticated {
		t.Errorf("scope = %+v", got[2])
	}
	a, p = toolProject(t, "npm", map[string]string{"package.json": `{"name":"p"}`})
	if got := a.Registries(p); len(got) != 1 || got[0].URL != DefaultRegistry || !got[0].Public || got[0].ConfiguredIn != "" {
		t.Errorf("default only = %+v", got)
	}
}

func TestAddPlacesDefaultFirst(t *testing.T) {
	a := New(Options{Home: t.TempDir(), Env: func(string) string { return "" }})
	got := ecosystem.PlaceKinds(a.AddPlaces(ecosystem.Project{}))
	if strings.Join(got, ",") != "dependencies,devDependencies,peerDependencies,optionalDependencies" {
		t.Errorf("AddPlaces = %v", got)
	}
}

func TestRepositoryURL(t *testing.T) {
	for raw, want := range map[string]string{
		`"github:o/r"`: "https://github.com/o/r",
		`"o/r"`:        "https://github.com/o/r",
		`{"type":"git","url":"git+ssh://git@github.com/o/r.git"}`: "https://github.com/o/r",
		`{"url":"git@gitlab.com:g/p.git"}`:                        "https://gitlab.com/g/p",
		`{"url":"git://github.com/o/r.git"}`:                      "https://github.com/o/r",
		`{"url":"https://user:tok@git.corp/x/y.git#main"}`:        "https://git.corp/x/y",
		`"file:../x"`: "",
		`{}`:          "",
	} {
		if got := repositoryURL([]byte(raw)); got != want {
			t.Errorf("%s: %q, want %q", raw, got, want)
		}
	}
}
