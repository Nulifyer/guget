package gomod

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

// authProxy is an https module proxy that serves github.com/acme/lib only
// to requests carrying want in their Authorization header.
type authProxy struct {
	want  string
	extra string // another header the requests must carry, "Name: value"
	mu    sync.Mutex
	seen  []string
}

func (p *authProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.seen = append(p.seen, r.Header.Get("Authorization"))
	p.mu.Unlock()
	if r.Header.Get("Authorization") != p.want {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if name, value, ok := strings.Cut(p.extra, ": "); ok && r.Header.Get(name) != value {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if r.URL.Path == "/github.com/acme/lib/@v/list" {
		w.Write([]byte("v1.0.0\nv1.1.0\n"))
		return
	}
	http.NotFound(w, r)
}

// execCall is one GOAUTH command guget ran.
type execCall struct {
	dir   string
	argv  []string
	stdin string
	env   []string
}

// fakeExec records GOAUTH commands and answers them with reply.
type fakeExec struct {
	mu    sync.Mutex
	calls []execCall
	reply func(c execCall) (string, error)
}

func (f *fakeExec) run(_ context.Context, dir string, argv []string, stdin string, env []string) ([]byte, error) {
	c := execCall{dir, argv, stdin, env}
	f.mu.Lock()
	f.calls = append(f.calls, c)
	f.mu.Unlock()
	out, err := f.reply(c)
	return []byte(out), err
}

func (f *fakeExec) recorded() []execCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]execCall(nil), f.calls...)
}

func TestGoAuth(t *testing.T) {
	gitDir := t.TempDir()
	for _, tt := range []struct {
		name, goauth, want, extra string
		reply                     func(base string) func(execCall) (string, error)
		check                     func(t *testing.T, base string, calls []execCall)
		authenticated             bool
		wantErr                   string
	}{
		{
			name: "command, first pass", goauth: "my-auth --flag 'two words'", want: "Bearer tok", extra: "X-Api-Key: k1",
			reply: func(base string) func(execCall) (string, error) {
				return func(execCall) (string, error) {
					return base + "/\n\nAuthorization: Bearer tok\nX-Api-Key: k1\n\n", nil
				}
			},
			check: func(t *testing.T, _ string, calls []execCall) {
				if len(calls) != 1 || !reflect.DeepEqual(calls[0].argv, []string{"my-auth", "--flag", "two words"}) || calls[0].stdin != "" {
					t.Errorf("calls = %+v", calls)
				}
			},
			authenticated: true,
		},
		{
			name: "command, after a 401", goauth: "my-auth", want: "Bearer late",
			reply: func(base string) func(execCall) (string, error) {
				return func(c execCall) (string, error) {
					if len(c.argv) == 2 && strings.HasPrefix(c.stdin, "HTTP/1.1 401") {
						return base + "/github.com/\n\nAuthorization: Bearer late\n\n", nil
					}
					return "", nil
				}
			},
			check: func(t *testing.T, base string, calls []execCall) {
				if len(calls) < 2 || calls[1].argv[1] != base+"/github.com/acme/lib/@v/list" {
					t.Errorf("calls = %+v", calls)
				}
			},
		},
		{
			name: "earlier entry wins", goauth: "first; second", want: "Bearer first",
			reply: func(base string) func(execCall) (string, error) {
				return func(c execCall) (string, error) {
					return base + "\n\nAuthorization: Bearer " + c.argv[0] + "\n\n", nil
				}
			},
			authenticated: true,
		},
		{
			name: "git credential", goauth: "git " + gitDir, want: basicAuth("alice", "pw"),
			reply: func(base string) func(execCall) (string, error) {
				host := strings.TrimPrefix(base, "https://")
				return func(c execCall) (string, error) {
					if !reflect.DeepEqual(c.argv, []string{"git", "credential", "fill"}) {
						return "", errors.New("unexpected command")
					}
					return "protocol=https\nhost=" + host + "\nusername=alice\npassword=pw\n", nil
				}
			},
			check: func(t *testing.T, base string, calls []execCall) {
				if len(calls) != 1 || calls[0].dir != gitDir || calls[0].stdin != "url="+base+"/github.com/acme/lib/@v/list\n" ||
					!strings.Contains(strings.Join(calls[0].env, " "), "GIT_TERMINAL_PROMPT=0") {
					t.Errorf("calls = %+v", calls)
				}
			},
			authenticated: true, // git's credentials now cover the whole host
		},
		{
			name: "off", goauth: "off", want: "never",
			reply: func(string) func(execCall) (string, error) {
				return func(execCall) (string, error) { return "", errors.New("GOAUTH=off ran a command") }
			},
			wantErr: "401 Unauthorized",
		},
		{
			name: "off combined", goauth: "off;netrc", want: "never",
			reply: func(string) func(execCall) (string, error) {
				return func(execCall) (string, error) { return "", errors.New("ran") }
			},
			wantErr: "GOAUTH=off cannot be combined with other entries",
		},
		{
			name: "git with a relative directory", goauth: "git relative/dir", want: "never",
			reply: func(string) func(execCall) (string, error) {
				return func(execCall) (string, error) { return "", errors.New("ran") }
			},
			wantErr: "GOAUTH=git needs the absolute path",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := &authProxy{want: tt.want, extra: tt.extra}
			srv := httptest.NewTLSServer(p)
			t.Cleanup(srv.Close)
			fe := &fakeExec{reply: tt.reply(srv.URL)}
			a := New(Options{
				HTTP: srv.Client(), Proxy: srv.URL, authExec: fe.run,
				Env: envOf(map[string]string{"GOAUTH": tt.goauth, "NETRC": filepath.Join(t.TempDir(), "none")}),
				OSV: osv.New(osv.Options{HTTP: failingDoer{t}}),
			})
			project := managerProject(t, a, "module m\n\nrequire github.com/acme/lib v1.0.0\n")
			r := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{project})[0][0]
			if tt.wantErr != "" {
				if !strings.Contains(r.Err, tt.wantErr) {
					t.Errorf("Err = %q, want %q", r.Err, tt.wantErr)
				}
			} else if r.Err != "" || latestFor("v1.0.0", r) != "v1.1.0" {
				t.Errorf("got %+v", r)
			}
			if tt.check != nil {
				tt.check(t, srv.URL, fe.recorded())
			}
			for _, s := range p.seen {
				if strings.Contains(r.Err, s) && s != "" {
					t.Errorf("credentials in the error: %q", r.Err)
				}
			}
			if got := a.Registries(ecosystem.Project{})[0].Authenticated; got != tt.authenticated {
				t.Errorf("Authenticated = %v, want %v", got, tt.authenticated)
			}
		})
	}
}

