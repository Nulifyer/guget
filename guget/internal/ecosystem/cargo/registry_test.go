package cargo

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

func TestIndexPath(t *testing.T) {
	tests := map[string]string{
		"a":          "1/a",
		"cc":         "2/cc",
		"syn":        "3/s/syn",
		"Serde":      "se/rd/serde",
		"serde_json": "se/rd/serde_json",
		"log":        "3/l/log",
	}
	for name, want := range tests {
		if got := indexPath(name); got != want {
			t.Errorf("indexPath(%q) = %q, want %q", name, got, want)
		}
	}
}

// indexLines builds a sparse index file. A version ending in "!" is yanked.
func indexLines(name string, versions ...string) string {
	var b strings.Builder
	for _, v := range versions {
		yanked := strings.HasSuffix(v, "!")
		line, _ := json.Marshal(map[string]any{"name": name, "vers": strings.TrimSuffix(v, "!"), "yanked": yanked, "deps": []any{}, "cksum": "00"})
		b.Write(line)
		b.WriteByte('\n')
	}
	return b.String()
}

type fakeIndex struct {
	t        *testing.T
	mu       sync.Mutex
	files    map[string]string // index path -> body
	hits     map[string]int
	auth     map[string]string // index path -> Authorization seen
	notMod   int
	delay    time.Duration
	inflight int
	peak     int
}

func (f *fakeIndex) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if ua := r.Header.Get("User-Agent"); ua != ecosystem.UserAgent {
		f.t.Errorf("User-Agent = %q", ua)
	}
	path := strings.TrimPrefix(r.URL.Path, "/")
	f.mu.Lock()
	f.hits[path]++
	f.auth[path] = r.Header.Get("Authorization")
	f.inflight++
	f.peak = max(f.peak, f.inflight)
	body, ok := f.files[path]
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.inflight--
		f.mu.Unlock()
	}()
	time.Sleep(f.delay)
	if !ok {
		http.NotFound(w, r)
		return
	}
	etag := `"` + path + `"`
	if r.Header.Get("If-None-Match") == etag {
		f.mu.Lock()
		f.notMod++
		f.mu.Unlock()
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("ETag", etag)
	w.Write([]byte(body))
}

