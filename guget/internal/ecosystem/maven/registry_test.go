package maven

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

// fakeRepos serves maven-metadata.xml for several repositories under
// /central/, /google/, /portal/, and /custom/ on one server.
type fakeRepos struct {
	t        *testing.T
	mu       sync.Mutex
	versions map[string][]string // "central/com/example/lib" -> versions
	statuses map[string][]int    // statuses to answer before serving, in order
	hits     map[string]int
	inFlight int
	maxSeen  int
	osvNames []string
	delay    time.Duration
}

func (f *fakeRepos) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if ua := r.Header.Get("User-Agent"); ua != ecosystem.UserAgent {
		f.t.Errorf("User-Agent = %q", ua)
	}
	key := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/"), "/maven-metadata.xml")
	f.mu.Lock()
	f.hits[key]++
	f.inFlight++
	f.maxSeen = max(f.maxSeen, f.inFlight)
	var status int
	if seq := f.statuses[key]; len(seq) > 0 {
		status, f.statuses[key] = seq[0], seq[1:]
	}
	versions, ok := f.versions[key]
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.inFlight--
		f.mu.Unlock()
	}()
	time.Sleep(f.delay)
	switch {
	case status == http.StatusTooManyRequests:
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(status)
	case status != 0:
		w.WriteHeader(status)
	case !ok:
		http.NotFound(w, r)
	default:
		fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?><metadata><versioning><latest>99.0-SNAPSHOT</latest><release>99.0</release><versions>`)
		for _, v := range versions {
			fmt.Fprintf(w, "<version>%s</version>", v)
		}
		fmt.Fprint(w, `</versions></versioning></metadata>`)
	}
}

func (f *fakeRepos) hitCount(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits[key]
}

// fakeOSV reports one advisory for log4j-core 2.14.1 and records every
// package name it is asked about in repos.osvNames.
func fakeOSV(t *testing.T, repos *fakeRepos) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
				if q.Package.Ecosystem != osv.EcosystemMaven {
					t.Errorf("OSV ecosystem = %q", q.Package.Ecosystem)
				}
				repos.mu.Lock()
				repos.osvNames = append(repos.osvNames, q.Package.Name)
				repos.mu.Unlock()
				if q.Package.Name == "org.apache.logging.log4j:log4j-core" && q.Version == "2.14.1" {
					results = append(results, `{"vulns":[{"id":"GHSA-jfh8-c2jp-5v3q"}]}`)
				} else {
					results = append(results, `{}`)
				}
			}
			fmt.Fprintf(w, `{"results":[%s]}`, strings.Join(results, ","))
		case r.URL.Path == "/v1/vulns/GHSA-jfh8-c2jp-5v3q":
			fmt.Fprint(w, `{"id":"GHSA-jfh8-c2jp-5v3q","summary":"Remote code injection in Log4j","aliases":["CVE-2021-44228"],
				"database_specific":{"severity":"CRITICAL"},
				"affected":[{"package":{"ecosystem":"Maven","name":"org.apache.logging.log4j:log4j-core"},
					"ranges":[{"type":"ECOSYSTEM","events":[{"introduced":"2.0-beta9"},{"fixed":"2.3.1"},{"introduced":"2.4"},{"fixed":"2.12.2"},{"introduced":"2.13.0"},{"fixed":"2.15.0"}]}]}],
				"references":[{"type":"ADVISORY","url":"https://nvd.nist.gov/vuln/detail/CVE-2021-44228"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
}

func newTestAdapter(t *testing.T, repos *fakeRepos) (*Adapter, *httptest.Server) {
	return newTestAdapterWith(t, repos, func(string) string { return "" })
}

// newTestAdapterWith is newTestAdapter with a Maven settings.xml, written
// by settings once the server's URL is known. The user's own
// ~/.m2/settings.xml is never read.
func newTestAdapterWith(t *testing.T, repos *fakeRepos, settings func(srvURL string) string) (*Adapter, *httptest.Server) {
	srv := httptest.NewServer(repos)
	settingsPath := filepath.Join(t.TempDir(), "settings.xml")
	if s := settings(srv.URL); s != "" {
		if err := os.WriteFile(settingsPath, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(srv.Close)
	osvSrv := fakeOSV(t, repos)
	t.Cleanup(osvSrv.Close)
	a := New(Options{
		HTTP: srv.Client(), Central: srv.URL + "/central", Google: srv.URL + "/google/", PluginPortal: srv.URL + "/portal/",
		OSV: osv.New(osv.Options{HTTP: osvSrv.Client(), API: osvSrv.URL}), MavenSettings: settingsPath,
	})
	return a, srv
}

func TestAssess(t *testing.T) {
	repos := &fakeRepos{t: t, hits: map[string]int{}, delay: 5 * time.Millisecond,
		versions: map[string][]string{
			"central/com/example/shared":                                 {"1.0", "1.1", "1.2", "2.0-RC1", "2.0.0-SNAPSHOT"},
			"central/com/example/pre":                                    {"1.0", "1.5", "2.0-M1", "2.0-RC2"},
			"google/androidx/core/core":                                  {"1.10.0", "1.12.0", "1.13.0-alpha01"},
			"portal/org/example/plugin/org.example.plugin.gradle.plugin": {"1.0", "1.4"},
			"custom/com/example/custom-only":                             {"1.0", "3.0"},
			"central/com/example/flaky":                                  {"1.0", "1.1"},
			"central/org/apache/logging/log4j/log4j-core":                {"2.14.1", "2.17.1", "2.23.1", "3.0.0-beta2"},
		},
		statuses: map[string][]int{
			"central/com/example/flaky": {http.StatusTooManyRequests},
			// Server errors are retried; one that persists is reported.
			"central/com/example/broken": {http.StatusInternalServerError, http.StatusInternalServerError, http.StatusInternalServerError},
		},
	}
	a, srv := newTestAdapter(t, repos)
	root := writeTree(t, map[string]string{
		"settings.gradle": "include ':a', ':b'\n",
		"build.gradle": "plugins { id 'org.example.plugin' version '1.0' }\n" +
			"allprojects { repositories { maven { url '" + srv.URL + "/custom' }\n mavenCentral()\n google() } }\n",
		"a/build.gradle": `dependencies {
    implementation 'com.example:shared:1.0'
    implementation 'com.example:pre:2.0-M1'
    implementation 'androidx.core:core:1.12.0'
    implementation 'com.example:missing:1.0'
    implementation 'com.example:custom-only:1.0'
    implementation 'com.example:flaky:1.0'
    implementation 'com.example:broken:1.0'
    implementation 'org.apache.logging.log4j:log4j-core:2.14.1'
    implementation project(':b')
}`,
		"b/build.gradle": `dependencies {
    implementation 'com.example:shared:1.0'
    implementation 'com.example:pre:1.0'
}`,
		"m/pom.xml": `<project><groupId>g</groupId><artifactId>m</artifactId><version>1</version>
  <modules><module>sub</module></modules>
  <dependencies><dependency><groupId>com.example</groupId><artifactId>shared</artifactId><version>1.0</version></dependency></dependencies></project>`,
		"m/sub/pom.xml": `<project><parent><groupId>g</groupId><artifactId>m</artifactId><version>1</version></parent><artifactId>sub</artifactId></project>`,
	})
	projects := loadTree(t, a, root)
	out := ecosystem.AssessAll(context.Background(), a, projects)

	if len(out) != len(projects) {
		t.Fatalf("got %d results for %d projects", len(out), len(projects))
	}
	type want struct{ latest, err, advisoryErr string }
	wants := map[string]map[string]want{
		"a": {
			"com.example:shared":                  {latest: "1.2"},
			"com.example:pre":                     {latest: "2.0-RC2"}, // the current version is a prerelease
			"androidx.core:core":                  {latest: "1.12.0"},
			"com.example:missing":                 {err: "com.example:missing not found in " + repoLabel(srv.URL), advisoryErr: "vulnerabilities not checked: no repository answered"},
			"com.example:custom-only":             {latest: "3.0", advisoryErr: "not checked: found only in " + repoLabel(srv.URL)},
			"com.example:flaky":                   {latest: "1.1"},
			"com.example:broken":                  {err: "500 Internal Server Error", advisoryErr: "vulnerabilities not checked: no repository answered"},
			"org.apache.logging.log4j:log4j-core": {latest: "2.23.1"},
		},
		"b": {
			"com.example:shared": {latest: "1.2"},
			"com.example:pre":    {latest: "1.5"},
		},
		filepathBase(root): {"org.example.plugin": {latest: "1.4", advisoryErr: "not checked: Gradle plugins are not in the advisory database"}},
		"m":                {"com.example:shared": {latest: "1.2"}},
		"sub":              {"g:m": {}}, // a parent in the workspace is not looked up
	}
	for i, p := range projects {
		if len(out[i]) != len(p.Dependencies) {
			t.Fatalf("%s: %d results for %d dependencies", p.Name, len(out[i]), len(p.Dependencies))
		}
		for j, d := range p.Dependencies {
			got := out[i][j]
			if got.Advisories == nil {
				t.Errorf("%s %s: Advisories is nil", p.Name, d.Name)
			}
			if got.Wanted != "" || got.Deprecated != "" {
				t.Errorf("%s %s: Wanted %q Deprecated %q", p.Name, d.Name, got.Wanted, got.Deprecated)
			}
			w, ok := wants[p.Name][d.Name]
			if !ok {
				t.Errorf("%s: unexpected dependency %s", p.Name, d.Name)
				continue
			}
			if got.Latest != w.latest || (w.err == "") != (got.Err == "") || !strings.Contains(got.Err, w.err) {
				t.Errorf("%s %s: Latest %q Err %q, want %q %q", p.Name, d.Name, got.Latest, got.Err, w.latest, w.err)
			}
			if strings.Contains(got.Err, srv.URL) {
				t.Errorf("%s %s: error repeats the URL: %q", p.Name, d.Name, got.Err)
			}
			// Source names the repository that answered when it is not
			// the one Load chose.
			wantSource := ""
			if d.Name == "com.example:custom-only" {
				wantSource = srv.URL + "/custom/"
			}
			if got.Source != wantSource || got.AdvisoryErr != w.advisoryErr {
				t.Errorf("%s %s: Source %q AdvisoryErr %q, want %q %q", p.Name, d.Name, got.Source, got.AdvisoryErr, wantSource, w.advisoryErr)
			}
			if d.Name == "org.apache.logging.log4j:log4j-core" {
				if len(got.Advisories) != 1 {
					t.Fatalf("log4j advisories = %+v", got.Advisories)
				}
				adv := got.Advisories[0]
				if adv.Severity == "" || adv.Fixed != "2.15.0" || !strings.Contains(adv.Title, "Log4j") {
					t.Errorf("log4j advisory = %+v", adv)
				}
			} else if len(got.Advisories) != 0 {
				t.Errorf("%s %s: advisories %+v", p.Name, d.Name, got.Advisories)
			}
		}
	}

	// Versions lists the metadata's versions newest first, and dependencies
	// answered by the same lookup share one list.
	shared := map[string][]ecosystem.PublishedVersion{}
	for i, p := range projects {
		for j, d := range p.Dependencies {
			if d.Name == "com.example:shared" {
				shared[p.Name] = out[i][j].Versions
			}
		}
	}
	var listed []string
	for _, v := range shared["a"] {
		if v.Prerelease {
			listed = append(listed, v.Version+"(pre)")
		} else {
			listed = append(listed, v.Version)
		}
	}
	if g := strings.Join(listed, " "); g != "2.0.0-SNAPSHOT(pre) 2.0-RC1(pre) 1.2 1.1 1.0" {
		t.Errorf("com.example:shared Versions = %s", g)
	}
	if b := shared["b"]; len(b) == 0 || &b[0] != &shared["a"][0] {
		t.Error("projects a and b do not share com.example:shared's version list")
	}

	// Only artifacts a public repository answered for go to OSV: never one
	// found only in the project's own repository, nor plugin markers.
	repos.mu.Lock()
	sent := slices.Clone(repos.osvNames)
	repos.mu.Unlock()
	slices.Sort(sent)
	sent = slices.Compact(sent)
	wantSent := []string{"androidx.core:core", "com.example:flaky", "com.example:pre", "com.example:shared", "org.apache.logging.log4j:log4j-core"}
	if !slices.Equal(sent, wantSent) {
		t.Errorf("sent to OSV: %v\nwant         %v", sent, wantSent)
	}

	// Each artifact was fetched once however many projects use it; the
	// rate-limited one was retried once; requests stayed within the bound.
	// The project's own repository is asked first, so an artifact it
	// serves is never requested from Central.
	for key, n := range map[string]int{
		"central/com/example/shared":      1,
		"central/com/example/flaky":       2,
		"custom/com/example/custom-only":  1,
		"central/com/example/custom-only": 0,
		"custom/com/example/shared":       1,
	} {
		if got := repos.hitCount(key); got != n {
			t.Errorf("%s requested %d times, want %d", key, got, n)
		}
	}
	if repos.maxSeen > maxInFlight {
		t.Errorf("%d requests in flight, limit %d", repos.maxSeen, maxInFlight)
	}

	// A second Assess is answered from the cache, except for failures.
	before := repos.hitCount("central/com/example/shared")
	ecosystem.AssessAll(context.Background(), a, projects)
	if got := repos.hitCount("central/com/example/shared"); got != before {
		t.Errorf("cached artifact requested again (%d -> %d)", before, got)
	}
	// The first Assess tried three times; the failure was not kept, so the
	// second asked again.
	if got := repos.hitCount("central/com/example/broken"); got != 4 {
		t.Errorf("failed artifact requested %d times after two Assess calls, want 4", got)
	}
}

func filepathBase(path string) string {
	return path[strings.LastIndexAny(path, `/\`)+1:]
}

func TestAssessHonoursContext(t *testing.T) {
	repos := &fakeRepos{t: t, hits: map[string]int{}, versions: map[string][]string{}, statuses: map[string][]int{}}
	a, _ := newTestAdapter(t, repos)
	root := writeTree(t, map[string]string{"build.gradle": "repositories { mavenCentral() }\ndependencies { implementation 'g:a:1.0' }"})
	projects := loadTree(t, a, root)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	out := ecosystem.AssessAll(ctx, a, projects)
	if !strings.Contains(out[0][0].Err, "canceled") {
		t.Errorf("Err = %q, want a cancellation", out[0][0].Err)
	}
}

func TestAssessManyArtifactsStaysBounded(t *testing.T) {
	repos := &fakeRepos{t: t, hits: map[string]int{}, versions: map[string][]string{}, statuses: map[string][]int{}, delay: 20 * time.Millisecond}
	var deps strings.Builder
	deps.WriteString("repositories { mavenCentral() }\ndependencies {\n")
	for i := range 16 {
		repos.versions[fmt.Sprintf("central/g/a%d", i)] = []string{"1.0", "2.0"}
		fmt.Fprintf(&deps, "  implementation 'g:a%d:1.0'\n", i)
	}
	deps.WriteString("}\n")
	a, _ := newTestAdapter(t, repos)
	projects := loadTree(t, a, writeTree(t, map[string]string{"build.gradle": deps.String()}))
	start := time.Now()
	out := ecosystem.AssessAll(context.Background(), a, projects)
	for j, r := range out[0] {
		if r.Latest != "2.0" || r.Err != "" {
			t.Errorf("dependency %d: %+v", j, r)
		}
	}
	if repos.maxSeen > maxInFlight || repos.maxSeen < 2 {
		t.Errorf("max in flight = %d, want 2..%d", repos.maxSeen, maxInFlight)
	}
	if elapsed := time.Since(start); elapsed < 4*20*time.Millisecond {
		t.Errorf("16 requests of 20ms finished in %v; the bound was not applied", elapsed)
	}
}

func TestAssessReportsAdvisoryFailure(t *testing.T) {
	repos := &fakeRepos{t: t, hits: map[string]int{}, statuses: map[string][]int{}, versions: map[string][]string{"central/g/a": {"1.0", "1.1"}}}
	srv := httptest.NewServer(repos)
	defer srv.Close()
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer down.Close()
	a := New(Options{HTTP: srv.Client(), Central: srv.URL + "/central/", OSV: osv.New(osv.Options{HTTP: down.Client(), API: down.URL})})
	projects := loadTree(t, a, writeTree(t, map[string]string{"build.gradle": "repositories { mavenCentral() }\ndependencies { implementation 'g:a:1.0' }"}))
	got := ecosystem.AssessAll(context.Background(), a, projects)[0][0]
	if got.Latest != "1.1" || got.Err != "" || !strings.Contains(got.AdvisoryErr, "503") {
		t.Errorf("assessment = %+v", got)
	}
}

func TestCleanRepoURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://user:pass@repo.example.com/m2?x=1": "https://repo.example.com/m2/",
		"http://repo.example.com/maven2/":           "http://repo.example.com/maven2/",
		"file:///home/me/.m2/repository":            "",
		"${repoUrl}":                                "",
		"":                                          "",
	} {
		if got := cleanRepoURL(in); got != want {
			t.Errorf("cleanRepoURL(%q) = %q, want %q", in, got, want)
		}
	}
}
