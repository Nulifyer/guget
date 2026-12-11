package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/gomod"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

// The real Go adapter in the real App, behind a proxy whose module has two
// newer majors: the note shows /v2 while the proxy holds /v3, then /v3.
// The UI writes the row while Followups still runs; run with -race, this
// fails if the two share the answers.
func TestGoFollowupsReachTheRowsInTurn(t *testing.T) {
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		latest := func(v string) {
			json.NewEncoder(w).Encode(map[string]string{"Version": v, "Time": "2024-01-01T00:00:00Z"})
		}
		switch strings.TrimPrefix(r.URL.Path, "/") {
		case "github.com/acme/lib/@v/list":
			w.Write([]byte("v1.0.0\nv1.1.0\n"))
		case "github.com/acme/lib/@latest":
			latest("v1.1.0")
		case "github.com/acme/lib/v2/@latest":
			latest("v2.3.1")
		case "github.com/acme/lib/v3/@latest":
			time.Sleep(300 * time.Millisecond) // the UI shows /v2 meanwhile
			latest("v3.0.0")
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	t.Cleanup(proxy.Close)
	osvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Queries []json.RawMessage `json:"queries"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		w.Write([]byte(`{"results":[` + strings.TrimSuffix(strings.Repeat("{},", len(body.Queries)), ",") + `]}`))
	}))
	t.Cleanup(osvSrv.Close)

	m, messages, project := newActionTestApp(t, "")
	root := filepath.Dir(project)
	manifest := filepath.Join(root, "svc", "go.mod")
	mustWriteFile(t, manifest, "module example.com/svc\n\ngo 1.22\n\nrequire github.com/acme/lib v1.0.0\n")
	old := time.Now().Add(-time.Minute)
	if err := os.Chtimes(manifest, old, old); err != nil {
		t.Fatal(err)
	}
	adapter := gomod.New(gomod.Options{Proxy: proxy.URL, Env: func(string) string { return "" },
		OSV: osv.New(osv.Options{HTTP: osvSrv.Client(), API: osvSrv.URL})})
	replaced := false
	for i, a := range m.eco.adapters {
		if a.ID() == ecosystem.Go {
			m.eco.adapters[i] = adapter
			replaced = true
		}
	}
	if !replaced {
		t.Fatal("no Go adapter")
	}
	successor := func() string {
		for _, p := range m.eco.projects {
			if p.project.Ecosystem == ecosystem.Go && len(p.assessments) == 1 {
				return p.assessments[0].Successor
			}
		}
		return ""
	}
	m.HandleEvent(reloadRequestedMsg{reason: "disk changes detected"})
	deadline := time.After(20 * time.Second)
	var seen []string
	for successor() != "github.com/acme/lib/v3 v3.0.0" {
		select {
		case e := <-messages:
			m.HandleEvent(e)
			if s := successor(); s != "" && (len(seen) == 0 || seen[len(seen)-1] != s) {
				seen = append(seen, s)
			}
		case <-time.After(5 * time.Millisecond):
		case <-deadline:
			t.Fatalf("successor %q; shown in turn %v", successor(), seen)
		}
	}
	if len(seen) != 2 || seen[0] != "github.com/acme/lib/v2 v2.3.1" {
		t.Errorf("shown in turn %v, want /v2 then /v3", seen)
	}
}
