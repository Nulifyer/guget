package gomod

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

func day(n int) time.Time { return time.Date(2024, 1, n, 3, 4, 5, 0, time.UTC) }

// directHost is a host with the modules TestDirect* look up:
//
//   - corp.example/lib: go-get meta to a git repository; a deprecation and
//     a retraction in its latest go.mod; tags guget must leave out.
//   - corp.example/legacy: no go.mod until v4, so v2 and v3 are
//     +incompatible versions and @latest prefers them.
//   - corp.example/moved: v1.1.0 has a go.mod, so v2.0.0 is not offered.
//   - corp.example/untagged: no tags; its version is HEAD's pseudo-version.
//   - corp.example/mono/sub and corp.example/mono/sub/v2: modules in a
//     subdirectory of corp.example/mono's repository, v2 in sub/v2.
//   - corp.example/google/sub: mono's repository on a server that leaves
//     out a tree asked for with filter tree:0, as go.googlesource.com does.
//   - github.com/acme/tool: a host the go command knows; no go-get page.
//   - corp.example/old: lib's repository on a server speaking protocol
//     version 0 without filters.
//   - corp.example/strict: lib's repository on a server that filters with
//     blob:none only and will not send a blob by its hash.
//   - corp.example/proxied: go-get meta naming a module proxy ("mod").
//   - corp.example/hgmod: a Mercurial repository.
//   - corp.example/liar/x: a go-get meta whose prefix's own page disagrees.
func directHost(t *testing.T) *gitHost {
	h := newGitHost(t)

	lib := newFakeGit()
	c1 := lib.commit(map[string]string{"go.mod": "module corp.example/lib\n", "lib.go": "package lib\n"}, day(1))
	c2 := lib.commit(map[string]string{"go.mod": "module corp.example/lib\n", "lib.go": "package lib // 2\n"}, day(2))
	c3 := lib.commit(map[string]string{"go.mod": "// Deprecated: use corp.example/lib2\nmodule corp.example/lib\n\nretract v1.1.0 // broken\n", "lib.go": "package lib // 3\n"}, day(3))
	c4 := lib.commit(map[string]string{"lib.go": "package lib // 4\n"}, day(4))
	lib.tag("v1.0.0", c1, false)
	lib.tag("v1.1.0", c2, true)
	lib.tag("v1.2.0", c3, true)
	lib.tag("v2.0.0", c4, false) // no go.mod, but v1.2.0 has one
	lib.tag("v1.3", c3, false)   // not canonical
	lib.tag("release-1", c1, false)
	lib.tag("v0.0.0-20200101000000-abcdefabcdef", c1, false) // looks like a pseudo-version
	lib.refs["HEAD"] = c3
	lib.refs["refs/heads/main"] = c3
	h.repos["corp.example/git/lib"] = lib
	h.metas["corp.example/lib"] = "corp.example/lib git https://corp.example/git/lib"

	old := newFakeGit()
	old.objects, old.refs, old.v0, old.noFilter = lib.objects, lib.refs, true, true
	h.repos["corp.example/git/old"] = old
	h.metas["corp.example/old"] = "corp.example/old git https://corp.example/git/old"

	strict := newFakeGit()
	strict.objects, strict.refs, strict.noBlobWant, strict.blobNoneOnly = lib.objects, lib.refs, true, true
	h.repos["corp.example/git/strict"] = strict
	h.metas["corp.example/strict"] = "corp.example/strict git https://corp.example/git/strict"

	legacy := newFakeGit()
	for i, v := range []string{"v1.0.0", "v1.1.0", "v2.0.0", "v3.0.0", "v3.1.0"} {
		legacy.tag(v, legacy.commit(map[string]string{"a.go": "package a // " + v}, day(i+1)), false)
	}
	legacy.tag("v4.0.0", legacy.commit(map[string]string{"go.mod": "module corp.example/legacy/v4\n"}, day(9)), false)
	h.repos["corp.example/git/legacy"] = legacy
	h.metas["corp.example/legacy"] = "corp.example/legacy git https://corp.example/git/legacy"

	moved := newFakeGit()
	moved.tag("v1.0.0", moved.commit(map[string]string{"a.go": "package a"}, day(1)), false)
	moved.tag("v1.1.0", moved.commit(map[string]string{"go.mod": "module corp.example/moved\n"}, day(2)), false)
	moved.tag("v2.0.0", moved.commit(map[string]string{"a.go": "package a // 2"}, day(3)), false)
	h.repos["corp.example/git/moved"] = moved
	h.metas["corp.example/moved"] = "corp.example/moved git https://corp.example/git/moved"

	untagged := newFakeGit()
	untagged.refs["HEAD"] = untagged.commit(map[string]string{"go.mod": "module corp.example/untagged\n"}, day(2))
	untagged.tag("nightly", untagged.refs["HEAD"], false)
	h.repos["corp.example/git/untagged"] = untagged
	h.metas["corp.example/untagged"] = "corp.example/untagged git https://corp.example/git/untagged"

	mono := newFakeGit()
	m1 := mono.commit(map[string]string{"go.mod": "module corp.example/mono\n", "sub/go.mod": "module corp.example/mono/sub\n"}, day(1))
	m2 := mono.commit(map[string]string{"go.mod": "module corp.example/mono\n", "sub/go.mod": "// Deprecated: use v2\nmodule corp.example/mono/sub\n",
		"sub/v2/go.mod": "// Deprecated: gone\nmodule corp.example/mono/sub/v2\n"}, day(2))
	mono.tag("sub/v1.0.0", m1, false)
	mono.tag("sub/v1.1.0", m2, true)
	mono.tag("sub/v2.0.0", m2, false)
	mono.tag("v9.0.0", m2, false) // the root module's
	h.repos["corp.example/git/mono"] = mono
	h.metas["corp.example/mono"] = "corp.example/mono git https://corp.example/git/mono"

	google := newFakeGit()
	google.objects, google.refs, google.dropTreeWants = mono.objects, mono.refs, true
	h.repos["corp.example/git/google"] = google
	h.metas["corp.example/google"] = "corp.example/google git https://corp.example/git/google"

	tool := newFakeGit()
	tool.tag("v1.0.0", tool.commit(map[string]string{"go.mod": "module github.com/acme/tool\n"}, day(1)), true)
	h.repos["github.com/acme/tool"] = tool

	h.metas["corp.example/proxied"] = "corp.example/proxied mod https://corp.example/modproxy"
	h.files["corp.example/modproxy"] = map[string]string{
		"corp.example/proxied/@v/list":       "v1.0.0\nv1.1.0\n",
		"corp.example/proxied/@v/v1.1.0.mod": "module corp.example/proxied\n",
	}
	h.metas["corp.example/hgmod"] = "corp.example/hgmod hg https://corp.example/hg/hgmod"
	h.metas["corp.example/liar/x"] = "corp.example/liar git https://corp.example/git/lib"
	h.metas["corp.example/liar"] = "corp.example/liar git https://corp.example/git/other"
	return h
}

