package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/cargo"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// An informational advisory, such as RustSec's notice that atty is
// unmaintained, is listed with the package but does not make it vulnerable:
// --vulnerable leaves it out, as cargo audit reports it as a warning.
func TestInformationalAdvisoryIsListedButNotVulnerable(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("Cargo.toml", "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\natty = \"0.2\"\nregex = \"1.9\"\n")
	write("Cargo.lock", `version = 3

[[package]]
name = "app"
version = "0.1.0"
dependencies = [
 "atty",
 "regex",
]

[[package]]
name = "atty"
version = "0.2.14"
source = "registry+https://github.com/rust-lang/crates.io-index"

[[package]]
name = "regex"
version = "1.9.6"
source = "registry+https://github.com/rust-lang/crates.io-index"
`)

	index := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		line := func(name, version string) string {
			data, _ := json.Marshal(map[string]any{"name": name, "vers": version, "deps": []any{}, "cksum": "00", "yanked": false})
			return string(data) + "\n"
		}
		switch r.URL.Path {
		case "/at/ty/atty":
			w.Write([]byte(line("atty", "0.2.14")))
		case "/re/ge/regex":
			w.Write([]byte(line("regex", "1.9.6") + line("regex", "1.9.7")))
		default:
			http.NotFound(w, r)
		}
	}))
	defer index.Close()

	// atty's OSV answer and records were recorded from api.osv.dev.
	recorded := filepath.Join("internal", "ecosystem", "osv", "testdata")
	osvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/querybatch" {
			var body struct {
				Queries []struct {
					Package struct{ Name string } `json:"package"`
				} `json:"queries"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			var results []string
			for _, q := range body.Queries {
				switch q.Package.Name {
				case "atty":
					results = append(results, `{"vulns":[{"id":"GHSA-g98v-hv3f-hcfr"},{"id":"RUSTSEC-2021-0145"},{"id":"RUSTSEC-2024-0375"}]}`)
				case "regex":
					results = append(results, `{"vulns":[{"id":"GHSA-regex-0001"}]}`)
				default:
					results = append(results, `{}`)
				}
			}
			w.Write([]byte(`{"results":[` + strings.Join(results, ",") + `]}`))
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/v1/vulns/")
		if id == "GHSA-regex-0001" {
			w.Write([]byte(`{"id":"GHSA-regex-0001","summary":"Bad thing","database_specific":{"severity":"HIGH"},
				"affected":[{"package":{"ecosystem":"crates.io","name":"regex"},"ranges":[{"type":"SEMVER","events":[{"introduced":"0"},{"fixed":"1.9.7"}]}]}]}`))
			return
		}
		data, err := os.ReadFile(filepath.Join(recorded, id+".json"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Write(data)
	}))
	defer osvSrv.Close()

	home := t.TempDir()
	old := cliEcosystemAdapters
	cliEcosystemAdapters = func() []ecosystem.Adapter {
		return []ecosystem.Adapter{cargo.New(cargo.Options{
			Index: index.URL + "/", API: index.URL + "/", OSV: osv.New(osv.Options{API: osvSrv.URL}),
			Home: home, Env: func(string) string { return "" },
		})}
	}
	t.Cleanup(func() { cliEcosystemAdapters = old })

	list := func(args ...string) listDocument {
		t.Helper()
		code, stdout, stderr := runHermetic(t, append([]string{"list", "--project", root, "--ecosystem", "cargo", "--format", "json"}, args...)...)
		if code != ExitSuccess {
			t.Fatalf("list %v: code %d: %s", args, code, stderr)
		}
		var doc listDocument
		if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
			t.Fatal(err)
		}
		return doc
	}

	doc := list("--vulnerable")
	if len(doc.Packages) != 1 || doc.Packages[0].Package != "regex" {
		t.Fatalf("--vulnerable rows = %+v, want regex only", doc.Packages)
	}
	if a := doc.Packages[0].Advisories; len(a) != 1 || a[0].Informational != nil || a[0].ID == nil || *a[0].ID != "GHSA-regex-0001" {
		t.Errorf("regex advisories = %+v", a)
	}

	doc = list("--metadata")
	var atty *cliPackageRow
	for i := range doc.Packages {
		if doc.Packages[i].Package == "atty" {
			atty = &doc.Packages[i]
		}
	}
	if atty == nil {
		t.Fatalf("no atty row in %+v", doc.Packages)
	}
	if atty.Vulnerable == nil || *atty.Vulnerable {
		t.Errorf("atty vulnerable = %v, want false", atty.Vulnerable)
	}
	kinds := map[string]string{}
	for _, a := range atty.Advisories {
		if a.ID == nil || a.Informational == nil {
			t.Errorf("advisory without id or informational: %+v", a)
			continue
		}
		kinds[*a.ID] = *a.Informational
	}
	if len(atty.Advisories) != 2 || kinds["GHSA-g98v-hv3f-hcfr"] != "unsound" || kinds["RUSTSEC-2024-0375"] != "unmaintained" {
		t.Errorf("atty advisories = %v", kinds)
	}
	if a := atty.Advisories[0]; len(a.Aliases) != 1 || a.Aliases[0] != "RUSTSEC-2021-0145" {
		t.Errorf("aliases = %v", a.Aliases)
	}
}

// The TUI shows an informational advisory under Warnings, labelled by its
// kind, and does not mark the row vulnerable for it.
func TestInformationalAdvisoryRowIsNotVulnerableInTheTUI(t *testing.T) {
	adapter := &resolvedAdapter{versioningAdapter: versioningAdapter{v: npm.Versioning{}}}
	p := &ecoProject{adapter: adapter, project: ecosystem.Project{
		Ecosystem: ecosystem.NPM, Name: "app", Manifest: "/w/package.json",
		Dependencies: []ecosystem.Dependency{behindDependency("atty", "0.2.14", "0.2.14")},
	}}
	p.assessments = []ecosystem.Assessment{{Versions: npmVersions("0.2.14"), Advisories: []ecosystem.Advisory{{
		ID: "RUSTSEC-2024-0375", Aliases: []string{}, Title: "`atty` is unmaintained", Severity: "unknown",
		URL: "https://osv.dev/vulnerability/RUSTSEC-2024-0375", Range: "*", Informational: "unmaintained",
	}}}}
	row := newEcoPackageRow(p, 0)
	if row.eco.Vulnerable() || row.statusIcon() == "▲" {
		t.Errorf("vulnerable %v, icon %q; an unmaintained notice is not a vulnerability", row.eco.Vulnerable(), row.statusIcon())
	}
	m, _ := newMixedEcosystemApp(t)
	m.ctx.Width, m.ctx.Height = 140, 40
	m.relayout()
	detail := text.Strip(m.renderEcoDetail(row))
	if strings.Contains(detail, "Vulnerabilities") || !strings.Contains(detail, "Warnings in 0.2.14") ||
		!strings.Contains(detail, "unmaintained RUSTSEC-2024-0375") {
		t.Errorf("detail:\n%s", detail)
	}
}
