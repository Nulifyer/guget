package osv

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// affectingServer answers v1/query with pages in turn, and records each
// request's body. Any other path is an error.
func affectingServer(t *testing.T, pages ...string) (*Client, *[]string) {
	t.Helper()
	asked := new([]string)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path != "/v1/query" || len(*asked) >= len(pages) {
			t.Errorf("unexpected request %s %s", r.URL.Path, body)
			http.NotFound(w, r)
			return
		}
		*asked = append(*asked, string(body))
		io.WriteString(w, pages[len(*asked)-1])
	}))
	t.Cleanup(srv.Close)
	return New(Options{API: srv.URL}), asked
}

// ids names the advisories of each version, joined by commas.
func ids(found [][]ecosystem.Advisory) []string {
	out := make([]string, len(found))
	for i, list := range found {
		var names []string
		for _, a := range list {
			names = append(names, a.ID)
		}
		out[i] = strings.Join(names, ",")
	}
	return out
}

func affectedRecord(id, extra, affected string) string {
	return `{"id":"` + id + `"` + extra + `,"affected":[{"package":{"ecosystem":"PyPI","name":"Some_Pkg"},` + affected + `}]}`
}

func TestAffectingJudgesEveryVersionFromOneRequest(t *testing.T) {
	ranged := func(events string) string { return `"ranges":[{"type":"ECOSYSTEM","events":[` + events + `]}]` }
	c, asked := affectingServer(t, `{"vulns":[`+strings.Join([]string{
		// Its events are out of order.
		affectedRecord("GHSA-1", `,"aliases":["CVE-1"],"database_specific":{"severity":"HIGH"}`,
			ranged(`{"introduced":"0"},{"introduced":"3.0.0"},{"fixed":"1.2.0"},{"fixed":"3.1.0"}`)),
		affectedRecord("PYSEC-1", `,"aliases":["CVE-1"]`, ranged(`{"introduced":"0"},{"fixed":"1.2.0"}`)),
		affectedRecord("GHSA-2", ``, ranged(`{"introduced":"2.0.0"},{"last_affected":"2.0.4"}`)),
		affectedRecord("GHSA-3", ``, `"versions":["4.0.0"]`),
		affectedRecord("GHSA-4", `,"withdrawn":"2024-01-01T00:00:00Z"`, ranged(`{"introduced":"0"}`)),
		affectedRecord("GHSA-5", ``, `"ranges":[{"type":"GIT","events":[{"introduced":"0"}]}]`),
		`{"id":"GHSA-6","affected":[{"package":{"ecosystem":"PyPI","name":"another"},` + ranged(`{"introduced":"0"}`) + `}]}`,
	}, ",")+`]}`)
	versions := []string{"4.0.0", "3.1.0", "3.0.5", "2.0.5", "2.0.4", "1.2.0", "1.1.9"}
	want := []string{"GHSA-3", "", "GHSA-1", "", "GHSA-2", "", "GHSA-1"}
	for range 2 {
		found, err := c.Affecting(context.Background(), EcosystemPyPI, "some-pkg", versions, semverish)
		if err != nil {
			t.Fatal(err)
		}
		if got := ids(found); !slices.Equal(got, want) {
			t.Errorf("advisories %q, want %q", got, want)
		}
		if a := found[6][0]; a.Fixed != "1.2.0" || a.Severity != "high" || !slices.Equal(a.Aliases, []string{"CVE-1", "PYSEC-1"}) {
			t.Errorf("GHSA-1 for 1.1.9: %+v", a)
		}
	}
	// The second time is from memory, and no version is sent.
	if len(*asked) != 1 || strings.Contains((*asked)[0], "version") || !strings.Contains((*asked)[0], `"name":"some-pkg"`) {
		t.Errorf("asked %q", *asked)
	}
}

func TestAffectingReadsEveryPageUpToALimit(t *testing.T) {
	page := func(id, next string) string {
		return `{"vulns":[` + affectedRecord(id, ``, `"versions":["1.0.0"]`) + `],"next_page_token":"` + next + `"}`
	}
	c, asked := affectingServer(t, page("GHSA-1", "two"), page("GHSA-2", ""))
	found, err := c.Affecting(context.Background(), EcosystemPyPI, "some-pkg", []string{"1.0.0"}, semverish)
	if err != nil || ids(found)[0] != "GHSA-1,GHSA-2" {
		t.Errorf("found %q, %v", ids(found), err)
	}
	var second struct {
		PageToken string `json:"page_token"`
	}
	if json.Unmarshal([]byte((*asked)[1]), &second); second.PageToken != "two" {
		t.Errorf("second request %q", (*asked)[1])
	}

	c, asked = affectingServer(t, slices.Repeat([]string{page("GHSA-1", "more")}, maxQueryPages+1)...)
	if _, err := c.Affecting(context.Background(), EcosystemPyPI, "some-pkg", []string{"1.0.0"}, semverish); err == nil {
		t.Error("an answer that never ends counts as whole")
	}
	if len(*asked) != maxQueryPages {
		t.Errorf("%d requests, want %d", len(*asked), maxQueryPages)
	}
}

// An informational advisory does not make a version vulnerable.
func TestAffectingInformationalMarksNothing(t *testing.T) {
	c, _ := affectingServer(t, `{"vulns":[{"id":"RUSTSEC-1","affected":[{"package":{"ecosystem":"crates.io","name":"old"},
		"ranges":[{"type":"SEMVER","events":[{"introduced":"0.0.0-0"}]}],"database_specific":{"informational":"unmaintained"}}]}]}`)
	found, err := c.Affecting(context.Background(), EcosystemCargo, "old", []string{"1.0.0"}, semverish)
	if err != nil || len(found[0]) != 1 || found[0][0].Informational != "unmaintained" {
		t.Fatalf("found %+v, %v", found, err)
	}
	if marked := ecosystem.WithAdvisories([]ecosystem.PublishedVersion{{Version: "1.0.0"}}, found); len(marked[0].Advisories) != 0 {
		t.Errorf("marked %+v", marked)
	}
}