func newFakeIndex(t *testing.T, files map[string]string) (*fakeIndex, *httptest.Server) {
	f := &fakeIndex{t: t, files: map[string]string{}, hits: map[string]int{}, auth: map[string]string{}}
	for name, body := range files {
		f.files[indexPath(name)] = body
	}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

// fakeOSV answers every query for name@version listed in vulnerable with
// one advisory, and nothing otherwise.
func fakeOSV(t *testing.T, vulnerable map[string]string, fail bool) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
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
				if q.Package.Ecosystem != osv.EcosystemCargo {
					t.Errorf("OSV ecosystem = %q", q.Package.Ecosystem)
				}
				if id, ok := vulnerable[q.Package.Name+"@"+q.Version]; ok {
					results = append(results, `{"vulns":[{"id":"`+id+`"}]}`)
				} else {
					results = append(results, `{}`)
				}
			}
			w.Write([]byte(`{"results":[` + strings.Join(results, ",") + `]}`))
		case strings.HasPrefix(r.URL.Path, "/v1/vulns/"):
			id := strings.TrimPrefix(r.URL.Path, "/v1/vulns/")
			w.Write([]byte(`{"id":"` + id + `","summary":"Bad thing","database_specific":{"severity":"HIGH"},
				"affected":[{"package":{"ecosystem":"crates.io","name":"regex"},"ranges":[{"type":"SEMVER","events":[{"introduced":"0"},{"fixed":"1.9.7"}]}]}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func assessWorkspace(t *testing.T, osvFail bool) (*Adapter, *fakeIndex, []ecosystem.Project, [][]ecosystem.Assessment) {
	t.Helper()
	root := workspaceTree(t)
	index, srv := newFakeIndex(t, map[string]string{
		"serde":             indexLines("serde", "1.0.190", "1.0.193", "1.0.200", "1.0.201!", "2.0.0-alpha.1"),
		"tokio":             indexLines("tokio", "1.32.0", "1.35.0", "1.40.0"),
		"anyhow":            indexLines("anyhow", "1.0.75", "1.0.80"),
		"regex":             indexLines("regex", "1.9.6", "1.9.7", "1.10.2"),
		"log":               indexLines("log", "0.4.19!", "0.4.20"),
		"rand":              indexLines("rand", "0.7.3", "0.8.5"),
		"pretty_assertions": indexLines("pretty_assertions", "1.4.0", "1.4.1"),
		"winapi":            indexLines("winapi", "0.3.9"),
		"cc":                indexLines("cc", "1.0.83", "1.1.0"),
		// once_cell is absent: the index answers 404.
	})
	osvSrv := fakeOSV(t, map[string]string{"regex@1.9.6": "GHSA-regex-0001"}, osvFail)
	a := newTestAdapter(t, Options{
		Index: srv.URL + "/",
		OSV:   osv.New(osv.Options{API: osvSrv.URL}),
	})
	projects, _ := a.Load(root, []string{
		filepath.Join(root, "Cargo.toml"),
		filepath.Join(root, "crates/app/Cargo.toml"),
		filepath.Join(root, "crates/skipped/Cargo.toml"),
	})
	return a, index, projects, ecosystem.AssessAll(context.Background(), a, projects)
}

func TestAssess(t *testing.T) {
	a, index, projects, result := assessWorkspace(t, false)
	if len(result) != len(projects) {
		t.Fatalf("got %d rows for %d projects", len(result), len(projects))
	}
	got := map[string]ecosystem.Assessment{}
	deps := map[string]ecosystem.Dependency{}
	for i, p := range projects {
		if len(result[i]) != len(p.Dependencies) {
			t.Fatalf("%s: %d assessments for %d deps", p.Name, len(result[i]), len(p.Dependencies))
		}
		for j, d := range p.Dependencies {
			if result[i][j].Advisories == nil {
				t.Errorf("%s %s: nil advisories", p.Name, d.Name)
			}
			got[p.Name+"/"+d.Kind+"/"+d.Name] = result[i][j]
			deps[p.Name+"/"+d.Kind+"/"+d.Name] = d
		}
	}
	check := func(key, wanted, latest, deprecated, errText string) {
		t.Helper()
		g, ok := got[key]
		if !ok {
			t.Errorf("%s: missing", key)
			return
		}
		gw, gl := wantedFor(deps[key].EffectiveSpec, g), offeredLatest(deps[key], g)
		if gw != wanted || gl != latest || g.Deprecated != deprecated || !strings.Contains(g.Err, errText) || (errText == "" && g.Err != "") {
			t.Errorf("%s = wanted %q latest %q deprecated %q err %q; want %q %q %q %q", key, gw, gl, g.Deprecated, g.Err, wanted, latest, deprecated, errText)
		}
	}
	// The yanked 1.0.201 and the 2.0.0 prerelease are neither wanted nor latest.
	check("app/dependencies/serde", "1.0.200", "1.0.200", "", "")
	check("app/dependencies/tokio", "1.40.0", "1.40.0", "", "")
	check("app/dependencies/regex", "1.9.7", "1.10.2", "", "")
	check("app/dependencies/log", "", "0.4.20", "version 0.4.19 is yanked", "")
	check("app/dependencies/rand", "0.7.3", "0.8.5", "", "")
	check("app/dev-dependencies/pretty_assertions", "1.4.1", "1.4.1", "", "")
	check("app/build-dependencies/cc", "1.1.0", "1.1.0", "", "")
	check("app/dependencies/core", "", "", "", "")
	check("app/dependencies/mygit", "", "", "", "")
	check("skipped/dependencies/once_cell", "", "", "", "no crate named once_cell in the registry")
	if note := got["skipped/dependencies/once_cell"].AdvisoryErr; note != "not checked: no Cargo.lock pins a version" {
		t.Errorf("unlocked once_cell AdvisoryErr = %q", note)
	}
	for _, key := range []string{"app/dependencies/regex", "app/dependencies/core", "app/dependencies/mygit"} {
		if note := got[key].AdvisoryErr; note != "" {
			t.Errorf("%s AdvisoryErr = %q", key, note)
		}
	}

	adv := got["app/dependencies/regex"].Advisories
	if len(adv) != 1 || adv[0].Severity != "high" || adv[0].Fixed != "1.9.7" {
		t.Errorf("regex advisories = %+v", adv)
	}
	if len(got["app/dependencies/serde"].Advisories) != 0 {
		t.Errorf("serde advisories = %+v", got["app/dependencies/serde"].Advisories)
	}

	// serde is used three times (root, app, app dev) but fetched once.
	for path, n := range index.hits {
		if n != 1 {
			t.Errorf("%s fetched %d times", path, n)
		}
	}
	if index.hits["se/rd/serde"] != 1 {
		t.Errorf("serde hits = %d", index.hits["se/rd/serde"])
	}

	// A second Assess within the TTL is served from the cache.
	ecosystem.AssessAll(context.Background(), a, projects)
	if index.hits["se/rd/serde"] != 1 {
		t.Errorf("serde refetched within TTL: %d", index.hits["se/rd/serde"])
	}
	// After the TTL it revalidates with the ETag.
	a.crates.Now = func() time.Time { return time.Now().Add(2 * cacheTTL) }
	again := ecosystem.AssessAll(context.Background(), a, projects)
	if index.hits["se/rd/serde"] != 2 || index.notMod == 0 {
		t.Errorf("serde after TTL: hits %d, 304s %d", index.hits["se/rd/serde"], index.notMod)
	}
	if !reflect.DeepEqual(again, ecosystem.AssessAll(context.Background(), a, projects)) {
		t.Error("revalidated results differ")
	}
}

func TestAssessAdvisoryFailure(t *testing.T) {
	_, _, projects, result := assessWorkspace(t, true)
	for i, p := range projects {
		for j, d := range p.Dependencies {
			if d.Source == "" || p.Name == "skipped" {
				continue
			}
			// The versions stand; only the advisories are unknown.
			r := result[i][j]
			if r.Err != "" || len(r.Versions) == 0 || !strings.Contains(r.AdvisoryErr, "couldn't check advisories") {
				t.Errorf("%s %s: err %q versions %v advisoryErr %q", p.Name, d.Name, r.Err, r.Versions, r.AdvisoryErr)
			}
		}
	}
}

// Crates that Cargo would fetch through source replacement or from another
// registry are private: their names never reach OSV.
func TestAssessNeverSendsPrivateCratesToOSV(t *testing.T) {
	mirror, mirrorSrv := newFakeIndex(t, map[string]string{"serde": indexLines("serde", "1.0.0", "1.0.5")})
	_, cratesSrv := newFakeIndex(t, map[string]string{"serde": indexLines("serde", "9.9.9")})
	var osvNames []string
	var mu sync.Mutex
	osvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Queries []struct {
				Package struct{ Name string } `json:"package"`
			} `json:"queries"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		for _, q := range body.Queries {
			osvNames = append(osvNames, q.Package.Name)
		}
		mu.Unlock()
		results := strings.TrimSuffix(strings.Repeat(`{},`, len(body.Queries)), ",")
		w.Write([]byte(`{"results":[` + results + `]}`))
	}))
	defer osvSrv.Close()

	manifest := "[package]\nname = \"p\"\n\n[dependencies]\nserde = \"1\"\n"
	// A lock pins serde, so only the source keeps it away from OSV.
	lock := "version = 3\n\n[[package]]\nname = \"serde\"\nversion = \"1.0.0\"\nsource = \"registry+https://github.com/rust-lang/crates.io-index\"\n"
	tests := []struct {
		name, config string
		wantErr      string
		wantLatest   string
		wantNote     string
	}{
		{"sparse mirror", "[source.crates-io]\nreplace-with = \"mirror\"\n\n[source.mirror]\nregistry = \"sparse+" + mirrorSrv.URL + "/\"\n", "", "1.0.5", "not checked: crate comes from source mirror"},
		{"vendored", "[source.crates-io]\nreplace-with = \"vendored-sources\"\n\n[source.vendored-sources]\ndirectory = \"vendor\"\n", "crates.io is replaced by source vendored-sources", "", "not checked: crate comes from source vendored-sources"},
		{"registry", "[source.crates-io]\nreplace-with = \"corp\"\n\n[registries.corp]\nindex = \"sparse+" + mirrorSrv.URL + "/\"\n", "", "1.0.5", "not checked: crate comes from registry corp"},
		{"chain", "[source.crates-io]\nreplace-with = \"a\"\n[source.a]\nreplace-with = \"b\"\n[source.b]\nlocal-registry = \"/srv/crates\"\n", "replaced by source b", "", "not checked: crate comes from source b"},
	}
	for _, tt := range tests {
		root := writeTree(t, map[string]string{"Cargo.toml": manifest, "Cargo.lock": lock, ".cargo/config.toml": tt.config})
		a := newTestAdapter(t, Options{Index: cratesSrv.URL, OSV: osv.New(osv.Options{API: osvSrv.URL})})
		projects, _ := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
		dep := projects[0].Dependencies[0]
		if dep.Source == a.index {
			t.Errorf("%s: Source is still crates.io", tt.name)
		}
		got := ecosystem.AssessAll(context.Background(), a, projects)[0][0]
		if !strings.Contains(got.Err, tt.wantErr) || (tt.wantErr == "" && got.Err != "") || latestFor(got) != tt.wantLatest || got.AdvisoryErr != tt.wantNote {
			t.Errorf("%s: %+v", tt.name, got)
		}
	}
	if len(osvNames) != 0 {
		t.Errorf("OSV was asked about %q", osvNames)
	}
	if mirror.hits[indexPath("serde")] == 0 {
		t.Error("the mirror was never asked")
	}

	// Without replacement the same crate is public and goes to OSV.
	root := writeTree(t, map[string]string{"Cargo.toml": manifest, "Cargo.lock": lock})
	a := newTestAdapter(t, Options{Index: cratesSrv.URL, OSV: osv.New(osv.Options{API: osvSrv.URL})})
	projects, _ := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
	if got := ecosystem.AssessAll(context.Background(), a, projects)[0][0]; got.AdvisoryErr != "" {
		t.Errorf("checked crate has AdvisoryErr %q", got.AdvisoryErr)
	}
	if !reflect.DeepEqual(osvNames, []string{"serde"}) {
		t.Errorf("OSV names = %q, want serde", osvNames)
	}

	// Without a lock nothing pins the version: the row says so and OSV is
	// not asked about the requirement's floor.
	osvNames = nil
	root = writeTree(t, map[string]string{"Cargo.toml": manifest})
	projects, _ = a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
	got := ecosystem.AssessAll(context.Background(), a, projects)[0][0]
	if got.AdvisoryErr != "not checked: no Cargo.lock pins a version" || latestFor(got) != "9.9.9" {
		t.Errorf("unlocked row = %+v", got)
	}
	if len(osvNames) != 0 {
		t.Errorf("OSV was asked about an unlocked crate: %q", osvNames)
	}
}

