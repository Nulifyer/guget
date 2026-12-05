package gomod

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

func TestGoListFallback(t *testing.T) {
	var mu sync.Mutex
	var ran []ecosystem.Command
	run := func(_ context.Context, c ecosystem.Command) ([]byte, error) {
		mu.Lock()
		ran = append(ran, c)
		mu.Unlock()
		switch c.Argv[len(c.Argv)-1] {
		case "corp.example/lib@latest":
			return []byte(`{"Path":"corp.example/lib","Version":"v1.2.0","Versions":["v1.0.0","v1.1.0","v1.2.0","v2.0.0+incompatible"],"Deprecated":"use corp.example/lib2"}`), nil
		case "corp.example/untagged@latest":
			return []byte(`{"Path":"corp.example/untagged","Version":"v0.0.0-20240102030405-abcdefabcdef"}`), nil
		}
		return nil, errors.New("go list -m: module corp.example/gone: git ls-remote: exit status 128\nfatal: could not read Username")
	}
	mod := "module m\n\nrequire (\n\tcorp.example/lib v1.0.0\n\tcorp.example/untagged v0.0.0-20230101000000-aaaaaaaaaaaa\n\tcorp.example/gone v1.0.0\n)\n"
	for _, tt := range []struct {
		name string
		env  map[string]string
		opt  bool
	}{
		{"GUGET_GO_LIST", map[string]string{"GOPRIVATE": "corp.example", GoListEnv: "1"}, false},
		{"Options.GoList", map[string]string{"GOPRIVATE": "corp.example"}, true},
		{"GOPROXY direct", map[string]string{"GOPROXY": "direct", "GOSUMDB": "off"}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ran = nil
			a := New(Options{Env: envOf(tt.env), GoList: tt.opt, Run: run, HTTP: failingDoer{t}, OSV: osv.New(osv.Options{HTTP: failingDoer{t}})})
			project := managerProject(t, a, mod)
			res := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{project})[0]
			// Only u's choice: a, from updates.Choose, does not leave out
			// +incompatible versions as the go command does.
			type view struct{ Wanted, Deprecated, Source, Err string }
			got := []view{}
			for j, r := range res {
				current := project.Dependencies[j].Resolved
				got = append(got, view{wantedFor(current, r), r.Deprecated, r.Source, r.Err})
			}
			want := []view{
				{"v1.2.0", "use corp.example/lib2", "go list", ""},
				{"v0.0.0-20240102030405-abcdefabcdef", "", "go list", ""},
				{Err: "go list: go list -m: module corp.example/gone: git ls-remote: exit status 128"},
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("got\n%+v\nwant\n%+v", got, want)
			}
			c := ran[0]
			if c.Dir != filepath.Dir(project.Manifest) || !reflect.DeepEqual(c.Argv[:6], []string{"go", "list", "-m", "-u", "-versions", "-json"}) ||
				strings.Join(c.Env, " ") != "GOTOOLCHAIN=local GOFLAGS=-mod=mod GOWORK=off" {
				t.Errorf("ran %+v", c)
			}
			info, err := a.Package(context.Background(), project, "corp.example/lib")
			if err != nil || info.Source != "go list" || len(info.Versions) != 4 || info.Versions[1].Version != "v1.2.0" {
				t.Errorf("Package = %+v, %v", info, err)
			}
			if n := len(ran); n != 3 {
				t.Errorf("go list ran %d times; Package should reuse Assess's answer", n)
			}
		})
	}
	off := New(Options{Env: envOf(map[string]string{"GOPRIVATE": "corp.example"}), Run: func(context.Context, ecosystem.Command) ([]byte, error) {
		t.Error("go list ran without the opt-in")
		return nil, errors.New("no")
	}, OSV: osv.New(osv.Options{HTTP: failingDoer{t}})})
	project := managerProject(t, off, mod)
	if r := ecosystem.AssessAll(context.Background(), off, []ecosystem.Project{project})[0][0]; r.Err != "private module (GOPRIVATE); guget does not fetch it" {
		t.Errorf("without the opt-in: %+v", r)
	}
}

// TestGoListKeepsPrivatePathsPrivate: guget does not ask the go command
// about a private module when the go command would send its path to the
// public proxy or the public checksum database.
func TestGoListKeepsPrivatePathsPrivate(t *testing.T) {
	_, corp := newFakeProxy(t, nil)
	for _, tt := range []struct {
		name string
		env  map[string]string
		safe bool
	}{
		{"GOPRIVATE, direct", map[string]string{"GOPRIVATE": "corp.example", "GOSUMDB": "sum.golang.org"}, true},
		{"GONOPROXY only, checksum database on", map[string]string{"GONOPROXY": "corp.example", "GOSUMDB": "sum.golang.org"}, false},
		{"GONOPROXY only, GOSUMDB off", map[string]string{"GONOPROXY": "corp.example", "GOSUMDB": "off"}, true},
		{"public proxy after the corporate one", map[string]string{"GOPRIVATE": "corp.example", "GONOPROXY": "none.example",
			"GOPROXY": corp.URL + ",https://proxy.golang.org,direct", "GOSUMDB": "sum.golang.org"}, false},
		{"corporate proxy then direct", map[string]string{"GOPRIVATE": "corp.example", "GONOPROXY": "none.example",
			"GOPROXY": corp.URL + ",direct", "GOSUMDB": "sum.golang.org"}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.env[GoListEnv] = "1"
			ran := false
			a := New(Options{HTTP: corp.Client(), Env: envOf(tt.env), OSV: osv.New(osv.Options{HTTP: failingDoer{t}}),
				Run: func(context.Context, ecosystem.Command) ([]byte, error) {
					ran = true
					return []byte(`{"Path":"corp.example/lib","Version":"v1.0.0","Versions":["v1.0.0"]}`), nil
				}})
			project := managerProject(t, a, "module m\n\nrequire corp.example/lib v1.0.0\n")
			r := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{project})[0][0]
			if ran != tt.safe || (r.Err == "") != tt.safe {
				t.Errorf("go list ran: %v; result %+v", ran, r)
			}
		})
	}
}

// TestGoListIncompatibleLatest: for a module the go command answers, a
// follows the go command's @latest about +incompatible versions, as it
// does through a proxy (TestAssessIncompatibleLatestFollowsTheGoCommand).
func TestGoListIncompatibleLatest(t *testing.T) {
	versions := `"Versions":["v1.0.0","v1.1.0","v2.0.0+incompatible","v3.0.0+incompatible"]`
	run := func(_ context.Context, c ecosystem.Command) ([]byte, error) {
		switch c.Argv[len(c.Argv)-1] {
		case "corp.example/legacy@latest":
			return []byte(`{"Path":"corp.example/legacy","Version":"v3.0.0+incompatible",` + versions + `}`), nil
		case "corp.example/moved@latest":
			return []byte(`{"Path":"corp.example/moved","Version":"v1.1.0",` + versions + `}`), nil
		}
		return nil, errors.New("unexpected " + strings.Join(c.Argv, " "))
	}
	a := New(Options{Env: envOf(map[string]string{"GOPRIVATE": "corp.example"}), GoList: true, Run: run, HTTP: failingDoer{t}, OSV: osv.New(osv.Options{HTTP: failingDoer{t}})})
	project := managerProject(t, a, "module m\n\nrequire (\n\tcorp.example/legacy v1.0.0\n\tcorp.example/moved v1.0.0\n)\n")
	res := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{project})[0]
	want := map[string]struct{ u, a string }{
		"corp.example/legacy": {"v1.1.0", "v3.0.0+incompatible"},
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
