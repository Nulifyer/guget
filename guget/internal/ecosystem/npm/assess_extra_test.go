package npm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

func depResult(t *testing.T, p ecosystem.Project, results []ecosystem.Assessment, name string) ecosystem.Assessment {
	t.Helper()
	for i, d := range p.Dependencies {
		if d.Name == name {
			return results[i]
		}
	}
	t.Fatalf("%s has no %s", p.Manifest, name)
	return ecosystem.Assessment{}
}

// fakeOSV serves OSV's batch query and record endpoints, reporting
// GHSA-minimist for minimist 1.2.5, and records every queried name.
func fakeOSV(t *testing.T) (*osv.Client, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/querybatch":
			var body struct {
				Queries []struct {
					Package struct{ Name, Ecosystem string } `json:"package"`
					Version string                           `json:"version"`
				} `json:"queries"`
			}
			json.NewDecoder(r.Body).Decode(&body)
			var results []string
			for _, q := range body.Queries {
				mu.Lock()
				asked = append(asked, q.Package.Ecosystem+":"+q.Package.Name+"@"+q.Version)
				mu.Unlock()
				if q.Package.Name == "minimist" && q.Version == "1.2.5" {
					results = append(results, `{"vulns":[{"id":"GHSA-minimist"}]}`)
				} else {
					results = append(results, `{}`)
				}
			}
			io.WriteString(w, `{"results":[`+strings.Join(results, ",")+`]}`)
		case r.URL.Path == "/v1/vulns/GHSA-minimist":
			io.WriteString(w, `{"id":"GHSA-minimist","summary":"Prototype Pollution in minimist","database_specific":{"severity":"CRITICAL"},
				"affected":[{"package":{"ecosystem":"npm","name":"minimist"},"ranges":[{"type":"SEMVER","events":[{"introduced":"0"},{"fixed":"1.2.6"}]}]}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return osv.New(osv.Options{API: srv.URL}), func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), asked...)
	}
}

// hostRouter sends every request to srv, whatever host it names, so a test
// can stand in for registry.npmjs.org. Requests for hosts are recorded.
type hostRouter struct {
	srv   *httptest.Server
	mu    sync.Mutex
	hosts map[string]bool
}

func (h *hostRouter) Do(req *http.Request) (*http.Response, error) {
	h.mu.Lock()
	if h.hosts == nil {
		h.hosts = map[string]bool{}
	}
	h.hosts[req.URL.Host] = true
	h.mu.Unlock()
	target, _ := url.Parse(h.srv.URL)
	clone := req.Clone(req.Context())
	clone.URL.Scheme, clone.URL.Host, clone.Host = target.Scheme, target.Host, ""
	return h.srv.Client().Do(clone)
}

// noBulkRegistry serves minimist and @acme/secret packuments and answers the
// bulk advisory endpoint with status, or drops the connection when status
// is 0.
func noBulkRegistry(t *testing.T, status int) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/-/npm/v1/security/") {
			if status == 0 {
				conn, _, _ := w.(http.Hijacker).Hijack()
				conn.Close()
				return
			}
			w.WriteHeader(status)
			return
		}
		io.WriteString(w, `{"dist-tags":{"latest":"1.2.8"},"versions":{"1.0.0":{},"1.2.5":{},"1.2.8":{}}}`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

const minimistAndSecret = `{"lockfileVersion":3,"packages":{"":{},"node_modules/minimist":{"version":"1.2.5"},"node_modules/@acme/secret":{"version":"1.0.0"},"node_modules/@types/x":{"version":"1.0.0"}}}`

func TestPublicRegistryFallsBackToOSV(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented, 0} {
		router := &hostRouter{srv: noBulkRegistry(t, status)}
		root := t.TempDir()
		writeFiles(t, root, map[string]string{
			"package.json": `{"name":"app","dependencies":{"minimist":"1.2.5","@acme/secret":"^1.0.0"}}`,
			// Signed in to npm: scoped packages may be private ones.
			".npmrc":            "//registry.npmjs.org/:_authToken=tok\n",
			"package-lock.json": minimistAndSecret,
		})
		client, asked := fakeOSV(t)
		a := New(Options{HTTP: router, Home: t.TempDir(), Env: envMap(nil), OSV: client})
		p := loadDir(t, a, root)["package.json"]
		results := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})[0]
		minimist := depResult(t, p, results, "minimist")
		if minimist.Err != "" || minimist.AdvisoryErr != "" || len(minimist.Advisories) != 1 || minimist.Advisories[0].Fixed != "1.2.6" || minimist.Advisories[0].Severity != "critical" {
			t.Errorf("status %d: minimist = %+v", status, minimist)
		}
		secret := depResult(t, p, results, "@acme/secret")
		// A registry without the endpoint is a deliberate skip; one that
		// failed at it leaves the package's vulnerabilities not checked.
		if secret.Err != "" || secret.AdvisoryErr == "" || ecosystem.Deliberate(secret.AdvisoryErr) != (status != 0) || latestFor(secret) != "1.2.8" || len(secret.Advisories) != 0 {
			t.Errorf("status %d: @acme/secret = %+v; want AdvisoryErr and versions intact", status, secret)
		}
		if got := asked(); len(got) != 1 || got[0] != "npm:minimist@1.2.5" {
			t.Errorf("status %d: OSV was asked %q", status, got)
		}
		if !router.hosts["registry.npmjs.org"] {
			t.Errorf("status %d: requests went to %v", status, router.hosts)
		}
	}
}

func TestPrivateRegistryIsNeverSentToOSV(t *testing.T) {
	registry := noBulkRegistry(t, http.StatusNotFound)
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"package.json":      `{"name":"app","dependencies":{"minimist":"1.2.5","@types/x":"^1.0.0"}}`,
		".npmrc":            "registry=" + registry.URL + "/\n",
		"package-lock.json": minimistAndSecret,
	})
	client, asked := fakeOSV(t)
	a := New(Options{Home: t.TempDir(), Env: envMap(nil), OSV: client})
	p := loadDir(t, a, root)["package.json"]
	for i, got := range ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})[0] {
		if got.Err != "" || !ecosystem.Deliberate(got.AdvisoryErr) || latestFor(got) != "1.2.8" || wantedFor(p.Dependencies[i].EffectiveSpec, got) == "" {
			t.Errorf("%s = %+v; want AdvisoryErr with the versions intact", p.Dependencies[i].Name, got)
		}
	}
	if got := asked(); len(got) != 0 {
		t.Errorf("OSV was asked %q about a private registry's packages", got)
	}
}

func TestUncheckedRowsSayWhy(t *testing.T) {
	srv, _ := fakeRegistry(t, map[string]string{
		"left-pad": `{"dist-tags":{"latest":"1.3.0"},"versions":{"1.3.0":{}}}`,
	}, `{}`)
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		// No lockfile: the newest version the range allows is checked.
		"package.json": `{"name":"app","dependencies":{"left-pad":"^1.0.0","local":"file:../local"}}`,
	})
	a := New(Options{Home: t.TempDir(), Env: envMap(map[string]string{"npm_config_registry": srv.URL})})
	p := loadDir(t, a, root)["package.json"]
	results := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})[0]
	if got := depResult(t, p, results, "left-pad"); got.AdvisoryErr != "" || got.AdvisoryVersion != "1.3.0" || latestFor(got) != "1.3.0" {
		t.Errorf("unlocked left-pad = %+v", got)
	}
	if got := depResult(t, p, results, "local"); !ecosystem.Deliberate(got.AdvisoryErr) {
		t.Errorf("file: dependency = %+v; want a deliberate skip", got)
	}
}

func TestPublicPackage(t *testing.T) {
	anon, signedIn := newRegistryConfig(), newRegistryConfig()
	signedIn.auth["//registry.npmjs.org/"] = "Bearer t"
	for _, tc := range []struct {
		cfg            *registryConfig
		registry, name string
		want           bool
	}{
		{anon, DefaultRegistry, "react", true},
		{anon, DefaultRegistry, "@types/node", true},
		{anon, "https://registry.yarnpkg.com/", "@types/node", true},
		{signedIn, DefaultRegistry, "react", true},
		{signedIn, DefaultRegistry, "@types/node", false},
		{anon, "https://npm.internal.example/", "react", false},
		{anon, "https://registry.npmjs.org.evil.example/", "react", false},
		{anon, "https://proxy.example/registry.npmjs.org/", "react", false},
		{anon, "https://registry.npmjs.org/some/path/", "react", false},
	} {
		if got := publicPackage(tc.cfg, tc.registry, tc.name); got != tc.want {
			t.Errorf("publicPackage(%s, %s) = %v, want %v", tc.registry, tc.name, got, tc.want)
		}
	}
}

func TestOSVClientFromOptionsIsShared(t *testing.T) {
	client, _ := fakeOSV(t)
	a := New(Options{OSV: client})
	if a.osv != client || a.Registry().osv != client {
		t.Error("Options.OSV must be used by the adapter and its Registry")
	}
}

func TestBulkAdvisoryFixedFromPackument(t *testing.T) {
	srv, _ := fakeRegistry(t, map[string]string{
		"minimist": `{"dist-tags":{"latest":"1.2.8"},"versions":{"1.2.0":{},"1.2.5":{},"1.2.6-rc.1":{},"1.2.6":{},"1.2.8":{}}}`,
	}, `{"minimist":[{"title":"Prototype Pollution","url":"u","severity":"critical","vulnerable_versions":"<1.2.6"},{"title":"Unfixed","url":"v","severity":"low","vulnerable_versions":">=1.0.0"}]}`)
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"package.json":      `{"name":"app","dependencies":{"minimist":"^1.2.0"}}`,
		"package-lock.json": `{"lockfileVersion":3,"packages":{"":{},"node_modules/minimist":{"version":"1.2.5"}}}`,
	})
	a := New(Options{Home: t.TempDir(), Env: envMap(map[string]string{"npm_config_registry": srv.URL})})
	p := loadDir(t, a, root)["package.json"]
	got := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})[0][0]
	if len(got.Advisories) != 2 || got.Advisories[0].Fixed != "1.2.6" || got.Advisories[1].Fixed != "" {
		t.Errorf("advisories = %+v; want Fixed 1.2.6 (skipping the prerelease) and none for the unfixed one", got.Advisories)
	}
}

func TestReleaseAgeGateHidesYoungVersions(t *testing.T) {
	now := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	original := timeNow
	timeNow = func() time.Time { return now }
	t.Cleanup(func() { timeNow = original })
	ago := func(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }
	day := 24 * time.Hour

	var mu sync.Mutex
	accepts := map[string]string{}
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			io.WriteString(w, `{}`)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/")
		mu.Lock()
		accepts[name] = r.Header.Get("Accept")
		mu.Unlock()
		full := r.Header.Get("Accept") == "application/json"
		times := ""
		switch name {
		case "left-pad":
			if full {
				times = `,"time":{"created":"` + ago(400*day) + `","1.0.0":"` + ago(300*day) + `","1.1.0":"` + ago(3*day) + `","1.2.0":"` + ago(day) + `"}`
			}
			io.WriteString(w, `{"dist-tags":{"latest":"1.2.0"},"versions":{"1.0.0":{},"1.1.0":{},"1.2.0":{}}`+times+`}`)
		case "typescript":
			if full {
				times = `,"time":{"5.9.2":"` + ago(30*day) + `","5.9.3":"` + ago(time.Hour) + `"}`
			}
			io.WriteString(w, `{"dist-tags":{"latest":"5.9.3"},"versions":{"5.9.2":{},"5.9.3":{}}`+times+`}`)
		}
	}))
	defer registry.Close()

	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"pnpm-workspace.yaml":       "packages:\n  - packages/*\nminimumReleaseAge: 2880 # two days\nminimumReleaseAgeExclude:\n  - typescript\n",
		"package.json":              `{"name":"root","private":true}`,
		"packages/app/package.json": `{"name":"app","dependencies":{"left-pad":"^1.0.0"},"devDependencies":{"typescript":"~5.9.0"}}`,
	})
	a := New(Options{Home: t.TempDir(), Env: envMap(map[string]string{"pnpm_config_registry": registry.URL}), OSV: osv.New(osv.Options{API: "http://127.0.0.1:1"})})
	p := loadDir(t, a, root)["packages/app/package.json"]
	if p.Tool != "pnpm" {
		t.Fatalf("tool = %s", p.Tool)
	}
	results := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})[0]
	if got := depResult(t, p, results, "left-pad"); wantedFor("^1.0.0", got) != "1.1.0" || latestFor(got) != "1.1.0" {
		t.Errorf("left-pad = %+v; 1.2.0 is a day old and the gate is two days", got)
	}
	if got := depResult(t, p, results, "typescript"); wantedFor("~5.9.0", got) != "5.9.3" || latestFor(got) != "5.9.3" {
		t.Errorf("typescript is exempt: %+v", got)
	}
	if accepts["left-pad"] != "application/json" || !strings.HasPrefix(accepts["typescript"], "application/vnd.npm.install-v1+json") {
		t.Errorf("Accept headers = %q; only the gated package needs the full document", accepts)
	}

	// Versions keeps what the gate holds back, marked Unlisted, with the
	// publish times of the full document.
	leftPad := depResult(t, p, results, "left-pad")
	if got := versionSummary(leftPad.Versions); got != "1.2.0(unlisted) 1.1.0 1.0.0" {
		t.Errorf("left-pad Versions = %s", got)
	}
	if leftPad.Recommended != "1.2.0" {
		t.Errorf("left-pad Recommended = %q, want the latest tag 1.2.0", leftPad.Recommended)
	}
	if len(leftPad.Versions) == 3 && !leftPad.Versions[1].Published.Equal(now.Add(-3*day)) {
		t.Errorf("left-pad 1.1.0 Published = %v", leftPad.Versions[1].Published)
	}
	if got := versionSummary(depResult(t, p, results, "typescript").Versions); got != "5.9.3 5.9.2" {
		t.Errorf("typescript is exempt, so nothing is unlisted: %s", got)
	}
}

// versionSummary writes versions as "1.2.0(unlisted,pre,deprecated) 1.1.0".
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
		if v.Deprecated != "" {
			flags = append(flags, "deprecated")
		}
		if len(flags) > 0 {
			parts = append(parts, v.Version+"("+strings.Join(flags, ",")+")")
		} else {
			parts = append(parts, v.Version)
		}
	}
	return strings.Join(parts, " ")
}

func TestAssessVersionsAreSharedAcrossProjects(t *testing.T) {
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			io.WriteString(w, `{}`)
			return
		}
		io.WriteString(w, `{"dist-tags":{"latest":"2.0.0","next":"3.0.0-rc.1"},"versions":{"1.0.0":{},"10.0.0-alpha":{},"2.0.0":{},"3.0.0-rc.1":{},"1.5.0":{"deprecated":"use 2"},"not-semver":{}}}`)
	}))
	defer registry.Close()
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"a/package.json": `{"name":"a","dependencies":{"lib":"^1.0.0"}}`,
		"b/package.json": `{"name":"b","devDependencies":{"lib":"^2.0.0"}}`,
	})
	a := New(Options{Home: t.TempDir(), Env: envMap(map[string]string{"npm_config_registry": registry.URL}), OSV: osv.New(osv.Options{API: "http://127.0.0.1:1"})})
	projects := loadDir(t, a, root)
	pa, pb := projects["a/package.json"], projects["b/package.json"]
	results := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{pa, pb})
	va, vb := results[0][0].Versions, results[1][0].Versions
	if got := versionSummary(va); got != "10.0.0-alpha(pre) 3.0.0-rc.1(pre) 2.0.0 1.5.0(deprecated) 1.0.0" {
		t.Errorf("Versions = %s", got)
	}
	if len(va) == 0 || len(vb) != len(va) || &va[0] != &vb[0] {
		t.Error("two projects on the same package do not share one version list")
	}
	if results[0][0].Recommended != "2.0.0" || results[1][0].Recommended != "2.0.0" {
		t.Errorf("Recommended = %q, %q; want the latest tag", results[0][0].Recommended, results[1][0].Recommended)
	}
}