// TestGoAuthNotRerunForMissingModules: after a URL-specific run found
// nothing for a host, a 404 there does not run the commands again.
func TestGoAuthNotRerunForMissingModules(t *testing.T) {
	_, srv := newFakeTLSProxy(t, nil)
	fe := &fakeExec{reply: func(execCall) (string, error) { return "", nil }}
	a := New(Options{HTTP: srv.Client(), Proxy: srv.URL, authExec: fe.run,
		Env: envOf(map[string]string{"GOAUTH": "my-auth"}), OSV: osv.New(osv.Options{HTTP: failingDoer{t}})})
	project := managerProject(t, a, "module m\n\nrequire (\n\tgithub.com/a/one v1.0.0\n\tgithub.com/a/two v1.0.0\n)\n")
	for _, r := range ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{project})[0] {
		if !strings.Contains(r.Err, "not found") {
			t.Errorf("Err = %q", r.Err)
		}
	}
	// The first pass, then one URL-specific run.
	if calls := fe.recorded(); len(calls) != 2 {
		t.Errorf("GOAUTH ran %d times: %+v", len(calls), calls)
	}
}

func TestParseUserAuth(t *testing.T) {
	data := "https://example.com\n\nAuthorization: Basic YWxh\nAuthorization: Basic jpvc\n\nhttps://hello.com/path/\nhttps://two.example\n\nData: Test567\n\n"
	got, err := parseUserAuth(data)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]http.Header{
		"example.com":     {"Authorization": {"Basic YWxh", "Basic jpvc"}},
		"hello.com/path/": {"Data": {"Test567"}},
		"two.example":     {"Data": {"Test567"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
	for _, bad := range []string{
		"https://example.com\nAuthorization: Basic x\n\n",
		"Authorization: Basic x\n\n",
		"https://example.com\n\nAuthorization: Basic x\n\nAuthorization: Basic y\n\n",
		"https://example.com\n",
		"https://example.com\n\nnot a header\n\n",
	} {
		if _, err := parseUserAuth(bad); err == nil {
			t.Errorf("parseUserAuth(%q) succeeded", bad)
		}
	}
	if got, err := parseUserAuth(""); err != nil || got == nil || len(got) != 0 {
		t.Errorf("empty output: %v, %v", got, err)
	}
}

func TestLoadCredentialPrefixes(t *testing.T) {
	g := newGoAuth(&goEnv{lookup: func(string) string { return "" }}, nil)
	g.store("https://proxy.example/", http.Header{"A": {"host"}})
	g.store("proxy.example/go/private", http.Header{"A": {"deep"}})
	for target, want := range map[string]string{
		"https://proxy.example/x/@v/list":             "host",
		"https://proxy.example/go/private/x/@v/list":  "deep",
		"https://proxy.example/go/privatex/@v/list":   "host",
		"https://proxy.example:8443/x/@v/list":        "",
		"https://other.example/proxy.example/@v/list": "",
	} {
		if got := g.load(target).Get("A"); got != want {
			t.Errorf("load(%s) = %q, want %q", target, got, want)
		}
	}
}

func TestParseGitAuth(t *testing.T) {
	prefix, user, pass := parseGitAuth([]byte("protocol=https\nhost=git.example\npath=org/repo\nusername=u\npassword=p\n"))
	if prefix != "https://git.example/org/repo" || user != "u" || pass != "p" {
		t.Errorf("got %q %q %q", prefix, user, pass)
	}
	prefix, _, _ = parseGitAuth([]byte("protocol=https\nhost=git.example\nurl=https://other.example/x\n"))
	if prefix != "https://other.example/x" {
		t.Errorf("url field: %q", prefix)
	}
}