func directAdapter(h *gitHost, env map[string]string) *Adapter {
	if env == nil {
		env = map[string]string{}
	}
	if env["GOPRIVATE"] == "" && env["GONOPROXY"] == "" && env["GOPROXY"] == "" {
		env["GOPRIVATE"] = "corp.example,github.com/acme"
	}
	// The home folder the credential helper runs in: HOME, or USERPROFILE
	// on Windows.
	home := h.t.TempDir()
	env["HOME"], env["USERPROFILE"] = home, home
	return New(Options{HTTP: h.doer(), Env: envOf(env), Direct: true, OSV: osv.New(osv.Options{HTTP: failingDoer{h.t}}),
		authExec: func(context.Context, string, []string, string, []string) ([]byte, error) {
			h.t.Error("ran a credential helper")
			return nil, errors.New("no")
		}})
}

func TestDirectVersions(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // no go and no git to ask
	h := directHost(t)
	a := directAdapter(h, nil)
	untaggedHead := h.repos["corp.example/git/untagged"].refs["HEAD"]
	for _, tt := range []struct {
		path, from     string
		versions       []string
		deprecated     string
		retracts       int
		legacy         bool
		err            string
		noGoGetRequest bool
	}{
		{path: "corp.example/lib", from: "https://corp.example/git/lib", versions: []string{"v1.0.0", "v1.1.0", "v1.2.0"}, deprecated: "use corp.example/lib2", retracts: 1},
		{path: "corp.example/old", from: "https://corp.example/git/old", versions: []string{"v1.0.0", "v1.1.0", "v1.2.0"}, deprecated: "use corp.example/lib2", retracts: 1},
		{path: "corp.example/strict", from: "https://corp.example/git/strict", versions: []string{"v1.0.0", "v1.1.0", "v1.2.0"}, deprecated: "use corp.example/lib2", retracts: 1},
		{path: "corp.example/legacy", from: "https://corp.example/git/legacy",
			versions: []string{"v1.0.0", "v1.1.0", "v2.0.0+incompatible", "v3.0.0+incompatible", "v3.1.0+incompatible"}, legacy: true},
		{path: "corp.example/moved", from: "https://corp.example/git/moved", versions: []string{"v1.0.0", "v1.1.0"}},
		{path: "corp.example/untagged", from: "https://corp.example/git/untagged", versions: []string{"v0.0.0-20240102030405-" + untaggedHead[:12]}},
		{path: "corp.example/mono/sub", from: "https://corp.example/git/mono", versions: []string{"v1.0.0", "v1.1.0"}, deprecated: "use v2"},
		{path: "corp.example/google/sub", from: "https://corp.example/git/google", versions: []string{"v1.0.0", "v1.1.0"}, deprecated: "use v2"},
		{path: "corp.example/mono/sub/v2", from: "https://corp.example/git/mono", versions: []string{"v2.0.0"}, deprecated: "gone"},
		{path: "github.com/acme/tool", from: "https://github.com/acme/tool", versions: []string{"v1.0.0"}, noGoGetRequest: true},
		{path: "corp.example/proxied", from: "https://corp.example/modproxy", versions: []string{"v1.0.0", "v1.1.0"}},
		{path: "corp.example/hgmod", err: "corp.example/hgmod is in a Mercurial (hg) repository; guget reads git repositories only"},
		{path: "corp.example/liar/x", err: "the go-get page of corp.example/liar does not confirm its go-import meta tag"},
		{path: "corp.example/none", err: "no go-import meta tag at https://corp.example/none?go-get=1"},
	} {
		t.Run(tt.path, func(t *testing.T) {
			info, err := a.directModule(context.Background(), tt.path)
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Fatalf("err = %v, want %q", err, tt.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(info.versions, tt.versions) || info.deprecated != tt.deprecated || len(info.retracts) != tt.retracts ||
				info.legacy != tt.legacy || info.from != tt.from {
				t.Errorf("got versions %v deprecated %q retracts %d legacy %v from %q", info.versions, info.deprecated, len(info.retracts), info.legacy, info.from)
			}
			if tt.noGoGetRequest {
				for _, r := range h.requests() {
					if strings.Contains(r, "go-get=1") && strings.HasPrefix(r, tt.path) {
						t.Errorf("asked %s", r)
					}
				}
			}
		})
	}
	// A second lookup reuses the first.
	before := len(h.requests())
	if _, err := a.directModule(context.Background(), "corp.example/lib"); err != nil {
		t.Fatal(err)
	}
	if n := len(h.requests()) - before; n != 0 {
		t.Errorf("a second lookup made %d requests", n)
	}
}

// TestDirectFollowsGOVCS: GOVCS decides which version control systems the
// go command may use, and guget follows it.
func TestDirectFollowsGOVCS(t *testing.T) {
	h := directHost(t)
	for _, tt := range []struct {
		govcs, path, err string
	}{
		{"corp.example:hg", "corp.example/lib", "GOVCS disallows using git for private corp.example/lib"},
		{"public:off", "corp.example/lib", ""}, // corp.example is private: private:all
		{"private:off", "corp.example/lib", "GOVCS disallows using git for private corp.example/lib"},
		{"private:off", "corp.example/proxied", ""}, // a module proxy is not version control
	} {
		a := directAdapter(h, map[string]string{"GOVCS": tt.govcs})
		_, err := a.directModule(context.Background(), tt.path)
		if (err == nil) != (tt.err == "") || err != nil && !strings.Contains(err.Error(), tt.err) {
			t.Errorf("GOVCS=%s %s: err = %v, want %q", tt.govcs, tt.path, err, tt.err)
		}
	}
	a := directAdapter(h, map[string]string{"GOPROXY": "direct"})
	if _, err := a.directModule(context.Background(), "corp.example/lib"); err != nil {
		t.Errorf("public module, default GOVCS: %v", err)
	}
}

// TestDirectCredentials: a private repository gets GOAUTH's credentials
// (.netrc by default); without them, guget asks `git credential fill`, as
// git itself would when the go command runs it, unless GOAUTH=off.
func TestDirectCredentials(t *testing.T) {
	h := directHost(t)
	secret := h.repos["corp.example/git/lib"]
	locked := newFakeGit()
	locked.objects, locked.refs, locked.user, locked.password = secret.objects, secret.refs, "u", "p"
	h.repos["corp.example/git/secret"] = locked
	h.metas["corp.example/secret"] = "corp.example/secret git https://corp.example/git/secret"

	t.Run("netrc", func(t *testing.T) {
		netrc := filepath.Join(t.TempDir(), "netrc")
		os.WriteFile(netrc, []byte("machine corp.example login u password p\n"), 0o600)
		a := directAdapter(h, map[string]string{"NETRC": netrc})
		if info, err := a.directModule(context.Background(), "corp.example/secret"); err != nil || len(info.versions) != 3 {
			t.Errorf("%+v, %v", info, err)
		}
	})
	t.Run("git credential fill", func(t *testing.T) {
		a := directAdapter(h, nil)
		home := a.env.lookup("HOME")
		var calls []execCall
		a.client.auth.exec = func(_ context.Context, dir string, argv []string, stdin string, env []string) ([]byte, error) {
			calls = append(calls, execCall{dir, argv, stdin, env})
			return []byte("protocol=https\nhost=corp.example\nusername=u\npassword=p\n"), nil
		}
		info, err := a.directModule(context.Background(), "corp.example/secret")
		if err != nil || len(info.versions) != 3 {
			t.Fatalf("%+v, %v", info, err)
		}
		if len(calls) != 1 || calls[0].dir != home || strings.Join(calls[0].argv, " ") != "git credential fill" ||
			calls[0].stdin != "url=https://corp.example/git/secret\n" {
			t.Errorf("ran %+v", calls)
		}
	})
	t.Run("GOAUTH=off", func(t *testing.T) {
		a := directAdapter(h, map[string]string{"GOAUTH": "off"})
		if _, err := a.directModule(context.Background(), "corp.example/secret"); err == nil || !strings.Contains(err.Error(), "401") {
			t.Errorf("err = %v", err)
		}
	})
}

func TestDirectFallback(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	h := directHost(t)
	mod := "module m\n\nrequire (\n\tcorp.example/lib v1.0.0\n\tcorp.example/untagged v0.0.0-20230101000000-aaaaaaaaaaaa\n\tcorp.example/gone v1.0.0\n)\n"
	untaggedHead := h.repos["corp.example/git/untagged"].refs["HEAD"]
	for _, tt := range []struct {
		name string
		env  map[string]string
		opt  bool
	}{
		{"GUGET_GO_LIST", map[string]string{"GOPRIVATE": "corp.example", DirectEnv: "1"}, false},
		{"Options.Direct", map[string]string{"GOPRIVATE": "corp.example"}, true},
		{"GOPROXY direct", map[string]string{"GOPROXY": "direct"}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := directAdapter(h, tt.env)
			a.direct = tt.opt
			project := managerProject(t, a, mod)
			res := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{project})[0]
			type view struct{ Wanted, Deprecated, Source, Err string }
			got := []view{}
			for j, r := range res {
				current := project.Dependencies[j].Resolved
				got = append(got, view{wantedFor(current, r), r.Deprecated, r.Source, r.Err})
			}
			want := []view{
				{"v1.2.0", "use corp.example/lib2", "https://corp.example/git/lib", ""},
				{"v0.0.0-20240102030405-" + untaggedHead[:12], "", "https://corp.example/git/untagged", ""},
				{Err: "no go-import meta tag at https://corp.example/gone?go-get=1"},
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("got\n%+v\nwant\n%+v", got, want)
			}
			// v1.1.0 is retracted, as the go.mod at v1.2.0 says.
			if i := slices.IndexFunc(res[0].Versions, func(v ecosystem.PublishedVersion) bool { return v.Version == "v1.1.0" }); i < 0 || !res[0].Versions[i].Unlisted {
				t.Errorf("versions %+v", res[0].Versions)
			}
			before := len(h.requests())
			info, err := a.Package(context.Background(), project, "corp.example/lib")
			if err != nil || info.Source != "https://corp.example/git/lib" || len(info.Versions) != 3 || info.Versions[0].Version != "v1.2.0" {
				t.Errorf("Package = %+v, %v", info, err)
			}
			if n := len(h.requests()) - before; n != 0 {
				t.Errorf("Package made %d requests; it should reuse Assess's answer", n)
			}
		})
	}
	off := New(Options{Env: envOf(map[string]string{"GOPRIVATE": "corp.example"}), HTTP: failingDoer{t}, OSV: osv.New(osv.Options{HTTP: failingDoer{t}})})
	project := managerProject(t, off, mod)
	if r := ecosystem.AssessAll(context.Background(), off, []ecosystem.Project{project})[0][0]; r.Err != "not checked: private module (GOPRIVATE); guget does not fetch it" {
		t.Errorf("without the opt-in: %+v", r)
	}
}

