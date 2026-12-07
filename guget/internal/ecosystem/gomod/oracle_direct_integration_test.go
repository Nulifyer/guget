//go:build integration

package gomod

// These tests compare guget's own lookups of modules in their repositories
// (GUGET_GO_LIST) with `go list -m -u -retracted -versions -json
// path@latest` under GOPROXY=direct, where the go command runs git.

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"

	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

// goListLatest is what `go list -m -u -retracted -versions -json
// path@latest` reports.
type goListLatest struct {
	Version, Deprecated string
	Versions            []string
}

// directLatest is the version guget takes as path@latest from what it
// looked up: the highest release that is not retracted, +incompatible ones
// only when the go command's legacy rule lets them in; then prereleases.
func directLatest(info *moduleInfo) string {
	hasCompatible := false
	for _, v := range info.versions {
		if semver.Build(v) != "+incompatible" {
			hasCompatible = true
		}
	}
	var allowed []string
	for _, v := range info.versions {
		if retracted(v, info) != nil || semver.Build(v) == "+incompatible" && hasCompatible && !info.legacy {
			continue
		}
		allowed = append(allowed, v)
	}
	best := ""
	for _, v := range allowed {
		if semver.Prerelease(v) == "" && (best == "" || semver.Compare(v, best) > 0) {
			best = v
		}
	}
	if best == "" {
		best = latestVersion(allowed)
	}
	if best == "" {
		best = latestVersion(info.versions)
	}
	return best
}

// compareDirect looks each path up with a and with the go command g in
// dir, and reports differences.
func compareDirect(t *testing.T, a *Adapter, g *goTool, dir string, extra []string, paths []string) {
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			start := time.Now()
			out, goErr := g.run(dir, extra, "list", "-m", "-u", "-retracted", "-versions", "-json", path+"@latest")
			goTime := time.Since(start)
			start = time.Now()
			info, err := a.directModule(context.Background(), path)
			gugetTime := time.Since(start)
			if goErr != nil {
				if err == nil {
					t.Errorf("go list failed (%v: %s) but guget found %v", goErr, out, info.versions)
				}
				t.Logf("both fail: go: %s; guget: %v", strings.TrimSpace(out), err)
				return
			}
			if err != nil {
				t.Fatalf("guget: %v; go list: %s", err, out)
			}
			var m goListLatest
			if err := json.Unmarshal([]byte(out), &m); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			got := []string{}
			for _, v := range info.versions {
				if !module.IsPseudoVersion(v) {
					got = append(got, v)
				}
			}
			if m.Versions == nil {
				m.Versions = []string{}
			}
			if !reflect.DeepEqual(got, m.Versions) {
				t.Errorf("versions:\nguget %v\ngo    %v", got, m.Versions)
			}
			if latest := directLatest(info); latest != m.Version {
				t.Errorf("latest: guget %s, go %s", latest, m.Version)
			}
			if info.deprecated != m.Deprecated {
				t.Errorf("deprecated: guget %q, go %q", info.deprecated, m.Deprecated)
			}
			t.Logf("%d versions, latest %s; go list %v, guget %v", len(m.Versions), m.Version, goTime.Round(time.Millisecond), gugetTime.Round(time.Millisecond))
		})
	}
}

// gitRepoBuilder makes git repositories with the real git, at fixed
// times, with no user or system configuration.
type gitRepoBuilder struct {
	t    *testing.T
	root string
	env  []string
}

type repoStep struct {
	day   int
	files map[string]string
	tags  []string // "a:" marks an annotated tag
}

