package npm

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
	"github.com/nulifyer/guget/internal/updates"
)

// enginesRegistry serves testdata/packuments/engines-lib.json for every
// package document and answers the bulk advisory endpoint with nothing.
func enginesRegistry(t *testing.T) *httptest.Server {
	t.Helper()
	doc, err := os.ReadFile(filepath.Join("testdata", "packuments", "engines-lib.json"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			io.WriteString(w, `{}`)
			return
		}
		w.Write(doc)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// compatSummary writes versions as "2.0.0(x) 1.1.0(ok) 1.0.1": x for
// incompatible, ok for compatible, nothing for unknown.
func compatSummary(versions []ecosystem.PublishedVersion) string {
	var parts []string
	for _, v := range versions {
		switch v.Compat {
		case ecosystem.Incompatible:
			parts = append(parts, v.Version+"(x)")
		case ecosystem.Compatible:
			parts = append(parts, v.Version+"(ok)")
		default:
			parts = append(parts, v.Version)
		}
	}
	return strings.Join(parts, " ")
}

// A project's engines.node makes a version whose own engines.node does
// not allow the oldest Node.js the project declares incompatible: u passes
// it over, it stays the latest stable, and the version says why. A project with no
// engines.node, or one that allows every Node.js, checks nothing.
func TestEnginesNodeJudgesVersions(t *testing.T) {
	registry := enginesRegistry(t)
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"node18/package.json": `{"name":"node18","engines":{"node":">=18"},"dependencies":{"engines-lib":"^1.0.0"}}`,
		"any/package.json":    `{"name":"any","engines":{"node":"*"},"dependencies":{"engines-lib":"^1.0.0"}}`,
		"plain/package.json":  `{"name":"plain","dependencies":{"engines-lib":"^1.0.0"}}`,
	})
	a := New(Options{Home: t.TempDir(), Env: envMap(map[string]string{"npm_config_registry": registry.URL}), OSV: osv.New(osv.Options{API: "http://127.0.0.1:1"})})
	projects := loadDir(t, a, root)
	node18, anyNode, plain := projects["node18/package.json"], projects["any/package.json"], projects["plain/package.json"]
	if !slices.Equal(node18.Platforms, []string{"node >=18"}) || !slices.Equal(anyNode.Platforms, []string{"node *"}) || len(plain.Platforms) != 0 {
		t.Errorf("Platforms = %q, %q, %q", node18.Platforms, anyNode.Platforms, plain.Platforms)
	}
	results := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{node18, anyNode, plain})

	got := results[0][0]
	if s := compatSummary(got.Versions); s != "2.0.0(x) 1.3.0-beta.1(x) 1.2.0(x) 1.1.0(ok) 1.0.1 1.0.0(ok)" {
		t.Errorf("node18 Versions = %s", s)
	}
	if got.Versions[0].Reason != "2.0.0 needs Node.js >=20, but this project's engines.node (>=18) includes 18.0.0." {
		t.Errorf("reason = %q", got.Versions[0].Reason)
	}
	// npm installs them with an EBADENGINE warning, so an installed one
	// stays usable.
	for _, v := range got.Versions {
		if v.WarnOnly != (v.Compat == ecosystem.Incompatible) {
			t.Errorf("%s: compat %s, WarnOnly %v", v.Version, v.Compat, v.WarnOnly)
		}
	}
	in := updates.Input{
		V: Versioning{}, Versions: got.Versions, Recommended: got.Recommended,
		Floors: []updates.Floor{{Version: "1.0.0", Spec: "^1.0.0"}},
	}
	u, latest := updates.Choose(in, updates.CompatibleStable), updates.Choose(in, updates.Stable)
	if u.Update != "1.1.0" || latest.LatestUpdate != "2.0.0" || latest.LatestCompat != ecosystem.Incompatible || u.Skipped != "2.0.0" {
		t.Errorf("u %q, a %q (%s), skipped %q", u.Update, latest.LatestUpdate, latest.LatestCompat, u.Skipped)
	}

	for i, name := range []string{"any", "plain"} {
		r := results[i+1][0]
		if s := compatSummary(r.Versions); s != "2.0.0 1.3.0-beta.1 1.2.0 1.1.0 1.0.1 1.0.0" {
			t.Errorf("%s Versions = %s", name, s)
		}
		in.Versions = r.Versions
		if u := updates.Choose(in, updates.CompatibleStable); u.Update != "1.2.0" {
			t.Errorf("%s: u = %q, want 1.2.0", name, u.Update)
		}
	}
	if len(results[1][0].Versions) == 0 || &results[1][0].Versions[0] != &results[2][0].Versions[0] {
		t.Error("projects that check nothing do not share one list")
	}

	// v lists the same marks.
	info, err := a.Package(context.Background(), node18, "engines-lib")
	if err != nil {
		t.Fatal(err)
	}
	if s := compatSummary(info.Versions); s != "2.0.0(x) 1.3.0-beta.1(x) 1.2.0(x) 1.1.0(ok) 1.0.1 1.0.0(ok)" {
		t.Errorf("Package versions = %s", s)
	}
}

func TestNodeEngine(t *testing.T) {
	for raw, want := range map[string]string{
		`{"node":">=18"}`:            ">=18",
		`{"node":" ^20 ","npm":"9"}`: "^20",
		`{"npm":">=9"}`:              "",
		`["node >= 4"]`:              "",
		`{"node":18}`:                "",
		`"node"`:                     "",
		``:                           "",
	} {
		if got := nodeEngine([]byte(raw)); got != want {
			t.Errorf("nodeEngine(%s) = %q, want %q", raw, got, want)
		}
	}
}
