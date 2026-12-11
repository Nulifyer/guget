package pypi

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

// An index's refusal says what happened: a rate limit reads as one even
// when the index answers 403, and a 403 or 401 says whether guget sent
// credentials, so a limit or a blocked address is not taken for a bad
// password.
func TestIndexRefusalsSayWhatHappened(t *testing.T) {
	for _, test := range []struct {
		name   string
		index  string
		code   int
		header map[string]string
		body   string
		want   string
	}{
		{"429", "https://corp.test/simple", 429, map[string]string{"Retry-After": "0"}, "",
			"corp.test: 429 Too Many Requests; the index is limiting requests, try again in a few minutes"},
		{"403 that is a rate limit", "https://corp.test/simple", 403, map[string]string{"Retry-After": "0"}, "Rate limit exceeded",
			"corp.test: 403 Forbidden (rate limited); the index is limiting requests, try again in a few minutes"},
		{"PyTorch index limiting requests", "https://download.pytorch.org/whl/cu121", 403, map[string]string{"Retry-After": "0"}, "",
			"download.pytorch.org/whl/cu121: 403 Forbidden (rate limited); the index is limiting requests, try again in a few minutes"},
		{"403 without credentials", "https://corp.test/simple", 403, nil, "Forbidden",
			"corp.test: 403 Forbidden (access refused; no credentials were sent)"},
		{"403 with credentials", "https://alice:s3cret@corp.test/simple", 403, nil, "Forbidden",
			"corp.test: 403 Forbidden (access refused for these credentials)"},
		{"401 without credentials", "https://corp.test/simple", 401, nil, "",
			"corp.test: 401 Unauthorized (the index wants credentials, and none are set up for it)"},
		{"401 with credentials", "https://alice:s3cret@corp.test/simple", 401, nil, "",
			"corp.test: 401 Unauthorized (credentials refused)"},
	} {
		t.Run(test.name, func(t *testing.T) {
			index := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				for k, v := range test.header {
					w.Header().Set(k, v)
				}
				w.WriteHeader(test.code)
				w.Write([]byte(test.body))
			})
			doer := hostsDoer(t, map[string]http.Handler{"corp.test": index, "download.pytorch.org": index})
			dir := writeTree(t, map[string]string{"requirements.txt": "--index-url " + test.index + "\ncorp-utils>=1\n"})
			a := New(Options{HTTP: doer, OSV: osv.New(osv.Options{HTTP: doer}), Env: noEnv, Home: filepath.Join(dir, "home"), GOOS: "linux"})
			projects, _ := a.Load(dir, []string{filepath.Join(dir, "requirements.txt")})
			got := ecosystem.AssessAll(context.Background(), a, projects)[0][0]
			if got.Err != test.want {
				t.Errorf("Err = %q\nwant  %q", got.Err, test.want)
			}
			if strings.Contains(got.Err, "s3cret") {
				t.Errorf("the error carries the password: %q", got.Err)
			}
		})
	}
}

// The PyTorch index answers 403 for a project it does not carry, so with it
// as an extra index a package it lacks comes from PyPI rather than failing
// as refused credentials; uv's ignore-error-codes does the same for any
// index and status it names.
func TestIndexesThatRefuseMissingProjects(t *testing.T) {
	s3 := func(pages *jsonPages) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			name := strings.Trim(strings.TrimPrefix(r.URL.Path, "/whl/cu121/"), "/")
			if _, ok := pages.pages[name]; !ok {
				w.Header().Set("Content-Type", "application/xml")
				w.WriteHeader(http.StatusForbidden)
				w.Write([]byte(`<Error><Code>AccessDenied</Code><Message>Access Denied</Message></Error>`))
				return
			}
			r.URL.Path = "/simple/" + name + "/"
			pages.ServeHTTP(w, r)
		})
	}
	uvIndex := func(url, extra string) string {
		return "[project]\nname = \"p\"\ndependencies = [\"torch>=2\", \"requests>=2\"]\n" +
			"[[tool.uv.index]]\nname = \"gpu\"\nurl = \"" + url + "\"\n" + extra
	}
	for _, test := range []struct {
		name, host, file, manifest string
		want                       string
		// torch is the newest torch guget sees: pip merges the PyTorch
		// index with PyPI, since a name on a public mirror is no private
		// name; uv takes the first index that has it.
		torch string
	}{
		{"pip with the PyTorch index", "download.pytorch.org", "requirements.txt",
			"--extra-index-url https://download.pytorch.org/whl/cu121\ntorch>=2\nrequests>=2\n", "", "9.9"},
		{"uv with the PyTorch index", "download.pytorch.org", "pyproject.toml",
			uvIndex("https://download.pytorch.org/whl/cu121", ""), "", "2.5.1"},
		{"uv with ignore-error-codes", "corp.test", "pyproject.toml",
			uvIndex("https://corp.test/whl/cu121", "ignore-error-codes = [403]\n"), "", "2.5.1"},
		{"uv without ignore-error-codes", "corp.test", "pyproject.toml",
			uvIndex("https://corp.test/whl/cu121", ""),
			"corp.test/whl/cu121: 403 Forbidden (access refused; no credentials were sent)", "2.5.1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			torch := &jsonPages{pages: map[string]string{"torch": pageOf("torch", "2.5.1")}}
			pypi := &jsonPages{pages: map[string]string{"torch": pageOf("torch", "9.9"), "requests": pageOf("requests", "2.32.0")}}
			osvAPI := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"results":[{},{}]}`)) })
			doer := hostsDoer(t, map[string]http.Handler{test.host: s3(torch), "pypi.org": pypi, "api.osv.dev": osvAPI})
			dir := writeTree(t, map[string]string{test.file: test.manifest})
			a := New(Options{HTTP: doer, OSV: osv.New(osv.Options{HTTP: doer}), Env: noEnv, Home: filepath.Join(dir, "home"), GOOS: "linux"})
			projects, _ := a.Load(dir, []string{filepath.Join(dir, test.file)})
			got := ecosystem.AssessAll(context.Background(), a, projects)[0]
			byName := map[string]ecosystem.Assessment{}
			for i, dep := range projects[0].Dependencies {
				byName[dep.Name] = got[i]
			}
			if r := byName["torch"]; r.Err != "" || latestFor(r) != test.torch {
				t.Errorf("torch = %+v, want latest %s", r, test.torch)
			}
			if r := byName["requests"]; r.Err != test.want || (test.want == "" && latestFor(r) != "2.32.0") {
				t.Errorf("requests: Err %q latest %q, want Err %q", r.Err, latestFor(r), test.want)
			}
		})
	}
}