// TestDirectKeepsPrivatePathsPrivate: looking a private module up in its
// repository never sends its path to the public proxy or the checksum
// database, whatever GOPROXY lists.
func TestDirectKeepsPrivatePathsPrivate(t *testing.T) {
	h := directHost(t)
	corp := "https://proxy.corp.example"
	h.files["proxy.corp.example"] = map[string]string{}
	for _, tt := range []struct {
		name string
		env  map[string]string
	}{
		{"GOPRIVATE, direct", map[string]string{"GOPRIVATE": "corp.example", "GOSUMDB": "sum.golang.org"}},
		{"GONOPROXY only, checksum database on", map[string]string{"GONOPROXY": "corp.example", "GOSUMDB": "sum.golang.org"}},
		{"public proxy after the corporate one", map[string]string{"GOPRIVATE": "corp.example", "GONOPROXY": "none.example",
			"GOPROXY": corp + ",https://proxy.golang.org,direct"}},
		{"corporate proxy then direct", map[string]string{"GOPRIVATE": "corp.example", "GONOPROXY": "none.example", "GOPROXY": corp + ",direct"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.env[DirectEnv] = "1"
			a := directAdapter(h, tt.env)
			project := managerProject(t, a, "module m\n\nrequire corp.example/lib v1.0.0\n")
			before := len(h.requests())
			r := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{project})[0][0]
			if r.Err != "" || r.Source != "https://corp.example/git/lib" {
				t.Errorf("%+v", r)
			}
			for _, req := range h.requests()[before:] {
				if !strings.HasPrefix(strings.TrimPrefix(req, "POST "), "corp.example/") && !strings.HasPrefix(req, "proxy.corp.example/") {
					t.Errorf("asked %s", req)
				}
			}
		})
	}
}

