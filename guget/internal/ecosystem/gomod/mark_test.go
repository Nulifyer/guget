package gomod

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv/osvtest"
)

func TestMarkVersions(t *testing.T) {
	const path = "github.com/acme/lib"
	goMod := func(line string) string { return "module " + path + "\n\ngo " + line + "\n" }
	module := map[string]fakeModule{path: {
		list: []string{"v1.0.0", "v1.1.0", "v1.2.0", "v1.3.0", "v1.4.0"},
		mods: map[string]string{"v1.0.0": goMod("1.18"), "v1.1.0": goMod("1.20"), "v1.2.0": goMod("1.21.0"), "v1.3.0": goMod("1.23.0"), "v1.4.0": goMod("1.25")},
	}}
	const gomod = "module m\n\ngo 1.21\n\nrequire " + path + " v1.0.0\n"
	mark := func(t *testing.T, fake *osvtest.Fake, env map[string]string, declared bool) ecosystem.PackageInfo {
		t.Helper()
		_, srv := newFakeProxy(t, module)
		a := New(Options{HTTP: srv.Client(), Proxy: srv.URL, Env: envOf(env), OSV: fake.Client})
		project := managerProject(t, a, gomod)
		info, err := a.Package(context.Background(), project, path)
		if err != nil {
			t.Fatal(err)
		}
		dep := project.Dependencies[0]
		if !declared {
			dep = ecosystem.Dependency{Name: path, Source: info.Source}
		}
		return a.MarkVersions(context.Background(), project, dep, info)
	}
	public := map[string]string{"GOSUMDB": "sum.golang.org"}
	record := osvtest.Record("GO-1", "Go", path, "0", "1.2.0")
	for _, declared := range []bool{true, false} {
		fake := osvtest.New(t, record)
		info := mark(t, fake, public, declared)
		if got, want := osvtest.Marks(info.Versions), "v1.4.0✗ v1.3.0✗ v1.2.0✓ v1.1.0▲✓ v1.0.0▲✓"; got != want || info.AdvisoryErr != "" {
			t.Errorf("declared %v: marked %q (%s), want %q", declared, got, info.AdvisoryErr, want)
		}
		if got := info.Versions[4].Advisories[0].Fixed; got != "v1.2.0" {
			t.Errorf("fixed in %q", got)
		}
		if got := osvtest.Reason(info.Versions, "v1.4.0"); got != "v1.4.0 needs Go 1.25, but this project's Go is 1.21.0." {
			t.Errorf("reason %q", got)
		}
		if got := fake.Asked(); !slices.Equal(got, []string{"Go:" + path}) {
			t.Errorf("OSV was asked %q", got)
		}
	}
	for _, env := range []map[string]string{
		{"GOSUMDB": "sum.golang.org", "GOPRIVATE": "github.com/acme", "GONOPROXY": "none"}, {"GOSUMDB": "sum.golang.org", "GONOSUMDB": "github.com/acme/*"}, {"GOSUMDB": "off"},
	} {
		for _, declared := range []bool{true, false} {
			fake := osvtest.New(t, record)
			info := mark(t, fake, env, declared)
			if got := fake.Asked(); len(got) != 0 {
				t.Errorf("%v: OSV was asked %q", env, got)
			}
			if !ecosystem.Deliberate(info.AdvisoryErr) || len(info.Versions[4].Advisories) != 0 {
				t.Errorf("%v: %q, %s", env, info.AdvisoryErr, osvtest.Marks(info.Versions))
			}
		}
	}
	info := mark(t, osvtest.Down(t), public, true)
	if got := osvtest.Marks(info.Versions); info.AdvisoryErr == "" || ecosystem.Deliberate(info.AdvisoryErr) || got != "v1.4.0✗ v1.3.0✗ v1.2.0✓ v1.1.0✓ v1.0.0✓" {
		t.Errorf("OSV down: %q, %s", info.AdvisoryErr, got)
	}
}

// A long history is judged by a bounded number of go.mod reads, and what
// they leave out stays unmarked.
func TestMarkVersionsBoundsGoModReads(t *testing.T) {
	const path = "github.com/acme/long"
	lib := fakeModule{mods: map[string]string{}}
	for minor := range 100 {
		v := fmt.Sprintf("v1.%d.0", minor)
		lib.list = append(lib.list, v)
		lib.mods[v] = "module " + path + "\n\ngo 1.21\n"
	}
	proxy, srv := newFakeProxy(t, map[string]fakeModule{path: lib})
	a := New(Options{HTTP: srv.Client(), Proxy: srv.URL, Env: envOf(nil), OSV: osvtest.New(t).Client})
	project := managerProject(t, a, "module m\n\ngo 1.21\n\nrequire "+path+" v1.0.0\n")
	info, err := a.Package(context.Background(), project, path)
	if err != nil {
		t.Fatal(err)
	}
	info = a.MarkVersions(context.Background(), project, project.Dependencies[0], info)
	reads, judged := 0, 0
	for _, pv := range info.Versions {
		reads += proxy.hit("/" + path + "/@v/" + pv.Version + ".mod")
		if pv.Compat == ecosystem.Compatible {
			judged++
		}
	}
	if judged < maxMarkedGoLines || reads > maxCompatProbes+maxMarkedGoLines {
		t.Errorf("%d versions judged with %d reads", judged, reads)
	}
	if got := info.Versions[60]; got.Compat != ecosystem.CompatUnknown {
		t.Errorf("%s was not read but is %v", got.Version, got.Compat)
	}
}
