package gomod

import (
	"context"
	"github.com/nulifyer/guget/internal/ecosystem"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

func TestProxyCredentialsStayOutOfOutput(t *testing.T) {
	proxy, srv := newFakeProxy(t, map[string]fakeModule{"github.com/acme/lib": {list: []string{"v1.0.0"}}})
	withCreds := strings.Replace(srv.URL, "http://", "http://alice:s3cr3t@", 1)
	osvSrv := fakeOSV(t, nil, nil, new([]string))
	envFile := filepath.Join(writeTree(t, map[string]string{"env": "GOPROXY=" + withCreds + "\n"}), "env")
	mod := "module m\n\nrequire (\n\tgithub.com/acme/lib v1.0.0\n\tgithub.com/gone/away v1.0.0\n)\n"
	for _, tt := range []struct {
		name  string
		env   map[string]string
		proxy string
	}{
		{name: "GOPROXY", env: map[string]string{"GOPROXY": withCreds + "/,direct"}},
		{name: "GOPROXY in go env file", env: map[string]string{"GOENV": envFile}},
		{name: "Options.Proxy", proxy: withCreds},
	} {
		t.Run(tt.name, func(t *testing.T) {
			proxy.mu.Lock()
			proxy.auth = nil
			proxy.mu.Unlock()
			a := New(Options{
				HTTP: srv.Client(), Proxy: tt.proxy, Env: envOf(tt.env),
				OSV: osv.New(osv.Options{HTTP: osvSrv.Client(), API: osvSrv.URL}),
			})
			dir := writeTree(t, map[string]string{"go.mod": mod})
			projects, _ := a.Load(dir, []string{filepath.Join(dir, "go.mod")})
			for _, dep := range projects[0].Dependencies {
				if strings.Contains(dep.Source, "@") || dep.Source != srv.URL {
					t.Errorf("%s Source = %q, want %q", dep.Name, dep.Source, srv.URL)
				}
			}
			res := ecosystem.AssessAll(context.Background(), a, projects)
			for j, r := range res[0] {
				if text := r.Err + r.AdvisoryErr; strings.Contains(text, "s3cr3t") || strings.Contains(text, "alice") {
					t.Errorf("%s leaks credentials: %+v", projects[0].Dependencies[j].Name, r)
				}
			}
			if r := res[0][0]; wantedFor(projects[0].Dependencies[0].Resolved, r) != "v1.0.0" {
				t.Errorf("acme/lib: %+v", r)
			}
			proxy.mu.Lock()
			defer proxy.mu.Unlock()
			if len(proxy.auth) == 0 || proxy.auth[0] != "alice" {
				t.Errorf("requests did not carry the credentials: %v", proxy.auth)
			}
		})
	}
}

func TestRedact(t *testing.T) {
	for in, want := range map[string]string{
		"https://alice:s3cr3t@proxy.example/go": "https://proxy.example/go",
		"https://token@proxy.example":           "https://proxy.example",
		"https://proxy.golang.org":              "https://proxy.golang.org",
		"https://a:b@bad host/%zz":              "https://bad host/%zz",
	} {
		if got := redact(in); got != want {
			t.Errorf("redact(%q) = %q, want %q", in, got, want)
		}
	}
}
