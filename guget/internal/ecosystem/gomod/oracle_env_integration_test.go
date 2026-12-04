//go:build integration

package gomod

// These tests compare guget's reading of GOPROXY lists, GOAUTH, and the
// versions updates.Choose picks from its assessments (with their go-line
// compatibility) with the real go command. They skip when go
// is not on PATH.

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"go/version"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/semver"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
	"github.com/nulifyer/guget/internal/updates"
)

// TestOracleProxyWalk compares, for several GOPROXY lists, whether the go
// command and guget find a module and which versions they list: a 404 falls
// through a comma, a 403 only through a pipe, and off ends the list.
func TestOracleProxyWalk(t *testing.T) {
	mod := func(path string) map[string]oracleVersion {
		return map[string]oracleVersion{
			"v1.0.0": ov(1, map[string]string{"go.mod": goMod(path, "1.21"), "p.go": goSource("p")}),
			"v1.1.0": ov(2, map[string]string{"go.mod": goMod(path, "1.21"), "p.go": goSource("p")}),
		}
	}
	onlyA := newOracleProxy(t, map[string]map[string]oracleVersion{"example.com/a": mod("example.com/a")})
	both := newOracleProxy(t, map[string]map[string]oracleVersion{"example.com/a": mod("example.com/a"), "example.com/b": mod("example.com/b")})
	forbidden := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }))
	t.Cleanup(forbidden.Close)
	g := newGoTool(t, both.URL)
	dir := writeTree(t, map[string]string{"go.mod": goMod("example.com/app", "1.21")})

	for _, goproxy := range []string{
		onlyA.URL + "," + both.URL,
		forbidden.URL + "," + both.URL,
		forbidden.URL + "|" + both.URL,
		onlyA.URL + ",off," + both.URL,
		onlyA.URL + "|" + forbidden.URL + "," + both.URL,
		onlyA.URL + "," + forbidden.URL + "|" + both.URL,
	} {
		t.Run(strings.NewReplacer(onlyA.URL, "A", both.URL, "B", forbidden.URL, "F").Replace(goproxy), func(t *testing.T) {
			out, goErr := g.run(dir, []string{"GOPROXY=" + goproxy, "GOFLAGS=-modcacherw", "GOMODCACHE=" + t.TempDir()},
				"list", "-m", "-versions", "-f", "{{range .Versions}}{{.}} {{end}}", "example.com/b@latest")
			a := New(Options{HTTP: both.Client(), Env: envOf(map[string]string{"GOPROXY": goproxy}),
				OSV: osv.New(osv.Options{HTTP: failingDoer{t}})})
			info, err := a.Package(context.Background(), ecosystem.Project{Manifest: filepath.Join(dir, "go.mod")}, "example.com/b")
			t.Logf("go: %v %s; guget: %v %v", goErr, strings.TrimSpace(out), info.Versions, err)
			if (goErr == nil) != (err == nil) {
				t.Fatalf("go list error %v, guget error %v", goErr, err)
			}
			if goErr != nil {
				return
			}
			var got []string
			for i := len(info.Versions) - 1; i >= 0; i-- {
				got = append(got, info.Versions[i].Version)
			}
			if want := strings.Fields(out); !reflect.DeepEqual(got, want) {
				t.Errorf("versions: guget %v, go %v", got, want)
			}
		})
	}
}

// offer is what updates.Choose offers dep from its assessment under the
// default policy, as the TUI and CLI compute it.
func offer(dep ecosystem.Dependency, r ecosystem.Assessment) updates.Offer {
	return updates.Choose(updates.Input{
		V:           Versioning{},
		Versions:    r.Versions,
		Floors:      []updates.Floor{{Version: dep.Resolved, Spec: dep.EffectiveSpec, Pinned: dep.Pinned}},
		Recommended: r.Recommended,
	}, updates.CompatibleStable)
}

