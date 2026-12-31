package gomod

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// A go line that cannot rise leaves go.sum to restore and go.mod with the
// user's edit: in a workspace whose go.work names an older go, and where
// GOTOOLCHAIN keeps an older go command. A newer one, or one that may
// switch, holds nothing.
func TestGoLineHeld(t *testing.T) {
	srv := httptest.NewServer(sumProxy{modules: sumUniverse()})
	t.Cleanup(srv.Close)
	for _, tc := range []struct {
		name, work, toolchain, release, why string
	}{
		{name: "free"},
		{name: "work", work: "go 1.22\n\nuse .\n", why: "go.work needs go raised to 1.23"},
		{name: "work without go", work: "use .\n", why: "go.work needs go raised to 1.23"},
		{name: "work new enough", work: "go 1.23\n\nuse .\n"},
		{name: "local", toolchain: "local", release: "go1.22.12\ntime 2025-02-04T00:00:00Z\n", why: "go.mod needs go 1.23; GOTOOLCHAIN has go 1.22.12"},
		{name: "local newer patch", toolchain: "local", release: "go1.23.9\n"},
		{name: "local newer", toolchain: "local", release: "go1.99.0\n"},
		{name: "local unknown", toolchain: "local"},
		{name: "local or newer", toolchain: "local+auto", release: "go1.22.12\n"},
		{name: "named", toolchain: "go1.22.5", why: "go.mod needs go 1.23; GOTOOLCHAIN has go 1.22.5"},
		{name: "named or newer", toolchain: "go1.22.5+path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, home, goroot := t.TempDir(), t.TempDir(), t.TempDir()
			before := gomodFile("example.com/m", "1.22", "example.com/a v1.0.0") + "\nrequire example.com/b v1.0.0 // indirect\n"
			writeFiles(t, dir, map[string]string{"go.mod": before, "go.sum": "", "main.go": goFile("main", "example.com/a")})
			if tc.work != "" {
				writeFiles(t, dir, map[string]string{"go.work": tc.work})
			}
			env := map[string]string{"GOPROXY": srv.URL, "GOSUMDB": "off", "HOME": home, "GOPATH": filepath.Join(home, "gopath"),
				"GOMODCACHE": filepath.Join(home, "modcache"), "GOTOOLCHAIN": tc.toolchain}
			if tc.release != "" {
				writeFiles(t, goroot, map[string]string{"VERSION": tc.release, "pkg/tool/x": ""})
				env["GOROOT"] = goroot
			}
			a, ctx := New(Options{Env: envOf(env)}), context.Background()
			projects, _ := a.Load(dir, []string{filepath.Join(dir, "go.mod")})
			up := bump("example.com/a", "v1.3.0")(t, a, projects[0])
			var settled edit.Change
			_, _, ok, why, err := a.WriteLock(ecosystem.WithSettled(ctx, &settled), filepath.Join(dir, "go.sum"), up.Changes, up.Lock)
			if err != nil || why != tc.why || ok != (tc.why == "") {
				t.Fatalf("WriteLock: ok %v, why %q, err %v; want why %q", ok, why, err, tc.why)
			}
			goLine := "1.23"
			if tc.why != "" {
				goLine = "1.22"
			}
			want := gomodFile("example.com/m", goLine, "example.com/a v1.3.0") + "\nrequire example.com/b v1.0.0 // indirect\n"
			got := string(up.Changes[0].After)
			if settled.Path != "" {
				got, want = string(settled.After), "module example.com/m\n\ngo 1.23\n\nrequire example.com/a v1.3.0\n\nrequire example.com/b v1.0.0 // indirect\n"
			}
			if got != want {
				t.Errorf("go.mod:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

// A caller that takes no rewritten go.mod gets no go.sum that would not fit
// the go.mod it writes.
func TestWriteLockWithoutSettle(t *testing.T) {
	srv := httptest.NewServer(sumProxy{modules: sumUniverse()})
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"go.mod": gomodFile("example.com/m", "1.22", "example.com/a v1.0.0", "example.com/c v1.0.0"), "go.sum": "", "main.go": goFile("main", "example.com/a")})
	a := sumTestAdapter(t, srv.URL)
	projects, _ := a.Load(dir, []string{filepath.Join(dir, "go.mod")})
	up := bump("example.com/a", "v1.1.0")(t, a, projects[0])
	if _, _, ok, why, err := a.WriteLock(context.Background(), filepath.Join(dir, "go.sum"), up.Changes, up.Lock); ok || err != nil || why != "go mod tidy would rewrite go.mod" {
		t.Fatalf("WriteLock: ok %v, why %q, err %v", ok, why, err)
	}
}
