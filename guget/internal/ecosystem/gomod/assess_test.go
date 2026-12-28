package gomod

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/mod/modfile"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

// fakeModule is one module path a fake proxy serves.
type fakeModule struct {
	list   []string
	latest string            // @latest version; "" means 404
	mods   map[string]string // version -> go.mod
	times  map[string]string // version -> .info Time
	origin string            // .info Origin.URL of every version with a time
}

type fakeProxy struct {
	t       *testing.T
	modules map[string]fakeModule // escaped path -> module
	mu      sync.Mutex
	hits    map[string]int
	auth    []string
	status  int // when non-zero, every request fails with it
}

func (p *fakeProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if ua := r.Header.Get("User-Agent"); ua != ecosystem.UserAgent {
		p.t.Errorf("User-Agent = %q", ua)
	}
	p.mu.Lock()
	p.hits[r.URL.Path]++
	if user, _, ok := r.BasicAuth(); ok {
		p.auth = append(p.auth, user)
	}
	p.mu.Unlock()
	if p.status != 0 {
		w.WriteHeader(p.status)
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/")
	switch {
	case strings.HasSuffix(path, "/@v/list"):
		if m, ok := p.modules[strings.TrimSuffix(path, "/@v/list")]; ok {
			w.Write([]byte(strings.Join(m.list, "\n") + "\n"))
			return
		}
	case strings.HasSuffix(path, "/@latest"):
		if m, ok := p.modules[strings.TrimSuffix(path, "/@latest")]; ok && m.latest != "" {
			json.NewEncoder(w).Encode(map[string]string{"Version": m.latest, "Time": "2024-01-01T00:00:00Z"})
			return
		}
	case strings.HasSuffix(path, ".info"):
		mod, version, _ := strings.Cut(strings.TrimSuffix(path, ".info"), "/@v/")
		if m, ok := p.modules[mod]; ok {
			if when, ok := m.times[version]; ok {
				doc := map[string]any{"Version": version, "Time": when}
				if m.origin != "" {
					doc["Origin"] = map[string]string{"VCS": "git", "URL": m.origin}
				}
				json.NewEncoder(w).Encode(doc)
				return
			}
		}
	case strings.HasSuffix(path, ".mod"):
		mod, version, _ := strings.Cut(strings.TrimSuffix(path, ".mod"), "/@v/")
		if m, ok := p.modules[mod]; ok {
			if text, ok := m.mods[version]; ok {
				w.Write([]byte(text))
				return
			}
		}
	}
	http.Error(w, "not found: "+path, http.StatusNotFound)
}

func (p *fakeProxy) hit(path string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.hits[path]
}

// requests counts every request the proxy has served.
func (p *fakeProxy) requests() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, c := range p.hits {
		n += c
	}
	return n
}

func newFakeProxy(t *testing.T, modules map[string]fakeModule) (*fakeProxy, *httptest.Server) {
	p := &fakeProxy{t: t, modules: modules, hits: map[string]int{}}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	return p, srv
}