func (b *gitRepoBuilder) git(dir string, when time.Time, args ...string) {
	b.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=T", "-c", "user.email=t@example.com", "-c", "init.defaultBranch=main", "-c", "tag.gpgSign=false", "-c", "commit.gpgSign=false"}, args...)...)
	cmd.Dir = dir
	date := fmt.Sprintf("@%d +0000", when.Unix())
	cmd.Env = append(append([]string{}, b.env...), "GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_DATE="+date)
	if out, err := cmd.CombinedOutput(); err != nil {
		b.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

func (b *gitRepoBuilder) repo(name string, steps ...repoStep) {
	b.t.Helper()
	dir := filepath.Join(b.root, name)
	os.MkdirAll(dir, 0o755)
	b.git(dir, day(1), "init", "-q")
	for _, s := range steps {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if e.Name() != ".git" {
				os.RemoveAll(filepath.Join(dir, e.Name()))
			}
		}
		for p, content := range s.files {
			os.MkdirAll(filepath.Join(dir, filepath.Dir(p)), 0o755)
			os.WriteFile(filepath.Join(dir, p), []byte(content), 0o644)
		}
		when := day(s.day)
		b.git(dir, when, "add", "-A")
		b.git(dir, when, "commit", "-q", "--allow-empty", "-m", fmt.Sprintf("day %d", s.day))
		for _, tag := range s.tags {
			if name, ok := strings.CutPrefix(tag, "a:"); ok {
				b.git(dir, when, "tag", "-a", "-m", "release "+name, name)
			} else {
				b.git(dir, when, "tag", tag)
			}
		}
	}
}

// connectProxy is an HTTP proxy that tunnels every CONNECT to target,
// whatever host it names.
func connectProxy(t *testing.T, target string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
			return
		}
		upstream, err := net.Dial("tcp", target)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			upstream.Close()
			return
		}
		go func() {
			io.Copy(upstream, buf)
			upstream.Close()
		}()
		io.Copy(conn, upstream)
		conn.Close()
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestOracleDirect serves git repositories over TLS as example.com with
// git http-backend, protocol version 2 and partial-clone filters on, and
// compares guget with the go command run with GOPROXY=direct.
func TestOracleDirect(t *testing.T) {
	for _, tool := range []string{"git", "go"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not installed")
		}
	}
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Skip("git --exec-path: ", err)
	}
	backend := filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend")
	home := t.TempDir()
	b := &gitRepoBuilder{t: t, root: t.TempDir(), env: []string{"HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "PATH=" + os.Getenv("PATH")}}

	gomod := func(path string, extra ...string) string {
		return "module " + path + "\n\ngo 1.21\n" + strings.Join(extra, "")
	}
	b.repo("lib",
		repoStep{1, map[string]string{"go.mod": gomod("example.com/lib"), "lib.go": "package lib\n"}, []string{"v1.0.0", "release-1", "v0.0.0-20200101000000-abcdefabcdef"}},
		repoStep{2, map[string]string{"go.mod": gomod("example.com/lib"), "lib.go": "package lib // 2\n"}, []string{"a:v1.1.0"}},
		repoStep{3, map[string]string{"go.mod": "// Deprecated: use example.com/lib2\n" + gomod("example.com/lib", "\nretract v1.1.0 // broken\n"), "lib.go": "package lib // 3\n"}, []string{"a:v1.2.0", "v1.3"}},
		repoStep{4, map[string]string{"lib.go": "package lib // 4\n"}, []string{"v2.0.0"}},
		repoStep{5, map[string]string{"go.mod": gomod("example.com/lib"), "lib.go": "package lib // 5\n"}, []string{"v1.3.0-rc.1"}},
	)
	var legacySteps []repoStep
	for i, v := range []string{"v1.0.0", "v1.1.0", "v2.0.0", "v3.0.0", "v3.1.0"} {
		legacySteps = append(legacySteps, repoStep{i + 1, map[string]string{"a.go": "package a // " + v + "\n"}, []string{v}})
	}
	legacySteps = append(legacySteps, repoStep{9, map[string]string{"go.mod": gomod("example.com/legacy/v4"), "a.go": "package a\n"}, []string{"v4.0.0"}})
	b.repo("legacy", legacySteps...)
	b.repo("moved",
		repoStep{1, map[string]string{"a.go": "package a\n"}, []string{"v1.0.0"}},
		repoStep{2, map[string]string{"go.mod": gomod("example.com/moved"), "a.go": "package a\n"}, []string{"v1.1.0"}},
		repoStep{3, map[string]string{"a.go": "package a // 3\n"}, []string{"v2.0.0"}},
	)
	b.repo("untagged", repoStep{2, map[string]string{"go.mod": gomod("example.com/untagged"), "a.go": "package a\n"}, []string{"nightly"}})
	b.repo("mono",
		repoStep{1, map[string]string{"go.mod": gomod("example.com/mono"), "sub/go.mod": gomod("example.com/mono/sub"), "sub/a.go": "package sub\n"}, []string{"sub/v1.0.0", "v1.0.0"}},
		repoStep{2, map[string]string{"go.mod": gomod("example.com/mono"), "sub/go.mod": "// Deprecated: use v2\n" + gomod("example.com/mono/sub"), "sub/a.go": "package sub\n",
			"sub/v2/go.mod": "// Deprecated: gone\n" + gomod("example.com/mono/sub/v2"), "sub/v2/a.go": "package sub\n"}, []string{"a:sub/v1.1.0", "sub/v2.0.0", "v9.0.0"}},
	)
	b.repo("major",
		repoStep{1, map[string]string{"go.mod": gomod("example.com/major"), "a.go": "package major\n"}, []string{"v1.0.0"}},
		repoStep{2, map[string]string{"go.mod": gomod("example.com/major/v2"), "a.go": "package major\n"}, []string{"v2.0.0"}},
		repoStep{3, map[string]string{"go.mod": gomod("example.com/major/v2", "\nretract v2.0.0\n"), "a.go": "package major\n"}, []string{"a:v2.1.0"}},
	)
	b.repo("plain", repoStep{1, map[string]string{"go.mod": gomod("example.com/plain.git"), "a.go": "package plain\n"}, []string{"v1.0.0", "v1.0.1"}})
	b.repo("nested", repoStep{1, map[string]string{"go/go.mod": gomod("example.com/nested"), "go/a.go": "package nested\n"}, []string{"go/v1.0.0", "go/v1.1.0", "v5.0.0"}})

	cgiEnv := []string{"GIT_PROJECT_ROOT=" + b.root, "GIT_HTTP_EXPORT_ALL=1", "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "PATH=" + os.Getenv("PATH"),
		"GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=uploadpack.allowFilter", "GIT_CONFIG_VALUE_0=true",
		"GIT_CONFIG_KEY_1=uploadpack.allowAnySHA1InWant", "GIT_CONFIG_VALUE_1=true"}
	underGit := &cgi.Handler{Path: backend, Root: "/git", Env: cgiEnv}
	atRoot := &cgi.Handler{Path: backend, Env: cgiEnv}
	metas := map[string]string{}
	for _, name := range []string{"lib", "legacy", "moved", "untagged", "mono", "major"} {
		metas["example.com/"+name] = "example.com/" + name + " git https://example.com/git/" + name
	}
	metas["example.com/nested"] = "example.com/nested git https://example.com/git/nested go"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := "example.com" + r.URL.Path
		if r.URL.Query().Get("go-get") == "1" {
			best := ""
			for p := range metas {
				if hasPathPrefix(path, p) && len(p) > len(best) {
					best = p
				}
			}
			if best == "" {
				http.NotFound(w, r)
				return
			}
			fmt.Fprintf(w, "<html><head><meta name=\"go-import\" content=\"%s\"></head><body></body></html>\n", metas[best])
			return
		}
		switch {
		case strings.HasPrefix(r.URL.Path, "/git/"):
			underGit.ServeHTTP(w, r)
		case strings.HasPrefix(r.URL.Path, "/plain/"):
			atRoot.ServeHTTP(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	certFile := filepath.Join(t.TempDir(), "cert.pem")
	os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o644)
	proxy := connectProxy(t, strings.TrimPrefix(srv.URL, "https://"))

	g := newGoTool(t, "direct")
	extra := []string{"HTTPS_PROXY=" + proxy.URL, "https_proxy=" + proxy.URL, "NO_PROXY=", "no_proxy=", "SSL_CERT_FILE=" + certFile,
		"GIT_SSL_CAINFO=" + certFile, "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1"}
	dir := writeTree(t, map[string]string{"go.mod": "module example.com/app\n\ngo 1.21\n"})

	target, _ := url.Parse(srv.URL)
	doer := doerFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "example.com" {
			t.Errorf("guget asked %s", r.URL)
		}
		r = r.Clone(r.Context())
		r.URL.Host = target.Host
		return srv.Client().Do(r)
	})
	a := New(Options{HTTP: doer, Env: envOf(map[string]string{"GOPROXY": "direct", DirectEnv: "1", "HOME": t.TempDir()}),
		OSV: osv.New(osv.Options{HTTP: failingDoer{t}})})
	gr := &gitRepo{c: a.client, url: "https://example.com/git/lib"}
	if err := gr.discover(context.Background()); err != nil || !gr.v2 || !gr.filters() {
		t.Errorf("git http-backend: protocol version 2 %v, filters %v, %v", gr.v2, gr.filters(), err)
	}
	compareDirect(t, a, g, dir, extra, []string{
		"example.com/lib", "example.com/legacy", "example.com/moved", "example.com/untagged",
		"example.com/mono/sub", "example.com/mono/sub/v2", "example.com/major", "example.com/major/v2",
		"example.com/plain.git", "example.com/nested", "example.com/none",
	})
}