// TestDirectIncompatibleLatest: a follows the go command's @latest about
// +incompatible versions for a module looked up in its repository, as it
// does through a proxy (TestAssessIncompatibleLatestFollowsTheGoCommand).
func TestDirectIncompatibleLatest(t *testing.T) {
	h := directHost(t)
	a := directAdapter(h, map[string]string{"GOPRIVATE": "corp.example", DirectEnv: "1"})
	project := managerProject(t, a, "module m\n\nrequire (\n\tcorp.example/legacy v1.0.0\n\tcorp.example/moved v1.0.0\n)\n")
	res := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{project})[0]
	want := map[string]struct{ u, a string }{
		"corp.example/legacy": {"v1.1.0", "v3.1.0+incompatible"},
		"corp.example/moved":  {"v1.1.0", "v1.1.0"},
	}
	for j, dep := range project.Dependencies {
		r := res[j]
		if r.Err != "" {
			t.Fatalf("%s: %s", dep.Name, r.Err)
		}
		w := want[dep.Name]
		if got := wantedFor(dep.Resolved, r); got != w.u {
			t.Errorf("%s: u = %s, want %s", dep.Name, got, w.u)
		}
		if got := latestFor(dep.Resolved, r); got != w.a {
			t.Errorf("%s: a = %s, want %s", dep.Name, got, w.a)
		}
	}
}