func TestAssessPrereleaseAndBounds(t *testing.T) {
	_, srv := newFakeIndex(t, map[string]string{
		"pre":    indexLines("pre", "1.0.0-alpha.1", "1.0.0-alpha.2", "1.0.0-beta.1!"),
		"mixed":  indexLines("mixed", "0.9.0", "1.0.0-rc.1", "1.0.0-rc.2"),
		"anyver": indexLines("anyver", "0.1.0", "0.2.0", "0.3.0-alpha"),
	})
	a := newTestAdapter(t, Options{Index: srv.URL, OSV: osv.New(osv.Options{API: fakeOSV(t, nil, false).URL})})
	project := ecosystem.Project{Manifest: "/x/Cargo.toml", Dependencies: []ecosystem.Dependency{
		{Name: "pre", EffectiveSpec: "1.0.0-alpha.1", Source: a.index},
		{Name: "mixed", EffectiveSpec: "1.0.0-rc.1", Source: a.index},
		{Name: "mixed", EffectiveSpec: "0.9", Source: a.index},
		{Name: "anyver", EffectiveSpec: "", Source: a.index},
	}}
	got := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{project})[0]
	want := []struct{ wanted, latest string }{
		{"1.0.0-alpha.2", "1.0.0-alpha.2"}, // only prereleases exist
		// A spec written at a prerelease follows prereleases while no newer
		// stable version is listed.
		{"1.0.0-rc.2", "1.0.0-rc.2"},
		{"0.9.0", "0.9.0"},
		{"0.2.0", "0.2.0"}, // no version reads as *
	}
	for i, w := range want {
		dep := project.Dependencies[i]
		spec := dep.EffectiveSpec
		if spec == "" {
			spec = "*"
		}
		wanted, latest := wantedFor(spec, got[i]), offeredLatest(dep, got[i])
		if wanted != w.wanted || latest != w.latest || got[i].Err != "" {
			t.Errorf("dep %d = wanted %q latest %q err %q, want %+v", i, wanted, latest, got[i].Err, w)
		}
	}
}

