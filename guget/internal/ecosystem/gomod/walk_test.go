package gomod

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/mod/semver"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

// TestProxyWalk follows cmd/go/internal/modfetch.TryProxies: a 404 or 410
// moves on to the next GOPROXY entry, any other error does only after "|",
// and the answering proxy is named when it is not the first.
func TestProxyWalk(t *testing.T) {
	lib := map[string]fakeModule{"github.com/acme/lib": {list: []string{"v1.0.0", "v1.1.0"}}}
	empty, emptySrv := newFakeProxy(t, nil)
	broken, brokenSrv := newFakeProxy(t, lib)
	broken.status = http.StatusForbidden
	good, goodSrv := newFakeProxy(t, lib)
	host := func(u string) string { return strings.TrimPrefix(u, "http://") }
	for _, tt := range []struct {
		name, goproxy string
		wantSource    string // Assessment.Source; "" when the first proxy answered
		wantErr       string
		goodAsked     bool
	}{
		{name: "404 falls through", goproxy: emptySrv.URL + "," + goodSrv.URL, wantSource: goodSrv.URL, goodAsked: true},
		{name: "403 stops at a comma", goproxy: brokenSrv.URL + "," + goodSrv.URL, wantErr: host(brokenSrv.URL) + ": 403 Forbidden (credentials missing)"},
		{name: "403 falls through a pipe", goproxy: brokenSrv.URL + "|" + goodSrv.URL, wantSource: goodSrv.URL, goodAsked: true},
		{name: "first answers", goproxy: goodSrv.URL + "," + emptySrv.URL, goodAsked: true},
		{name: "all 404", goproxy: emptySrv.URL + "|" + emptySrv.URL, wantErr: "not found on " + host(emptySrv.URL) + ", " + host(emptySrv.URL)},
		{name: "404 then direct", goproxy: emptySrv.URL + ",direct," + goodSrv.URL,
			wantErr: "not found on " + host(emptySrv.URL) + "; GOPROXY then falls back to direct, which guget does not fetch"},
		{name: "403 piped to direct", goproxy: brokenSrv.URL + "|direct",
			wantErr: host(brokenSrv.URL) + ": 403 Forbidden (credentials missing); GOPROXY then falls back to direct, which guget does not fetch"},
		{name: "404 then off", goproxy: emptySrv.URL + ",off", wantErr: "not found on " + host(emptySrv.URL) + ", and GOPROXY then says off"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, p := range []*fakeProxy{empty, broken, good} {
				p.mu.Lock()
				p.hits = map[string]int{}
				p.mu.Unlock()
			}
			a := New(Options{HTTP: goodSrv.Client(), Env: envOf(map[string]string{"GOPROXY": tt.goproxy}),
				OSV: osv.New(osv.Options{HTTP: failingDoer{t}})})
			dir := writeTree(t, map[string]string{"go.mod": "module m\n\nrequire github.com/acme/lib v1.0.0\n"})
			projects, _ := a.Load(dir, []string{filepath.Join(dir, "go.mod")})
			r := ecosystem.AssessAll(context.Background(), a, projects)[0][0]
			if r.Err != tt.wantErr || r.Source != tt.wantSource {
				t.Errorf("Err %q, Source %q; want %q, %q", r.Err, r.Source, tt.wantErr, tt.wantSource)
			}
			if latest := latestFor("v1.0.0", r); tt.wantErr == "" && latest != "v1.1.0" {
				t.Errorf("latest = %q", latest)
			}
			if asked := good.requests() > 0; asked != tt.goodAsked {
				t.Errorf("the good proxy was asked: %v", asked)
			}
			// Package and Dependencies walk the same way.
			info, err := a.Package(context.Background(), projects[0], "github.com/acme/lib")
			if tt.wantErr == "" && (err != nil || info.Source != firstOf(tt.wantSource, goodSrv.URL)) {
				t.Errorf("Package: Source %q, %v", info.Source, err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Errorf("Package error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

// TestPrivateModuleSkipsPublicProxy: a module GOPRIVATE names that GONOPROXY
// lets through to GOPROXY never reaches proxy.golang.org.
func TestPrivateModuleSkipsPublicProxy(t *testing.T) {
	corp, corpSrv := newFakeProxy(t, map[string]fakeModule{"corp.example/lib": {list: []string{"v1.0.0"}}})
	a := New(Options{HTTP: doerFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "proxy.golang.org" {
			t.Errorf("a private module reached the public proxy: %s", r.URL)
			return nil, errors.New("no")
		}
		return corpSrv.Client().Do(r)
	}), Env: envOf(map[string]string{
		"GOPROXY": "https://proxy.golang.org," + corpSrv.URL, "GOPRIVATE": "corp.example", "GONOPROXY": "none.example",
	}), OSV: osv.New(osv.Options{HTTP: failingDoer{t}})})
	dir := writeTree(t, map[string]string{"go.mod": "module m\n\nrequire corp.example/lib v1.0.0\n"})
	projects, _ := a.Load(dir, []string{filepath.Join(dir, "go.mod")})
	if src := projects[0].Dependencies[0].Source; src != corpSrv.URL {
		t.Errorf("Source = %q", src)
	}
	r := ecosystem.AssessAll(context.Background(), a, projects)[0][0]
	if r.Err != "" || wantedFor("v1.0.0", r) != "v1.0.0" || r.AdvisoryErr != "not checked: private module (GOPRIVATE)" {
		t.Errorf("got %+v", r)
	}
	if corp.requests() == 0 {
		t.Error("the corporate proxy was never asked")
	}
	only := New(Options{Env: envOf(map[string]string{"GOPRIVATE": "corp.example", "GONOPROXY": "none.example"})})
	if r := only.env.route("corp.example/lib"); r.reason != "private module (GOPRIVATE); guget does not send it to the public proxy" {
		t.Errorf("default GOPROXY: %+v", r)
	}
}

// TestAdvisoryPolicy decides what reaches OSV by the go command's checksum
// settings, not by the proxy: behind a corporate proxy, a module the go
// command checks against sum.golang.org is public.
func TestAdvisoryPolicy(t *testing.T) {
	modules := map[string]fakeModule{
		"github.com/pub/lib":   {list: []string{"v1.0.0"}},
		"corp.example/secret":  {list: []string{"v1.0.0"}},
		"nosum.example/module": {list: []string{"v1.0.0"}},
	}
	mod := "module m\n\nrequire (\n\tgithub.com/pub/lib v1.0.0\n\tcorp.example/secret v1.0.0\n\tnosum.example/module v1.0.0\n)\n"
	_, corpSrv := newFakeProxy(t, modules)
	corpHost := strings.TrimPrefix(corpSrv.URL, "http://")
	for _, tt := range []struct {
		name string
		env  map[string]string
		want [3]string // AdvisoryErr of pub, secret, nosum
	}{
		{"corporate proxy, public checksum database", map[string]string{"GOPROXY": corpSrv.URL, "GOSUMDB": "sum.golang.org", "GOPRIVATE": "corp.example", "GONOPROXY": "none.example", "GONOSUMDB": "corp.example,nosum.example"},
			[3]string{"", "not checked: private module (GOPRIVATE)", "not checked: private module (GONOSUMDB)"}},
		{"checksum database mirror by key name", map[string]string{"GOPROXY": corpSrv.URL, "GOSUMDB": "sum.golang.org+033de0ae+Ac4zctda0e5eza+HJyk9SxEdh+s3Ux18htTTAD8OuAn8 https://artifactory.corp/api/go/sumdb", "GOPRIVATE": "*.example", "GONOPROXY": "none.example"},
			[3]string{"", "not checked: private module (GOPRIVATE)", "not checked: private module (GOPRIVATE)"}},
		{"China alias", map[string]string{"GOPROXY": corpSrv.URL, "GOSUMDB": "sum.golang.google.cn"},
			[3]string{"", "", ""}},
		{"GOSUMDB off", map[string]string{"GOPROXY": corpSrv.URL, "GOSUMDB": "off"},
			[3]string{"not checked: GOSUMDB=off and " + corpHost + " is not the public Go proxy", "not checked: GOSUMDB=off and " + corpHost + " is not the public Go proxy", "not checked: GOSUMDB=off and " + corpHost + " is not the public Go proxy"}},
		{"another checksum database", map[string]string{"GOPROXY": corpSrv.URL, "GOSUMDB": "sumdb.corp.example+abc"},
			[3]string{"not checked: GOSUMDB names sumdb.corp.example and " + corpHost + " is not the public Go proxy", "not checked: GOSUMDB names sumdb.corp.example and " + corpHost + " is not the public Go proxy", "not checked: GOSUMDB names sumdb.corp.example and " + corpHost + " is not the public Go proxy"}},
		{"direct with the public checksum database", map[string]string{"GOPROXY": "direct", "GOSUMDB": "sum.golang.org", "GOPRIVATE": "corp.example"},
			[3]string{"", "not checked: private module (GOPRIVATE)", ""}},
		{"direct without a checksum database", map[string]string{"GOPROXY": "direct", "GOSUMDB": "off"},
			[3]string{"not checked: GOSUMDB=off", "not checked: GOSUMDB=off", "not checked: GOSUMDB=off"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var seen []string
			osvSrv := fakeOSV(t, nil, nil, &seen)
			a := New(Options{HTTP: corpSrv.Client(), Env: envOf(tt.env), OSV: osv.New(osv.Options{HTTP: osvSrv.Client(), API: osvSrv.URL})})
			dir := writeTree(t, map[string]string{"go.mod": mod})
			projects, _ := a.Load(dir, []string{filepath.Join(dir, "go.mod")})
			res := ecosystem.AssessAll(context.Background(), a, projects)[0]
			var asked []string
			for j, w := range tt.want {
				dep := projects[0].Dependencies[j]
				if res[j].AdvisoryErr != w {
					t.Errorf("%s AdvisoryErr = %q, want %q", dep.Name, res[j].AdvisoryErr, w)
				}
				if w == "" {
					asked = append(asked, dep.Name)
				}
				if url := a.PackageURL(dep); (url != "") != (w == "") {
					t.Errorf("%s PackageURL = %q", dep.Name, url)
				}
			}
			for _, q := range seen {
				ok := false
				for _, name := range asked {
					ok = ok || strings.Contains(q, name)
				}
				if !ok {
					t.Errorf("OSV heard %s", q)
				}
			}
			if len(asked) > 0 && len(seen) == 0 {
				t.Errorf("OSV heard nothing; want %q", asked)
			}
		})
	}
}

// TestCompatibleWanted keeps u within the project's go line, or its
// toolchain line when newer, as `go get` would otherwise raise it; a is
// not filtered.
func TestCompatibleWanted(t *testing.T) {
	modules := map[string]fakeModule{
		"github.com/acme/lib": {
			list: []string{"v1.0.0", "v1.1.0", "v1.2.0", "v1.3.0"},
			mods: map[string]string{
				"v1.1.0": "module github.com/acme/lib\n\ngo 1.20\n",
				"v1.2.0": "module github.com/acme/lib\n\ngo 1.21.0\n",
				"v1.3.0": "module github.com/acme/lib\n\ngo 1.23\n",
			},
		},
		"github.com/acme/old": {
			list: []string{"v1.0.0", "v1.1.0"},
			mods: map[string]string{"v1.1.0": "module github.com/acme/old\n"}, // no go line
		},
		"github.com/acme/new": {
			list: []string{"v1.0.0", "v1.1.0"},
			mods: map[string]string{"v1.1.0": "module github.com/acme/new\n\ngo 1.30\n"},
		},
	}
	reqs := "\nrequire (\n\tgithub.com/acme/lib v1.0.0\n\tgithub.com/acme/old v1.0.0\n\tgithub.com/acme/new v1.0.0\n)\n"
	_, srv := newFakeProxy(t, modules)
	for _, tt := range []struct {
		name, header string
		want         [3]string // u's choice for lib, old, new
		// compat is lib's Versions with their Compat: only the go.mod
		// files Assess read anyway are judged.
		compat string
	}{
		// A bare go line is its language's first release: every 1.21
		// toolchain builds a module that says go 1.21.0.
		{"go 1.21", "go 1.21\n", [3]string{"v1.2.0", "v1.1.0", "v1.0.0"},
			"v1.3.0:incompatible v1.2.0:compatible v1.1.0:unknown v1.0.0:unknown"},
		{"go 1.21.0", "go 1.21.0\n", [3]string{"v1.2.0", "v1.1.0", "v1.0.0"},
			"v1.3.0:incompatible v1.2.0:compatible v1.1.0:unknown v1.0.0:unknown"},
		{"toolchain newer than go", "go 1.21\n\ntoolchain go1.23.4\n", [3]string{"v1.3.0", "v1.1.0", "v1.0.0"},
			"v1.3.0:compatible v1.2.0:unknown v1.1.0:unknown v1.0.0:unknown"},
		{"no go line", "", [3]string{"v1.3.0", "v1.1.0", "v1.1.0"},
			"v1.3.0:unknown v1.2.0:unknown v1.1.0:unknown v1.0.0:unknown"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := New(Options{HTTP: srv.Client(), Proxy: srv.URL, Env: envOf(nil), OSV: osv.New(osv.Options{HTTP: failingDoer{t}})})
			project := managerProject(t, a, "module m\n\n"+tt.header+reqs)
			res := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{project})[0]
			for j, w := range tt.want {
				if got := wantedFor("v1.0.0", res[j]); res[j].Err != "" || got != w {
					t.Errorf("%s: u offers %q (%s), want %q", project.Dependencies[j].Name, got, res[j].Err, w)
				}
			}
			if a, b := latestFor("v1.0.0", res[0]), latestFor("v1.0.0", res[2]); a != "v1.3.0" || b != "v1.1.0" {
				t.Errorf("a was filtered: %q, %q", a, b)
			}
			var compat []string
			for _, v := range res[0].Versions {
				compat = append(compat, v.Version+":"+v.Compat.String())
			}
			if got := strings.Join(compat, " "); got != tt.compat {
				t.Errorf("lib Versions = %s\nwant %s", got, tt.compat)
			}
		})
	}
}

// TestGoLineSearch checks that u offers the newest version that fits the go
// line however many newer ones do not, in at most maxCompatProbes reads,
// and that a newer version guget did not read is Unchecked, neither offered
// nor called Incompatible.
func TestGoLineSearch(t *testing.T) {
	const path = "github.com/acme/busy"
	for _, tt := range []struct {
		name     string
		versions int
		fits     func(minor int) bool
		want     string // what u offers, or "" for nothing
		reads    int    // exactly, or 0 for any number within the limit
	}{
		{"newest fits", 40, func(int) bool { return true }, "v1.39.0", 1},
		{"third fits", 40, func(m int) bool { return m <= 37 }, "v1.37.0", 3},
		{"far down", 60, func(m int) bool { return m <= 22 }, "v1.22.0", 0},
		{"only the oldest newer one", 60, func(m int) bool { return m <= 1 }, "v1.1.0", 0},
		{"none but the current one", 60, func(m int) bool { return m == 0 }, "", 0},
		{"many versions", 3000, func(m int) bool { return m <= 1234 }, "v1.1234.0", 0},
		// A go line that fell again: the halves land on 1.5.0, and the
		// reads left find the newer 1.11.0.
		{"go line that fell", 17, func(m int) bool { return m <= 5 || m == 11 }, "v1.11.0", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			lib := fakeModule{mods: map[string]string{}}
			for minor := range tt.versions {
				v := fmt.Sprintf("v1.%d.0", minor)
				lib.list = append(lib.list, v)
				goLine := "1.30"
				if tt.fits(minor) {
					goLine = "1.20"
				}
				lib.mods[v] = "module " + path + "\n\ngo " + goLine + "\n"
			}
			newest := fmt.Sprintf("v1.%d.0", tt.versions-1)
			proxy, srv := newFakeProxy(t, map[string]fakeModule{path: lib})
			a := New(Options{HTTP: srv.Client(), Proxy: srv.URL, Env: envOf(nil), OSV: osv.New(osv.Options{HTTP: failingDoer{t}})})
			project := managerProject(t, a, "module m\n\ngo 1.21\n\nrequire "+path+" v1.0.0\n")
			r := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{project})[0][0]
			if r.Err != "" {
				t.Fatal(r.Err)
			}
			offer := offerAt("v1.0.0", r)
			if offer.Update != tt.want {
				t.Errorf("u offers %q, want %q", offer.Update, tt.want)
			}
			if offer.Latest != newest {
				t.Errorf("a offers %q, want %q", offer.Latest, newest)
			}
			proxy.mu.Lock()
			defer proxy.mu.Unlock()
			reads := 0
			for minor, v := range lib.list {
				n := proxy.hits["/"+path+"/@v/"+v+".mod"]
				reads += n
				at := slices.IndexFunc(r.Versions, func(pv ecosystem.PublishedVersion) bool { return pv.Version == v })
				want := ecosystem.CompatUnknown
				switch {
				case n > 0 && tt.fits(minor):
					want = ecosystem.Compatible
				case n > 0:
					want = ecosystem.Incompatible
				case semver.Compare(v, firstOf(tt.want, "v1.0.0")) > 0:
					want = ecosystem.Unchecked
				}
				// The proxy serves the newest go.mod for retractions too.
				if got := r.Versions[at].Compat; got != want {
					t.Errorf("%s (read %d times) is %s, want %s", v, n, got, want)
				}
			}
			if reads > maxCompatProbes || tt.reads != 0 && reads != tt.reads {
				t.Errorf("read %d go.mod files, want %d (at most %d)", reads, tt.reads, maxCompatProbes)
			}
		})
	}
}