func TestGoImportMeta(t *testing.T) {
	page := `<!DOCTYPE html>
<html><head>
<meta name="go-import" content="example.org/a mod https://proxy.example.org">
<meta name="go-import" content="example.org/a git https://git.example.org/a">
<meta name="go-import" content="example.org/b git https://git.example.org/b sub/dir">
<meta name="go-import" content="example.org/c git">
<META NAME="go-import" CONTENT="example.org/d git https://git.example.org/d">
</head><body>
<meta name="go-import" content="example.org/e git https://git.example.org/e">
</body></html>`
	got, err := parseGoImports([]byte(page))
	if err != nil {
		t.Fatal(err)
	}
	want := []goImport{
		{prefix: "example.org/a", vcs: "mod", repo: "https://proxy.example.org"},
		{prefix: "example.org/b", vcs: "git", repo: "https://git.example.org/b", subdir: "sub/dir"},
		{prefix: "example.org/d", vcs: "git", repo: "https://git.example.org/d"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
	if m, err := matchGoImport(got, "example.org/a/pkg"); err != nil || m.vcs != "mod" {
		t.Errorf("match = %+v, %v", m, err)
	}
	if _, err := matchGoImport(append(got, goImport{prefix: "example.org/b/x", vcs: "git", repo: "https://x"}), "example.org/b/x/y"); err == nil {
		t.Error("two matching tags accepted")
	}
}

func TestStaticRepoRoots(t *testing.T) {
	for _, tt := range []struct{ path, vcs, repo, root, err string }{
		{path: "github.com/acme/tool/v2", vcs: "git", repo: "https://github.com/acme/tool", root: "github.com/acme/tool"},
		{path: "bitbucket.org/acme/tool", vcs: "git", repo: "https://bitbucket.org/acme/tool", root: "bitbucket.org/acme/tool"},
		{path: "git.example.org/team/lib.git/sub", vcs: "git", repo: "https://git.example.org/team/lib", root: "git.example.org/team/lib.git"},
		{path: "hg.example.org/lib.hg", err: "is in a Mercurial (hg) repository"},
		{path: "chiselapp.com/user/a/repository/b", err: "is in a Fossil (fossil) repository"},
		{path: "github.com/acme", err: "invalid github.com import path"},
	} {
		rr, ok, err := staticRepoRoot(tt.path)
		if tt.err != "" {
			if err == nil || !strings.Contains(err.Error(), tt.err) {
				t.Errorf("%s: %+v %v, want %q", tt.path, rr, err, tt.err)
			}
			continue
		}
		if !ok || err != nil || rr.vcs != tt.vcs || rr.repo != tt.repo || rr.root != tt.root {
			t.Errorf("%s: %+v %v %v", tt.path, rr, ok, err)
		}
	}
	if _, ok, err := staticRepoRoot("corp.example/lib"); ok || err != nil {
		t.Errorf("corp.example/lib matched a static pattern")
	}
}

// TestParsePackResolvesDeltas: a pack may store objects as deltas against
// another object in it, by offset or by hash.
func TestParsePackResolvesDeltas(t *testing.T) {
	base := []byte("module corp.example/lib\n\ngo 1.21\n")
	want := []byte("module corp.example/lib\n\ngo 1.22\nrequire x v1.0.0\n")
	// Copy the first 31 bytes, then insert the rest.
	var delta bytes.Buffer
	delta.Write([]byte{byte(len(base)), byte(len(want))})
	delta.Write([]byte{0x80 | 0x01 | 0x10, 0, 31})
	rest := want[31:]
	delta.WriteByte(byte(len(rest)))
	delta.Write(rest)

	var p bytes.Buffer
	p.WriteString("PACK")
	binary.Write(&p, binary.BigEndian, uint32(2))
	binary.Write(&p, binary.BigEndian, uint32(3))
	baseAt := p.Len()
	packHeader(&p, 3, len(base))
	p.Write(zlibBytes(base))
	ofsAt := p.Len()
	packHeader(&p, 6, delta.Len())
	off := ofsAt - baseAt
	enc := []byte{byte(off & 0x7f)}
	for off >>= 7; off > 0; off >>= 7 {
		off--
		enc = append([]byte{0x80 | byte(off&0x7f)}, enc...)
	}
	p.Write(enc)
	p.Write(zlibBytes(delta.Bytes()))
	packHeader(&p, 7, delta.Len())
	baseHash, _ := hex.DecodeString(objectHash(gitObject{kind: "blob", data: base}))
	p.Write(baseHash)
	p.Write(zlibBytes(delta.Bytes()))

	objs, err := parsePack(p.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	h := objectHash(gitObject{kind: "blob", data: want})
	if o, ok := objs[h]; !ok || string(o.data) != string(want) || len(objs) != 2 {
		t.Errorf("objects %v", objs)
	}
	for n := 0; n < p.Len(); n += 5 {
		parsePack(p.Bytes()[:n]) // never a crash
	}
}