func TestAssessAlternateRegistry(t *testing.T) {
	index, srv := newFakeIndex(t, map[string]string{"corp-lib": indexLines("corp-lib", "1.0.0", "1.2.0")})
	index.files["config.json"] = `{"dl":"x","auth-required":true}`
	root := writeTree(t, map[string]string{
		"Cargo.toml": `[package]
name = "alt"

[dependencies]
corp-lib = { version = "1", registry = "corp" }
nowhere = { version = "1", registry = "nowhere" }
gitreg = { version = "1", registry = "gitreg" }
`,
		".cargo/config.toml": "[registry]\nglobal-credential-providers = [\"cargo:token\"]\n[registries.corp]\nindex = \"sparse+" + srv.URL + "/\"\n[registries.gitreg]\nindex = \"https://git.example/index.git\"\n",
	})
	env := map[string]string{"CARGO_REGISTRIES_CORP_TOKEN": "Bearer s3cret"}
	osvCalls := 0
	osvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		osvCalls++
		http.NotFound(w, r)
	}))
	defer osvSrv.Close()
	a := newTestAdapter(t, Options{Env: func(k string) string { return env[k] }, OSV: osv.New(osv.Options{API: osvSrv.URL})})
	projects, _ := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
	got := ecosystem.AssessAll(context.Background(), a, projects)[0]
	if wantedFor(projects[0].Dependencies[0].EffectiveSpec, got[0]) != "1.2.0" || got[0].Err != "" {
		t.Errorf("corp-lib = %+v", got[0])
	}
	if auth := index.auth[indexPath("corp-lib")]; auth != "Bearer s3cret" {
		t.Errorf("Authorization = %q", auth)
	}
	if !strings.Contains(got[1].Err, "alternate registry nowhere is not configured") {
		t.Errorf("nowhere = %+v", got[1])
	}
	if !strings.Contains(got[2].Err, "git index") {
		t.Errorf("gitreg = %+v", got[2])
	}
	if strings.Contains(got[1].Err+got[2].Err, "s3cret") {
		t.Error("an error leaked the token")
	}
	if osvCalls != 0 {
		t.Errorf("OSV asked about alternate-registry crates %d times", osvCalls)
	}
	for i, want := range []string{"registry corp", "registry nowhere", "registry gitreg"} {
		if got[i].AdvisoryErr != "not checked: crate comes from "+want {
			t.Errorf("dep %d AdvisoryErr = %q", i, got[i].AdvisoryErr)
		}
	}
}