// fakeOSV answers every query with no vulnerabilities unless vulns names
// one for the queried name@version.
func fakeOSV(t *testing.T, vulns map[string]string, records map[string]string, seen *[]string) *httptest.Server {
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/querybatch":
			var body struct {
				Queries []struct {
					Package struct{ Name, Ecosystem string } `json:"package"`
					Version string                           `json:"version"`
				} `json:"queries"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			var results []string
			for _, q := range body.Queries {
				key := q.Package.Ecosystem + ":" + q.Package.Name + "@" + q.Version
				mu.Lock()
				*seen = append(*seen, key)
				mu.Unlock()
				if id, ok := vulns[key]; ok {
					results = append(results, `{"vulns":[{"id":"`+id+`"}]}`)
				} else {
					results = append(results, `{}`)
				}
			}
			w.Write([]byte(`{"results":[` + strings.Join(results, ",") + `]}`))
		case strings.HasPrefix(r.URL.Path, "/v1/vulns/"):
			if rec, ok := records[strings.TrimPrefix(r.URL.Path, "/v1/vulns/")]; ok {
				w.Write([]byte(rec))
				return
			}
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func modWith(path, extra string) string { return "module " + path + "\n\ngo 1.21\n" + extra }

var proxyModules = map[string]fakeModule{
	// Plain module with a newer minor, a prerelease, a retracted latest,
	// an excluded version, and a /v2 and /v3 successor.
	"github.com/acme/lib": {
		list: []string{"v1.0.0", "v1.1.0", "v1.2.0", "v1.3.0-rc.1", "v1.4.0", "v1.5.0", "v0.9.0"},
		mods: map[string]string{"v1.5.0": modWith("github.com/acme/lib", `
retract (
	v1.5.0 // Published accidentally.
	[v1.0.0, v1.0.5] // Data race in Close.
)
`)},
	},
	"github.com/acme/lib/v2": {latest: "v2.3.1"},
	"github.com/acme/lib/v3": {latest: "v3.0.0"},
	// Deprecated module.
	"github.com/old/thing": {
		list: []string{"v0.1.0", "v0.2.0"},
		mods: map[string]string{"v0.2.0": "// Deprecated: use github.com/new/thing instead.\nmodule github.com/old/thing\n"},
	},
	// No tags: only @latest, a pseudo-version.
	"github.com/untagged/tool": {latest: "v0.0.0-20240301000000-bbbbbbbbbbbb"},
	// Prerelease current.
	"github.com/pre/mod": {
		list: []string{"v1.0.0-beta.1", "v1.0.0-beta.2", "v0.9.0"},
		mods: map[string]string{"v0.9.0": modWith("github.com/pre/mod", "")},
	},
	// +incompatible history plus a compatible line.
	"github.com/docker/thing": {
		list: []string{"v1.13.1", "v17.3.0+incompatible", "v20.10.0+incompatible"},
		mods: map[string]string{"v1.13.1": modWith("github.com/docker/thing", "")},
	},
	"github.com/docker/thing/v21": {latest: "v21.0.1"},
	// gopkg.in successor.
	"gopkg.in/yaml.v2": {
		list: []string{"v2.4.0"},
		mods: map[string]string{"v2.4.0": "module gopkg.in/yaml.v2\n"},
	},
	"gopkg.in/yaml.v3": {latest: "v3.0.1"},
	// Upper-case path, escaped by the proxy protocol.
	"github.com/!burnt!sushi/toml": {
		list: []string{"v1.3.2", "v1.4.0"},
		mods: map[string]string{"v1.4.0": "module github.com/BurntSushi/toml\n"},
	},
}

const assessMod = `module example.com/app

go 1.22

require (
	github.com/acme/lib v1.0.2
	github.com/old/thing v0.1.0
	github.com/untagged/tool v0.0.0-20230101000000-aaaaaaaaaaaa
	github.com/pre/mod v1.0.0-beta.1
	github.com/docker/thing v17.3.0+incompatible
	gopkg.in/yaml.v2 v2.4.0
	github.com/BurntSushi/toml v1.3.2 // indirect
	github.com/gone/away v1.0.0
	corp.example/secret v1.0.0
	example.com/local v1.0.0
)

exclude github.com/acme/lib v1.4.0

replace example.com/local => ../local
`

func TestAssess(t *testing.T) {
	proxy, srv := newFakeProxy(t, proxyModules)
	var seen []string
	osvSrv := fakeOSV(t, map[string]string{"Go:github.com/acme/lib@1.0.2": "GO-2024-0001"}, map[string]string{
		"GO-2024-0001": `{"id":"GO-2024-0001","summary":"Panic on close","aliases":["CVE-2024-1"],
			"affected":[{"package":{"ecosystem":"Go","name":"github.com/acme/lib"},
			"ranges":[{"type":"SEMVER","events":[{"introduced":"0"},{"fixed":"1.0.3"},{"introduced":"1.1.0"},{"fixed":"1.1.2"}]}]}]}`,
	}, &seen)
	dir := writeTree(t, map[string]string{"app/go.mod": assessMod, "other/go.mod": "module example.com/other\n\nrequire github.com/acme/lib v1.2.0\n"})
	a := New(Options{
		HTTP: mirror(srv),
		Env:  envOf(map[string]string{"GOPRIVATE": "corp.example"}),
		OSV:  osv.New(osv.Options{HTTP: osvSrv.Client(), API: osvSrv.URL}),
	})
	projects, warnings := a.Load(dir, []string{filepath.Join(dir, "app", "go.mod"), filepath.Join(dir, "other", "go.mod")})
	if len(warnings) != 0 {
		t.Fatal(warnings)
	}
	ctx := ecosystem.WithFollowups(context.Background())
	results := ecosystem.AssessAll(ctx, a, projects)
	if len(results) != 2 || len(results[0]) != len(projects[0].Dependencies) {
		t.Fatalf("result shape %d", len(results))
	}
	// Successors come from Followups, as in the TUI.
	a.Followups(ctx, projects, results, func(i, j int, d ecosystem.Detail) { results[i][j].Successor = d.Successor })
	got := map[string]ecosystem.Assessment{}
	current := map[string]string{}
	for j, dep := range projects[0].Dependencies {
		got[dep.Name] = results[0][j]
		current[dep.Name] = dep.Resolved
		if results[0][j].Advisories == nil {
			t.Errorf("%s: nil Advisories", dep.Name)
		}
	}
	type view struct{ Wanted, Latest, Deprecated, Successor, Err string }
	want := map[string]view{
		// v1.5.0 is retracted and v1.4.0 excluded; v1.0.2 is retracted.
		"github.com/acme/lib":        {"v1.2.0", "v1.2.0", "retracted: Data race in Close.", "github.com/acme/lib/v3 v3.0.0", ""},
		"github.com/old/thing":       {"v0.2.0", "v0.2.0", "use github.com/new/thing instead.", "", ""},
		"github.com/untagged/tool":   {"v0.0.0-20240301000000-bbbbbbbbbbbb", "v0.0.0-20240301000000-bbbbbbbbbbbb", "", "", ""},
		"github.com/pre/mod":         {"v1.0.0-beta.2", "v1.0.0-beta.2", "", "", ""},
		"github.com/docker/thing":    {"v17.3.0+incompatible", "v20.10.0+incompatible", "", "github.com/docker/thing/v21 v21.0.1", ""},
		"gopkg.in/yaml.v2":           {"v2.4.0", "v2.4.0", "", "gopkg.in/yaml.v3 v3.0.1", ""},
		"github.com/BurntSushi/toml": {"v1.4.0", "v1.4.0", "", "", ""},
		"github.com/gone/away":       {Err: "not found on proxy.golang.org; GOPROXY then falls back to direct, which guget does not fetch"},
		"corp.example/secret":        {Err: "not checked: private module (GOPRIVATE); guget does not fetch it"},
		"example.com/local":          {},
	}
	for name, w := range want {
		g := got[name]
		if v := (view{wantedFor(current[name], g), latestFor(current[name], g), g.Deprecated, g.Successor, g.Err}); v != w {
			t.Errorf("%s:\n got %+v\nwant %+v", name, v, w)
		}
	}

	for name, w := range map[string]string{
		"github.com/acme/lib":  "",
		"corp.example/secret":  "not checked: private module (GOPRIVATE)",
		"example.com/local":    "not checked: replaced by ../local",
		"github.com/gone/away": "",
	} {
		if g := got[name].AdvisoryErr; g != w {
			t.Errorf("%s AdvisoryErr = %q, want %q", name, g, w)
		}
	}

	// The other project does not exclude v1.4.0.
	if other := results[1][0]; wantedFor(projects[1].Dependencies[0].Resolved, other) != "v1.4.0" || other.Deprecated != "" {
		t.Errorf("other project: %+v", other)
	}

	// Versions lists every tagged version, newest first. Retracted ones
	// are Unlisted, and so are the ones the project's go.mod excludes.
	// Only the go.mod Assess read (the latest version's) is judged against
	// the project's go 1.22.
	if g := versionSummary(got["github.com/acme/lib"].Versions); g != "v1.5.0(unlisted,compatible) v1.4.0(unlisted) v1.3.0-rc.1(pre) v1.2.0 v1.1.0 v1.0.0(unlisted) v0.9.0" {
		t.Errorf("acme/lib Versions = %s", g)
	}
	if g := versionSummary(results[1][0].Versions); g != "v1.5.0(unlisted) v1.4.0 v1.3.0-rc.1(pre) v1.2.0 v1.1.0 v1.0.0(unlisted) v0.9.0" {
		t.Errorf("other project's acme/lib Versions = %s", g)
	}
	if g := versionSummary(got["github.com/untagged/tool"].Versions); g != "v0.0.0-20240301000000-bbbbbbbbbbbb(pre)" {
		t.Errorf("untagged/tool Versions = %s", g)
	}
	if g := versionSummary(got["github.com/docker/thing"].Versions); g != "v20.10.0+incompatible v17.3.0+incompatible v1.13.1(compatible)" {
		t.Errorf("docker/thing Versions = %s", g)
	}
	if n := proxy.hit("/github.com/acme/lib/@v/list"); n != 1 {
		t.Errorf("acme/lib list fetched %d times", n)
	}

	advs := got["github.com/acme/lib"].Advisories
	if len(advs) != 1 || advs[0].Title != "Panic on close" || advs[0].Fixed != "v1.0.3" {
		t.Errorf("advisories = %+v", advs)
	}
	if len(results[1][0].Advisories) != 0 {
		t.Errorf("v1.2.0 advisories = %+v", results[1][0].Advisories)
	}
	for _, q := range seen {
		if strings.Contains(q, "corp.example") || strings.Contains(q, "example.com/local") {
			t.Errorf("OSV was asked about %s", q)
		}
		if strings.Contains(q, "@v") {
			t.Errorf("OSV version kept its v: %s", q)
		}
	}

	// A second Assess is served from the cache.
	before := proxy.hit("/github.com/acme/lib/@v/list")
	ecosystem.AssessAll(context.Background(), a, projects)
	if proxy.hit("/github.com/acme/lib/@v/list") != before {
		t.Error("second Assess refetched")
	}
}

// versionSummary writes versions as "v1.2.0(unlisted,pre,compatible)".
func versionSummary(versions []ecosystem.PublishedVersion) string {
	var parts []string
	for _, v := range versions {
		var flags []string
		if v.Unlisted {
			flags = append(flags, "unlisted")
		}
		if v.Prerelease {
			flags = append(flags, "pre")
		}
		if v.Compat != ecosystem.CompatUnknown {
			flags = append(flags, v.Compat.String())
		}
		if len(flags) > 0 {
			parts = append(parts, v.Version+"("+strings.Join(flags, ",")+")")
		} else {
			parts = append(parts, v.Version)
		}
	}
	return strings.Join(parts, " ")
}

func TestChoose(t *testing.T) {
	info := &moduleInfo{
		versions: []string{"v0.9.0", "v1.0.0", "v1.1.0", "v1.2.0-rc.1", "v1.2.0", "v1.3.0", "v2.0.0+incompatible"},
		retracts: nil,
	}
	tests := []struct {
		current, wanted, latest string
		excluded                []string
	}{
		{"v1.0.0", "v1.3.0", "v1.3.0", nil},
		{"v1.0.0", "v1.2.0", "v1.2.0", []string{"v1.3.0"}},
		{"v0.9.0", "v0.9.0", "v1.3.0", nil},
		{"v1.2.0-rc.0", "v1.3.0", "v1.3.0", nil},
		{"v1.4.0", "v1.4.0", "v1.4.0", nil},
		{"v2.0.0+incompatible", "v2.0.0+incompatible", "v2.0.0+incompatible", nil},
		{"v1.1.1-0.20240101000000-abcdefabcdef", "v1.3.0", "v1.3.0", nil},
		{"garbage", "", "v1.3.0", nil},
	}
	for _, tt := range tests {
		excluded := map[string]bool{}
		for _, v := range tt.excluded {
			excluded[v] = true
		}
		w, l := choose(tt.current, info, excluded, false)
		if w != tt.wanted || l != tt.latest {
			t.Errorf("choose(%s) = %s, %s; want %s, %s", tt.current, w, l, tt.wanted, tt.latest)
		}
	}
}

func TestChoosePrereleases(t *testing.T) {
	tests := []struct {
		name, current    string
		versions         []string
		wanted, latest   string
		retracted, exclu string
	}{
		{"stable beats newer prerelease", "v1.1.0-rc.1",
			[]string{"v1.1.0-rc.1", "v1.1.0", "v1.2.0-rc.1"}, "v1.1.0", "v1.1.0", "", ""},
		{"newest prerelease when no newer stable", "v1.1.0-rc.1",
			[]string{"v1.0.0", "v1.1.0-rc.1", "v1.1.0-rc.2", "v1.2.0-beta.1"}, "v1.2.0-beta.1", "v1.2.0-beta.1", "", ""},
		{"retracted stable does not count", "v1.1.0-rc.1",
			[]string{"v1.1.0-rc.1", "v1.1.0", "v1.2.0-rc.1"}, "v1.2.0-rc.1", "v1.2.0-rc.1", "v1.1.0", ""},
		{"excluded stable does not count", "v1.1.0-rc.1",
			[]string{"v1.1.0-rc.1", "v1.1.0", "v1.2.0-rc.1"}, "v1.2.0-rc.1", "v1.2.0-rc.1", "", "v1.1.0"},
		{"pseudo-version takes a newer stable", "v1.2.4-0.20240101000000-abcdefabcdef",
			[]string{"v1.2.3", "v1.2.4", "v1.3.0-rc.1"}, "v1.2.4", "v1.2.4", "", ""},
		{"pseudo-version takes a prerelease of its base", "v1.2.4-0.20240101000000-abcdefabcdef",
			[]string{"v1.2.3", "v1.2.4-rc.1"}, "v1.2.4-rc.1", "v1.2.4-rc.1", "", ""},
		{"pseudo-version without anything newer stays", "v1.2.4-0.20240101000000-abcdefabcdef",
			[]string{"v1.2.3"}, "v1.2.4-0.20240101000000-abcdefabcdef", "v1.2.4-0.20240101000000-abcdefabcdef", "", ""},
		{"stable current never gets a prerelease", "v1.1.0",
			[]string{"v1.1.0", "v1.2.0-rc.1"}, "v1.1.0", "v1.1.0", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			info := &moduleInfo{versions: tt.versions}
			if tt.retracted != "" {
				info.retracts = []*modfile.Retract{{VersionInterval: modfile.VersionInterval{Low: tt.retracted, High: tt.retracted}}}
			}
			w, l := choose(tt.current, info, map[string]bool{tt.exclu: tt.exclu != ""}, false)
			if w != tt.wanted || l != tt.latest {
				t.Errorf("choose(%s) = %s, %s; want %s, %s", tt.current, w, l, tt.wanted, tt.latest)
			}
		})
	}
}

func TestAssessErrors(t *testing.T) {
	mod := "module m\n\nrequire (\n\tgithub.com/acme/lib v1.0.0\n\tgithub.com/x/y v1.0.0\n)\n"
	t.Run("proxy failure", func(t *testing.T) {
		proxy, srv := newFakeProxy(t, nil)
		proxy.status = http.StatusBadGateway
		osvSrv := fakeOSV(t, nil, nil, new([]string))
		a := New(Options{HTTP: srv.Client(), Proxy: srv.URL, Env: envOf(nil), OSV: osv.New(osv.Options{HTTP: osvSrv.Client(), API: osvSrv.URL})})
		dir := writeTree(t, map[string]string{"go.mod": mod})
		projects, _ := a.Load(dir, []string{filepath.Join(dir, "go.mod")})
		res := ecosystem.AssessAll(context.Background(), a, projects)
		host := strings.TrimPrefix(srv.URL, "http://")
		if res[0][0].Err != host+": 502 Bad Gateway" {
			t.Errorf("Err = %q", res[0][0].Err)
		}
		// Failures are not cached.
		proxy.status = 0
		proxy.modules = map[string]fakeModule{"github.com/acme/lib": {list: []string{"v1.0.0"}}}
		res = ecosystem.AssessAll(context.Background(), a, projects)
		if res[0][0].Err != "" || wantedFor(projects[0].Dependencies[0].Resolved, res[0][0]) != "v1.0.0" {
			t.Errorf("after recovery: %+v", res[0][0])
		}
	})
	t.Run("no proxy", func(t *testing.T) {
		a := New(Options{Env: envOf(map[string]string{"GOPROXY": "direct"}), HTTP: failingDoer{t}})
		dir := writeTree(t, map[string]string{"go.mod": mod})
		projects, _ := a.Load(dir, []string{filepath.Join(dir, "go.mod")})
		res := ecosystem.AssessAll(context.Background(), a, projects)
		for _, r := range res[0] {
			if !strings.Contains(r.Err, "guget asks module proxies only") {
				t.Errorf("Err = %q", r.Err)
			}
		}
	})
	t.Run("osv failure", func(t *testing.T) {
		_, srv := newFakeProxy(t, map[string]fakeModule{"github.com/acme/lib": {list: []string{"v1.0.0"}}, "github.com/x/y": {list: []string{"v1.0.0"}}})
		osvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
		defer osvSrv.Close()
		a := New(Options{HTTP: mirror(srv), Env: envOf(nil), OSV: osv.New(osv.Options{HTTP: osvSrv.Client(), API: osvSrv.URL})})
		dir := writeTree(t, map[string]string{"go.mod": mod})
		projects, _ := a.Load(dir, []string{filepath.Join(dir, "go.mod")})
		res := ecosystem.AssessAll(context.Background(), a, projects)
		// The versions still stand.
		if r := res[0][0]; !strings.Contains(r.AdvisoryErr, "503") || strings.HasPrefix(r.AdvisoryErr, "advisories: ") || r.Err != "" || wantedFor(projects[0].Dependencies[0].Resolved, r) != "v1.0.0" {
			t.Errorf("got %+v", r)
		}
	})
	t.Run("cancelled", func(t *testing.T) {
		_, srv := newFakeProxy(t, nil)
		a := New(Options{HTTP: srv.Client(), Proxy: srv.URL, Env: envOf(nil), OSV: osv.New(osv.Options{HTTP: failingDoer{t}})})
		dir := writeTree(t, map[string]string{"go.mod": mod})
		projects, _ := a.Load(dir, []string{filepath.Join(dir, "go.mod")})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		res := ecosystem.AssessAll(ctx, a, projects)
		for _, r := range res[0] {
			if r.Err == "" {
				t.Errorf("cancelled Assess gave no error: %+v", r)
			}
		}
	})
}

type failingDoer struct{ t *testing.T }

func (f failingDoer) Do(r *http.Request) (*http.Response, error) {
	if r.Context().Err() != nil {
		return nil, r.Context().Err()
	}
	f.t.Errorf("unexpected request %s", r.URL)
	return nil, context.Canceled
}

func newFakeTLSProxy(t *testing.T, modules map[string]fakeModule) (*fakeProxy, *httptest.Server) {
	p := &fakeProxy{t: t, modules: modules, hits: map[string]int{}}
	srv := httptest.NewTLSServer(p)
	t.Cleanup(srv.Close)
	return p, srv
}

// TestNetrcCredentials follows the go command: .netrc credentials (GOAUTH's
// default) go to https proxies only, need a password, and match the
// request's host and port.
func TestNetrcCredentials(t *testing.T) {
	modules := map[string]fakeModule{"github.com/acme/lib": {list: []string{"v1.0.0"}}}
	tlsProxy, tlsSrv := newFakeTLSProxy(t, modules)
	plainProxy, plainSrv := newFakeProxy(t, modules)
	tlsHost := strings.TrimPrefix(tlsSrv.URL, "https://")
	plainHost := strings.TrimPrefix(plainSrv.URL, "http://")
	hostname, _, _ := strings.Cut(tlsHost, ":")
	osvSrv := fakeOSV(t, nil, nil, new([]string))
	for _, tt := range []struct {
		name, netrc, goauth string
		plain               bool
		want                string
	}{
		{name: "host and port", netrc: "machine other.example login nope password x\nmachine " + tlsHost + "\n  login alice\n  password s3cret\n", want: "alice"},
		{name: "GOAUTH=netrc", netrc: "machine " + tlsHost + " login alice password s3cret\n", goauth: "netrc", want: "alice"},
		{name: "no password", netrc: "machine " + tlsHost + " login alice\n"},
		{name: "host without port", netrc: "machine " + hostname + " login alice password s3cret\n"},
		{name: "GOAUTH=off", netrc: "machine " + tlsHost + " login alice password s3cret\n", goauth: "off"},
		{name: "plain http", netrc: "machine " + plainHost + " login alice password s3cret\n", plain: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			proxy, srv := tlsProxy, tlsSrv
			if tt.plain {
				proxy, srv = plainProxy, plainSrv
			}
			proxy.mu.Lock()
			proxy.auth = nil
			proxy.mu.Unlock()
			home := writeTree(t, map[string]string{"netrc": tt.netrc})
			a := New(Options{HTTP: srv.Client(), Proxy: srv.URL,
				Env: envOf(map[string]string{"NETRC": filepath.Join(home, "netrc"), "GOAUTH": tt.goauth}),
				OSV: osv.New(osv.Options{HTTP: osvSrv.Client(), API: osvSrv.URL})})
			dir := writeTree(t, map[string]string{"go.mod": "module m\n\nrequire github.com/acme/lib v1.0.0\n"})
			projects, _ := a.Load(dir, []string{filepath.Join(dir, "go.mod")})
			if r := ecosystem.AssessAll(context.Background(), a, projects)[0][0]; r.Err != "" {
				t.Fatalf("Assess: %s", r.Err)
			}
			proxy.mu.Lock()
			auth := proxy.auth
			proxy.mu.Unlock()
			if tt.want == "" && len(auth) > 0 || tt.want != "" && (len(auth) == 0 || auth[0] != tt.want) {
				t.Errorf("auth users = %v, want %q", auth, tt.want)
			}
			if got := a.Registries(ecosystem.Project{})[0].Authenticated; got != (tt.want != "") {
				t.Errorf("Registries Authenticated = %v", got)
			}
		})
	}
}

// TestNetrcPath follows cmd/go/internal/auth.netrcPath: NETRC wins; Windows
// uses USERPROFILE, preferring _netrc and falling back to .netrc; elsewhere
// HOME/.netrc.
func TestNetrcPath(t *testing.T) {
	home := t.TempDir()
	env := func(vars map[string]string) func(string) string {
		return func(k string) string { return vars[k] }
	}
	cases := []struct {
		name, goos string
		vars       map[string]string
		legacy     bool // _netrc exists
		want       string
	}{
		{"NETRC wins", "windows", map[string]string{"NETRC": "/n", "USERPROFILE": home}, true, "/n"},
		{"unix HOME", "linux", map[string]string{"HOME": home, "USERPROFILE": "/ignored"}, false, filepath.Join(home, ".netrc")},
		{"windows ignores HOME", "windows", map[string]string{"HOME": "/ignored", "USERPROFILE": home}, false, filepath.Join(home, ".netrc")},
		{"windows prefers _netrc", "windows", map[string]string{"USERPROFILE": home}, true, filepath.Join(home, "_netrc")},
		{"no home", "linux", nil, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			legacy := filepath.Join(home, "_netrc")
			_ = os.Remove(legacy)
			if tc.legacy {
				if err := os.WriteFile(legacy, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if got := netrcPathFor(env(tc.vars), tc.goos); got != tc.want {
				t.Errorf("netrcPathFor = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestParseNetrc is cmd/go/internal/auth's TestParseNetrc: an entry needs a
// machine, login, and password; macdef and default end what counts.
func TestParseNetrc(t *testing.T) {
	const data = `
machine incomplete
password none

machine api.github.com
  login user
  password pwd

machine incomlete.host
  login justlogin

machine test.host
login user2
password pwd2

machine oneline login user3 password pwd3

machine ignore.host macdef ignore
  login nobody
  password nothing

machine hasmacro.too macdef ignore-next-lines login user4 password pwd4
  login nobody
  password nothing

default
login anonymous
password gopher@golang.org

machine after.default
login oops
password too-late-in-file
`
	want := []netrcLine{
		{"api.github.com", "user", "pwd"},
		{"test.host", "user2", "pwd2"},
		{"oneline", "user3", "pwd3"},
		{"hasmacro.too", "user4", "pwd4"},
	}
	if got := parseNetrc(data); !reflect.DeepEqual(got, want) {
		t.Errorf("parseNetrc:\n got %q\nwant %q", got, want)
	}
}

// mirror is an HTTP client that serves the public proxy, proxy.golang.org,
// from srv, so tests exercise the public-registry paths without network.
func mirror(srv *httptest.Server) ecosystem.HTTPDoer {
	target, _ := url.Parse(srv.URL)
	return doerFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "proxy.golang.org" {
			return nil, errors.New("unexpected host " + r.URL.Host)
		}
		r = r.Clone(r.Context())
		r.URL.Scheme, r.URL.Host = target.Scheme, target.Host
		return srv.Client().Do(r)
	})
}

type doerFunc func(*http.Request) (*http.Response, error)

func (f doerFunc) Do(r *http.Request) (*http.Response, error) { return f(r) }

func TestAdvisoriesOnlyForPublicProxy(t *testing.T) {
	modules := map[string]fakeModule{"github.com/acme/lib": {list: []string{"v1.0.0"}}}
	mod := "module m\n\nrequire github.com/acme/lib v1.0.0\n"
	for _, tt := range []struct {
		name   string
		public bool
	}{{"public mirror", true}, {"corporate proxy", false}} {
		t.Run(tt.name, func(t *testing.T) {
			_, srv := newFakeProxy(t, modules)
			var seen []string
			osvSrv := fakeOSV(t, nil, nil, &seen)
			opts := Options{HTTP: srv.Client(), Proxy: srv.URL, Env: envOf(nil), OSV: osv.New(osv.Options{HTTP: osvSrv.Client(), API: osvSrv.URL})}
			if tt.public {
				opts.HTTP, opts.Proxy = mirror(srv), ""
			}
			a := New(opts)
			dir := writeTree(t, map[string]string{"go.mod": mod})
			projects, _ := a.Load(dir, []string{filepath.Join(dir, "go.mod")})
			res := ecosystem.AssessAll(context.Background(), a, projects)
			if r := res[0][0]; r.Err != "" || wantedFor(projects[0].Dependencies[0].Resolved, r) != "v1.0.0" || r.Advisories == nil {
				t.Errorf("got %+v", r)
			}
			if asked := len(seen) > 0; asked != tt.public {
				t.Errorf("OSV queries = %v", seen)
			}
			wantSkip := ""
			if !tt.public {
				wantSkip = "not checked: " + strings.TrimPrefix(srv.URL, "http://") + " is not the public Go proxy"
			}
			if g := res[0][0].AdvisoryErr; g != wantSkip {
				t.Errorf("AdvisoryErr = %q, want %q", g, wantSkip)
			}
		})
	}
}

func TestIsPublicProxy(t *testing.T) {
	for proxy, want := range map[string]bool{
		"https://proxy.golang.org":            true,
		"https://proxy.golang.org/":           true,
		"https://PROXY.golang.org":            true,
		"http://proxy.golang.org":             false,
		"https://proxy.golang.org/corp":       false,
		"https://user:pw@proxy.golang.org":    false,
		"https://proxy.golang.org.evil.test":  false,
		"https://goproxy.io":                  false,
		"https://artifactory.corp/api/go/dev": false,
		"":                                    false,
	} {
		if got := isPublicProxy(proxy); got != want {
			t.Errorf("isPublicProxy(%q) = %v", proxy, got)
		}
	}
}

// TestAdvisoriesGoOutWithTheLookups checks that the OSV query does not wait
// for the proxies when no answer can change which modules it names, and
// does when one can: a corporate proxy first, with the public one after
// it, serves a module one way or the other.
func TestAdvisoriesGoOutWithTheLookups(t *testing.T) {
	modules := map[string]fakeModule{"github.com/acme/lib": {list: []string{"v1.0.0"}}}
	mod := "module m\n\nrequire github.com/acme/lib v1.0.0\n"
	for _, tt := range []struct {
		name            string
		env             map[string]string
		fallback, early bool
	}{
		{"public mirror", nil, false, true},
		{"GOSUMDB sum.golang.org", map[string]string{"GOSUMDB": "sum.golang.org", "GOPROXY": "https://corp.example"}, false, true},
		{"corporate proxy, then the public one", map[string]string{"GOPROXY": "https://corp.example|https://proxy.golang.org"}, true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, srv := newFakeProxy(t, modules)
			asked := make(chan struct{})
			var once sync.Once
			var seen []string
			osvSrv := fakeOSV(t, nil, nil, &seen)
			osvDoer := doerFunc(func(r *http.Request) (*http.Response, error) {
				once.Do(func() { close(asked) })
				return osvSrv.Client().Do(r)
			})
			target, _ := url.Parse(srv.URL)
			var early atomic.Bool
			doer := doerFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "corp.example" && tt.fallback {
					return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody, Request: r}, nil
				}
				if strings.HasSuffix(r.URL.Path, "/@v/list") {
					// Where OSV is asked early, wait for it however slow
					// the machine; elsewhere give it a chance to be.
					limit := 200 * time.Millisecond
					if tt.early {
						limit = 30 * time.Second
					}
					select {
					case <-asked:
						early.Store(true)
					case <-time.After(limit):
					}
				}
				r = r.Clone(r.Context())
				r.URL.Scheme, r.URL.Host = target.Scheme, target.Host
				return srv.Client().Do(r)
			})
			a := New(Options{HTTP: doer, Env: envOf(tt.env), OSV: osv.New(osv.Options{HTTP: osvDoer, API: osvSrv.URL})})
			dir := writeTree(t, map[string]string{"go.mod": mod})
			projects, _ := a.Load(dir, []string{filepath.Join(dir, "go.mod")})
			res := ecosystem.AssessAll(context.Background(), a, projects)
			if r := res[0][0]; r.Err != "" || r.AdvisoryErr != "" || len(seen) == 0 {
				t.Errorf("got %+v, OSV asked %v", r, seen)
			}
			if early.Load() != tt.early {
				t.Errorf("OSV asked before the proxy answered: %v, want %v", early.Load(), tt.early)
			}
		})
	}
}