// TestOracleDirectPublic compares guget with the go command on public
// modules fetched from their repositories over the network
// (GOPROXY=direct). It runs only when GUGET_GO_DIRECT_PUBLIC=1;
// GUGET_GO_DIRECT_MODULES, space-separated, overrides the modules.
func TestOracleDirectPublic(t *testing.T) {
	if os.Getenv("GUGET_GO_DIRECT_PUBLIC") != "1" {
		t.Skip("set GUGET_GO_DIRECT_PUBLIC=1 to reach public repositories")
	}
	for _, tool := range []string{"git", "go"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not installed")
		}
	}
	paths := strings.Fields(os.Getenv("GUGET_GO_DIRECT_MODULES"))
	if len(paths) == 0 {
		paths = []string{
			"github.com/google/uuid",                  // github.com, plain tags
			"golang.org/x/mod",                        // go-get meta to go.googlesource.com
			"gopkg.in/yaml.v3",                        // gopkg.in, .v3 suffix
			"github.com/go-chi/chi/v5",                // major suffix, tags at the root
			"github.com/aws/aws-sdk-go-v2/service/s3", // a module in a subdirectory
			"github.com/russross/blackfriday",         // +incompatible versions dropped (golang.org/issue/34189)
			"github.com/docker/docker",                // +incompatible versions only
		}
	}
	g := newGoTool(t, "direct")
	dir := writeTree(t, map[string]string{"go.mod": "module example.com/app\n\ngo 1.21\n"})
	a := New(Options{Env: envOf(map[string]string{"GOPROXY": "direct", DirectEnv: "1", "HOME": t.TempDir()}),
		OSV: osv.New(osv.Options{HTTP: failingDoer{t}})})
	compareDirect(t, a, g, dir, []string{"GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1"}, paths)
}