func TestAssessConcurrencyAndCancel(t *testing.T) {
	files := map[string]string{}
	var deps []ecosystem.Dependency
	for i := range 30 {
		name := "crate" + string(rune('a'+i%26)) + strings.Repeat("x", i/26)
		files[name] = indexLines(name, "1.0.0")
		deps = append(deps, ecosystem.Dependency{Name: name, EffectiveSpec: "1", Source: DefaultIndex})
	}
	index, srv := newFakeIndex(t, files)
	index.delay = 20 * time.Millisecond
	a := newTestAdapter(t, Options{Index: srv.URL, OSV: osv.New(osv.Options{API: fakeOSV(t, nil, false).URL})})
	for i := range deps {
		deps[i].Source = a.index
	}
	project := ecosystem.Project{Dependencies: deps}
	got := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{project})[0]
	for i, g := range got {
		if wantedFor(deps[i].EffectiveSpec, g) != "1.0.0" {
			t.Errorf("dep %d = %+v", i, g)
		}
	}
	if index.peak > maxConcurrentFetches || index.peak < 2 {
		t.Errorf("peak concurrency = %d", index.peak)
	}

	b := newTestAdapter(t, Options{Index: srv.URL, OSV: osv.New(osv.Options{API: fakeOSV(t, nil, false).URL})})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for i := range deps {
		deps[i].Source = b.index
	}
	for _, g := range ecosystem.AssessAll(ctx, b, []ecosystem.Project{{Dependencies: deps}})[0] {
		if g.Err == "" {
			t.Errorf("cancelled Assess returned %+v", g)
			break
		}
	}
}