// TestOracleCompatibleUpdate checks u's target against `go get`: Choose
// over the assessment's Versions, whose Compat follows each version's go
// line, offers the newest version after which the project's go line stays
// within its go or toolchain line, whichever is newer.
func TestOracleCompatibleUpdate(t *testing.T) {
	path := "example.com/gov"
	at := func(day int, goLine string) oracleVersion {
		return ov(day, map[string]string{"go.mod": goMod(path, goLine), "p.go": goSource("p")})
	}
	srv := newOracleProxy(t, map[string]map[string]oracleVersion{path: {
		"v1.0.0": at(1, "1.19"),
		"v1.1.0": at(2, "1.20"),
		"v1.2.0": at(3, "1.21.0"),
		"v1.3.0": at(4, "1.22"),
	}})
	g := newGoTool(t, srv.URL)
	a := New(Options{HTTP: srv.Client(), Proxy: srv.URL, Env: envOf(map[string]string{}),
		OSV: osv.New(osv.Options{HTTP: failingDoer{t}})})
	for _, header := range []string{"go 1.20\n", "go 1.21\n", "go 1.21.0\n", "go 1.20\n\ntoolchain go1.21.5\n"} {
		t.Run(strings.ReplaceAll(strings.TrimSpace(header), "\n", " "), func(t *testing.T) {
			gomod := "module example.com/app\n\n" + header + "\nrequire " + path + " v1.0.0\n"
			dir := writeTree(t, map[string]string{"go.mod": gomod, "main.go": goSource("app", path)})
			f, err := modfile.Parse("go.mod", []byte(gomod), nil)
			if err != nil {
				t.Fatal(err)
			}
			limit := "go" + f.Go.Version
			if f.Toolchain != nil && version.Compare(f.Toolchain.Name, limit) > 0 {
				limit = f.Toolchain.Name
			}
			want := "v1.0.0"
			for _, v := range []string{"v1.1.0", "v1.2.0", "v1.3.0"} {
				work := copyDir(t, dir)
				if out, err := g.run(work, []string{"GOFLAGS=-mod=mod -modcacherw"}, "get", path+"@"+v); err != nil {
					t.Fatalf("go get %s: %v\n%s", v, err, out)
				}
				after, err := modfile.Parse("go.mod", []byte(readFile(t, filepath.Join(work, "go.mod"))), nil)
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("go get %s: go %s", v, after.Go.Version)
				if version.Compare("go"+after.Go.Version, limit) <= 0 && semver.Compare(v, want) > 0 {
					want = v
				}
			}
			projects, _ := a.Load(dir, []string{filepath.Join(dir, "go.mod")})
			got := ecosystem.AssessAll(context.Background(), a, projects)[0][0]
			o := offer(projects[0].Dependencies[0], got)
			if got.Err != "" || o.Candidate != want || o.Latest != "v1.3.0" {
				t.Errorf("chosen %s, latest %s (%s); go get keeps the go line within %s up to %s", o.Candidate, o.Latest, got.Err, limit, want)
			}
		})
	}
}

// TestOracleGoList runs the GUGET_GO_LIST fallback against the real go
// command: guget's own GOPROXY says direct, while the go command it runs
// reaches the oracle proxy, as it would reach a private repository with the
// user's credentials.
func TestOracleGoList(t *testing.T) {
	srv := newOracleProxy(t, oracleModules())
	g := newGoTool(t, srv.URL)
	a := New(Options{HTTP: failingDoer{t}, Env: envOf(map[string]string{"GOPROXY": "direct", GoListEnv: "1"}),
		OSV: osv.New(osv.Options{HTTP: failingDoer{t}}),
		Run: func(ctx context.Context, c ecosystem.Command) ([]byte, error) {
			out, err := g.run(c.Dir, c.Env, c.Argv[1:]...)
			if err != nil {
				return nil, fmt.Errorf("%v: %s", err, out)
			}
			return []byte(out), nil
		}})
	dir := writeTree(t, map[string]string{"go.mod": goMod("example.com/app", "1.21", "example.com/lib v1.1.0", "example.com/deprecated v1.0.0"), "main.go": goSource("app")})
	projects, _ := a.Load(dir, []string{filepath.Join(dir, "go.mod")})
	if len(projects) != 1 || len(projects[0].Dependencies) != 2 {
		t.Fatalf("Load: %+v", projects)
	}
	res := ecosystem.AssessAll(context.Background(), a, projects)[0]
	for i, dep := range projects[0].Dependencies {
		t.Logf("%s: %+v", dep.Name, res[i])
		var m struct {
			Version    string
			Versions   []string
			Update     *struct{ Version string }
			Deprecated string
		}
		out, err := g.run(dir, nil, "list", "-m", "-u", "-versions", "-json", dep.Name)
		if err != nil {
			t.Fatalf("go list: %v\n%s", err, out)
		}
		if err := json.Unmarshal([]byte(out), &m); err != nil {
			t.Fatal(err)
		}
		want := m.Version
		if m.Update != nil {
			want = m.Update.Version
		}
		latest := offer(dep, res[i]).LatestUpdate
		if latest == "" {
			latest = dep.Resolved
		}
		if r := res[i]; r.Err != "" || latest != want || r.Deprecated != m.Deprecated || r.Source != "go list" {
			t.Errorf("%s: latest %s, %+v; go list -u says %s, deprecated %q", dep.Name, latest, r, want, m.Deprecated)
		}
		info, err := a.Package(context.Background(), projects[0], dep.Name)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for i := len(info.Versions) - 1; i >= 0; i-- {
			got = append(got, info.Versions[i].Version)
		}
		if !reflect.DeepEqual(got, m.Versions) {
			t.Errorf("%s versions: guget %v, go list %v", dep.Name, got, m.Versions)
		}
	}
}