// TestGoLinePrereleasePastSearch checks that a prerelease newer than the
// version found is Unchecked, so that the compatible policy does not offer
// it either.
func TestGoLinePrereleasePastSearch(t *testing.T) {
	const path = "github.com/acme/pre"
	lib := fakeModule{list: []string{"v1.0.0", "v1.1.0", "v1.2.0", "v1.3.0-rc.1"}, mods: map[string]string{
		"v1.1.0": "module " + path + "\n\ngo 1.20\n",
		"v1.2.0": "module " + path + "\n\ngo 1.30\n",
	}}
	_, srv := newFakeProxy(t, map[string]fakeModule{path: lib})
	a := New(Options{HTTP: srv.Client(), Proxy: srv.URL, Env: envOf(nil), OSV: osv.New(osv.Options{HTTP: failingDoer{t}})})
	project := managerProject(t, a, "module m\n\ngo 1.21\n\nrequire "+path+" v1.0.0\n")
	r := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{project})[0][0]
	if r.Err != "" || r.Versions[0].Version != "v1.3.0-rc.1" || r.Versions[0].Compat != ecosystem.Unchecked {
		t.Errorf("err %q, newest %+v", r.Err, r.Versions[0])
	}
	if got := offerAt("v1.0.0", r).Update; got != "v1.1.0" {
		t.Errorf("u offers %q", got)
	}
}

func TestFileProxy(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"github.com/acme/lib/@v/list":       "v1.0.0\nv1.1.0\n",
		"github.com/acme/lib/@v/v1.1.0.mod": "module github.com/acme/lib\n",
	})
	u := "file://" + filepath.ToSlash(dir)
	if !strings.HasPrefix(filepath.ToSlash(dir), "/") {
		u = "file:///" + filepath.ToSlash(dir)
	}
	a := New(Options{Env: envOf(map[string]string{"GOPROXY": u}), OSV: osv.New(osv.Options{HTTP: failingDoer{t}})})
	project := managerProject(t, a, "module m\n\nrequire github.com/acme/lib v1.0.0\n")
	if r := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{project})[0][0]; r.Err != "" || latestFor("v1.0.0", r) != "v1.1.0" {
		t.Errorf("got %+v", r)
	}
}
