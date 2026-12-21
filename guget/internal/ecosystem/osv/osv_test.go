package osv

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
)

func semverish(a, b string) (int, bool) {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < max(len(pa), len(pb)); i++ {
		var x, y string
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		if len(x) != len(y) {
			if len(x) < len(y) {
				return -1, true
			}
			return 1, true
		}
		if c := strings.Compare(x, y); c != 0 {
			return c, true
		}
	}
	return 0, true
}

func TestAdvisoriesGroupsAliasesAndPicksTheFix(t *testing.T) {
	var batches, fetches atomic.Int32
	records := map[string]string{
		"GHSA-aaaa-bbbb-cccc": `{"id":"GHSA-aaaa-bbbb-cccc","summary":"Prototype pollution","aliases":["CVE-2024-1"],
			"database_specific":{"severity":"MODERATE"},
			"affected":[{"package":{"ecosystem":"PyPI","name":"Some_Pkg"},"ranges":[{"type":"ECOSYSTEM","events":[{"introduced":"0"},{"fixed":"1.2.0"},{"introduced":"2.0.0"},{"fixed":"2.0.5"}]}]}]}`,
		"PYSEC-2024-9": `{"id":"PYSEC-2024-9","details":"Same bug, PyPA's copy.","aliases":["CVE-2024-1","GHSA-aaaa-bbbb-cccc"],
			"affected":[{"package":{"ecosystem":"PyPI","name":"some-pkg"},"ranges":[{"type":"ECOSYSTEM","events":[{"introduced":"0"},{"fixed":"1.2.0"}]}]}]}`,
		"GO-2024-1": `{"id":"GO-2024-1","details":"Unbounded allocation\nin the parser.",
			"severity":[{"type":"CVSS_V3","score":"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H"}],
			"affected":[{"package":{"ecosystem":"PyPI","name":"some-pkg"},"ranges":[{"type":"ECOSYSTEM","events":[{"introduced":"2.0.0"},{"last_affected":"2.0.4"}]}]}]}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != ecosystem.UserAgent {
			t.Errorf("User-Agent = %q", r.Header.Get("User-Agent"))
		}
		switch {
		case r.URL.Path == "/v1/querybatch":
			batches.Add(1)
			var body struct {
				Queries []struct {
					Package struct{ Name string } `json:"package"`
					Version string                `json:"version"`
				} `json:"queries"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			var results []string
			for _, q := range body.Queries {
				switch q.Version {
				case "2.0.1":
					results = append(results, `{"vulns":[{"id":"GHSA-aaaa-bbbb-cccc"},{"id":"PYSEC-2024-9"},{"id":"GO-2024-1"}]}`)
				default:
					results = append(results, `{}`)
				}
			}
			w.Write([]byte(`{"results":[` + strings.Join(results, ",") + `]}`))
		case strings.HasPrefix(r.URL.Path, "/v1/vulns/"):
			fetches.Add(1)
			rec, ok := records[strings.TrimPrefix(r.URL.Path, "/v1/vulns/")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Write([]byte(rec))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := New(Options{API: srv.URL})
	queries := []Query{
		{Ecosystem: EcosystemPyPI, Name: "some-pkg", Version: "2.0.1"},
		{Ecosystem: EcosystemPyPI, Name: "other", Version: "1.0.0"},
	}
	got, err := c.Advisories(context.Background(), queries, semverish)
	if err != nil {
		t.Fatal(err)
	}
	if len(got[1]) != 0 {
		t.Errorf("clean package got %v", got[1])
	}
	if len(got[0]) != 2 {
		t.Fatalf("want 2 advisories (aliases merged), got %+v", got[0])
	}
	ghsa, goVuln := got[0][0], got[0][1]
	if ghsa.URL != "https://github.com/advisories/GHSA-aaaa-bbbb-cccc" || ghsa.Severity != "moderate" || ghsa.Title != "Prototype pollution" {
		t.Errorf("ghsa = %+v", ghsa)
	}
	if ghsa.Range != "<1.2.0 || >=2.0.0 <2.0.5" || ghsa.Fixed != "2.0.5" {
		t.Errorf("ghsa range %q fixed %q", ghsa.Range, ghsa.Fixed)
	}
	if goVuln.Severity != "critical" || goVuln.Title != "Unbounded allocation" || goVuln.Range != ">=2.0.0 <=2.0.4" || goVuln.Fixed != "" {
		t.Errorf("go vuln = %+v", goVuln)
	}

	// A second ask is served from the cache.
	if _, err := c.Advisories(context.Background(), queries, semverish); err != nil {
		t.Fatal(err)
	}
	if batches.Load() != 1 || fetches.Load() != 3 {
		t.Errorf("batches %d fetches %d, want 1 and 3", batches.Load(), fetches.Load())
	}
}

func TestAdvisoriesFollowsPageTokens(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/querybatch" {
			w.Write([]byte(`{"id":"` + strings.TrimPrefix(r.URL.Path, "/v1/vulns/") + `","summary":"x"}`))
			return
		}
		var body struct {
			Queries []struct {
				PageToken string `json:"page_token"`
			} `json:"queries"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		if body.Queries[0].PageToken == "" {
			w.Write([]byte(`{"results":[{"vulns":[{"id":"A"}],"next_page_token":"p2"}]}`))
			return
		}
		w.Write([]byte(`{"results":[{"vulns":[{"id":"B"}]}]}`))
	}))
	defer srv.Close()
	got, err := New(Options{API: srv.URL}).Advisories(context.Background(), []Query{{Ecosystem: EcosystemNPM, Name: "x", Version: "1.0.0"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got[0]) != 2 {
		t.Fatalf("got %+v", got[0])
	}
}

func TestCVSS3Score(t *testing.T) {
	for vector, want := range map[string]float64{
		"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H": 9.8,
		"CVSS:3.1/AV:N/AC:L/PR:N/UI:R/S:C/C:L/I:L/A:N": 6.1,
		"CVSS:3.0/AV:L/AC:H/PR:H/UI:R/S:U/C:L/I:N/A:N": 1.8,
		"CVSS:3.1/AV:N/AC:L/PR:L/UI:N/S:C/C:H/I:H/A:H": 9.9,
		"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:N/I:N/A:N": 0,
	} {
		got, ok := cvss3Score(vector)
		if !ok || got != want {
			t.Errorf("%s = %v %v, want %v", vector, got, ok, want)
		}
	}
	if _, ok := cvss3Score("CVSS:4.0/AV:N"); ok {
		t.Error("v4 vectors are not scored")
	}
}

func TestPEP503(t *testing.T) {
	if pep503("Some__Pkg.Name") != "some-pkg-name" {
		t.Error(pep503("Some__Pkg.Name"))
	}
}

func TestAdvisoriesKeepRecordsThatFailToLoad(t *testing.T) {
	var vulnCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/querybatch":
			w.Write([]byte(`{"results":[{"vulns":[{"id":"GHSA-limit"},{"id":"GHSA-broken"}]}]}`))
		case "/v1/vulns/GHSA-limit":
			if vulnCalls.Add(1) == 1 {
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			w.Write([]byte(`{"id":"GHSA-limit","summary":"Rate-limited once","database_specific":{"severity":"HIGH"}}`))
		default:
			http.Error(w, "boom", http.StatusInternalServerError)
		}
	}))
	defer srv.Close()
	got, err := New(Options{API: srv.URL}).Advisories(context.Background(), []Query{{Ecosystem: EcosystemNPM, Name: "x", Version: "1.0.0"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got[0]) != 2 {
		t.Fatalf("a record that failed to load must still be reported: %+v", got[0])
	}
	byTitle := map[string]ecosystem.Advisory{}
	for _, a := range got[0] {
		byTitle[a.Title] = a
	}
	if a := byTitle["Rate-limited once"]; a.Severity != "high" {
		t.Errorf("429 was not retried: %+v", got[0])
	}
	if a := byTitle["GHSA-broken"]; a.Severity != "unknown" || a.URL != "https://github.com/advisories/GHSA-broken" {
		t.Errorf("unloaded record = %+v", a)
	}
}

// recordedOSV serves the OSV records in testdata, recorded from api.osv.dev,
// and answers the batch query with batch.
func recordedOSV(t *testing.T, batch string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/querybatch" {
			w.Write([]byte(batch))
			return
		}
		id, ok := strings.CutPrefix(r.URL.Path, "/v1/vulns/")
		data, err := os.ReadFile(filepath.Join("testdata", id+".json"))
		if !ok || err != nil {
			http.NotFound(w, r)
			return
		}
		w.Write(data)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// atty 0.2.14 has two RustSec informational advisories: RUSTSEC-2021-0145
// (unsound), which GitHub copies as GHSA-g98v-hv3f-hcfr with a low
// severity, and RUSTSEC-2024-0375 (unmaintained). cargo audit reports both
// as warnings, not vulnerabilities.
func TestAdvisoriesReportRustSecInformationalAdvisories(t *testing.T) {
	batch, err := os.ReadFile(filepath.Join("testdata", "querybatch-atty.json"))
	if err != nil {
		t.Fatal(err)
	}
	srv := recordedOSV(t, string(batch))
	got, err := New(Options{API: srv.URL}).Advisories(context.Background(), []Query{{Ecosystem: EcosystemCargo, Name: "atty", Version: "0.2.14"}}, semverish)
	if err != nil {
		t.Fatal(err)
	}
	want := []ecosystem.Advisory{
		{ID: "GHSA-g98v-hv3f-hcfr", Aliases: []string{"RUSTSEC-2021-0145"}, Title: "atty potential unaligned read", Severity: "low",
			URL: "https://github.com/advisories/GHSA-g98v-hv3f-hcfr", Range: "<=0.2.14", Informational: "unsound"},
		{ID: "RUSTSEC-2024-0375", Aliases: []string{}, Title: "`atty` is unmaintained", Severity: "unknown",
			URL: "https://osv.dev/vulnerability/RUSTSEC-2024-0375", Range: "*", Informational: "unmaintained"},
	}
	if !reflect.DeepEqual(got[0], want) {
		t.Errorf("got  %+v\nwant %+v", got[0], want)
	}
	for _, a := range got[0] {
		if a.Vulnerability() {
			t.Errorf("%s is informational, not a vulnerability", a.ID)
		}
	}
}

// OSV leaves withdrawn records out of query answers, but a record can be
// withdrawn after the answer was cached. GHSA-m464-hj36-96vx was withdrawn
// as a duplicate of GHSA-q729-696q-g9pq.
func TestAdvisoriesSkipWithdrawnRecords(t *testing.T) {
	srv := recordedOSV(t, `{"results":[{"vulns":[{"id":"GHSA-m464-hj36-96vx"},{"id":"GHSA-q729-696q-g9pq"}]}]}`)
	got, err := New(Options{API: srv.URL}).Advisories(context.Background(), []Query{{Ecosystem: EcosystemCargo, Name: "surrealdb", Version: "3.0.0"}}, semverish)
	if err != nil {
		t.Fatal(err)
	}
	if len(got[0]) != 1 {
		t.Fatalf("want only the advisory that stands, got %+v", got[0])
	}
	a := got[0][0]
	if a.ID != "GHSA-q729-696q-g9pq" || !reflect.DeepEqual(a.Aliases, []string{"CVE-2026-63760"}) || a.Severity != "high" ||
		a.Fixed != "3.1.0" || !a.Vulnerability() {
		t.Errorf("advisory = %+v", a)
	}
}

// Records are one advisory when they share an ID or an alias, even through
// a third record, and an ID the batch names twice is reported once.
func TestAdvisoriesMergeRecordsThatShareAnyName(t *testing.T) {
	vulns := map[string]*Vuln{
		"PYSEC-1":   {ID: "PYSEC-1", Aliases: []string{"CVE-1"}},
		"GHSA-x":    {ID: "GHSA-x", Aliases: []string{"CVE-2"}, Summary: "lead"},
		"OSV-1":     {ID: "OSV-1", Aliases: []string{"CVE-1", "CVE-2"}},
		"GHSA-else": {ID: "GHSA-else", Summary: "other"},
	}
	ids := []string{"PYSEC-1", "GHSA-x", "GHSA-else", "OSV-1", "GHSA-x"}
	got := advisoriesFor(Query{Ecosystem: EcosystemPyPI, Name: "x", Version: "1"}, ids, vulns, nil)
	if len(got) != 2 {
		t.Fatalf("got %+v", got)
	}
	if got[0].ID != "GHSA-x" || !reflect.DeepEqual(got[0].Aliases, []string{"CVE-1", "CVE-2", "OSV-1", "PYSEC-1"}) {
		t.Errorf("merged = %+v", got[0])
	}
	if got[1].ID != "GHSA-else" || len(got[1].Aliases) != 0 {
		t.Errorf("other = %+v", got[1])
	}
}

// Clients of one command share their answers through its fetch.Memo: a
// version one client asked about is not asked again by another.
func TestAdvisoriesShareAnswersThroughTheMemo(t *testing.T) {
	var batches atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/querybatch" {
			w.Write([]byte(`{"id":"` + strings.TrimPrefix(r.URL.Path, "/v1/vulns/") + `","summary":"x"}`))
			return
		}
		batches.Add(1)
		var body struct {
			Queries []json.RawMessage `json:"queries"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		results := strings.TrimSuffix(strings.Repeat(`{"vulns":[{"id":"A"}]},`, len(body.Queries)), ",")
		w.Write([]byte(`{"results":[` + results + `]}`))
	}))
	defer srv.Close()
	ctx := fetch.WithMemo(context.Background(), fetch.NewMemo())
	x := Query{Ecosystem: EcosystemNPM, Name: "x", Version: "1.0.0"}
	y := Query{Ecosystem: EcosystemNPM, Name: "y", Version: "1.0.0"}
	if _, err := New(Options{API: srv.URL}).Advisories(ctx, []Query{x, y}, nil); err != nil {
		t.Fatal(err)
	}
	got, err := New(Options{API: srv.URL}).Advisories(ctx, []Query{y}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if batches.Load() != 1 || len(got[0]) != 1 || got[0][0].ID != "A" {
		t.Fatalf("%d batches, %+v", batches.Load(), got)
	}
	New(Options{API: srv.URL}).Advisories(context.Background(), []Query{y}, nil)
	if batches.Load() != 2 {
		t.Fatalf("a client without the memo did not ask")
	}
}