// TestOracleGoAuth compares how the go command and guget authenticate to an
// https proxy: .netrc entries matched by host and port, a GOAUTH command's
// headers, and GOAUTH=off.
func TestOracleGoAuth(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the GOAUTH command here is a shell script")
	}
	content := newOracleProxy(t, map[string]map[string]oracleVersion{"example.com/b": {
		"v1.0.0": ov(1, map[string]string{"go.mod": goMod("example.com/b", "1.21"), "p.go": goSource("p")}),
	}})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, pass, ok := r.BasicAuth(); !(ok && user == "alice" && pass == "pw") && r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		content.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	tmp := t.TempDir()
	certFile := filepath.Join(tmp, "cert.pem")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o644); err != nil {
		t.Fatal(err)
	}
	hostPort := strings.TrimPrefix(srv.URL, "https://")
	hostname, _, _ := strings.Cut(hostPort, ":")
	script := filepath.Join(tmp, "auth.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf '"+srv.URL+"/\\n\\nAuthorization: Bearer tok\\n\\n'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	g := newGoTool(t, srv.URL)
	dir := writeTree(t, map[string]string{"go.mod": goMod("example.com/app", "1.21")})
	for _, tt := range []struct{ name, netrc, goauth string }{
		{"netrc host and port", "machine " + hostPort + " login alice password pw\n", ""},
		{"netrc host only", "machine " + hostname + " login alice password pw\n", ""},
		{"netrc without password", "machine " + hostPort + " login alice\n", ""},
		{"GOAUTH=off", "machine " + hostPort + " login alice password pw\n", "off"},
		{"GOAUTH command", "", script},
		{"GOAUTH command before netrc", "machine " + hostPort + " login alice password wrong\n", script + ";netrc"},
		{"netrc before GOAUTH command", "machine " + hostPort + " login alice password wrong\n", "netrc;" + script},
	} {
		t.Run(tt.name, func(t *testing.T) {
			netrc := filepath.Join(t.TempDir(), "netrc")
			if err := os.WriteFile(netrc, []byte(tt.netrc), 0o600); err != nil {
				t.Fatal(err)
			}
			out, goErr := g.run(dir, []string{"NETRC=" + netrc, "GOAUTH=" + tt.goauth, "SSL_CERT_FILE=" + certFile,
				"GOMODCACHE=" + t.TempDir(), "GOFLAGS=-modcacherw"}, "list", "-m", "example.com/b@latest")
			a := New(Options{HTTP: srv.Client(), Proxy: srv.URL, Env: envOf(map[string]string{"NETRC": netrc, "GOAUTH": tt.goauth}),
				OSV: osv.New(osv.Options{HTTP: failingDoer{t}})})
			_, err := a.Package(context.Background(), ecosystem.Project{Manifest: filepath.Join(dir, "go.mod")}, "example.com/b")
			t.Logf("go: %v %s; guget: %v", goErr, strings.TrimSpace(out), err)
			if (goErr == nil) != (err == nil) {
				t.Errorf("go list error %v, guget error %v", goErr, err)
			}
		})
	}
}
