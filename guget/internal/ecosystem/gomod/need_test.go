package gomod

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// RaiseToNeed gives the lowest version go accepts in each go.mod, and says when
// a workspace builds with a higher one all the same.
func TestRaiseToNeed(t *testing.T) {
	const (
		lib  = "require example.com/lib v1.0.0\n" // needs leaf v1.2.0
		leaf = "require example.com/leaf "
		work = "go 1.22\n\nuse (\n\t./m\n\t./n\n)\n"
	)
	mod := func(name, body string) string { return "module example.com/" + name + "\n\ngo 1.22\n\n" + body }
	cache := writeModCache(t, map[string]string{
		"example.com/lib@v1.0.0":  mod("lib", leaf+"v1.2.0\n"),
		"example.com/lib@v1.1.0":  mod("lib", leaf+"v1.4.0\n"),
		"example.com/leaf@v1.0.0": mod("leaf", ""),
		"example.com/leaf@v1.1.0": mod("leaf", ""),
		"example.com/leaf@v1.2.0": mod("leaf", ""),
		"example.com/leaf@v1.3.0": mod("leaf", ""),
		"example.com/leaf@v1.4.0": mod("leaf", ""),
		// v1.5.0 needs a lib that needs v1.4.0, which only it brings in.
		"example.com/leaf@v1.5.0":  mod("leaf", "require example.com/lib v1.1.0\n"),
		"example.com/other@v1.0.0": mod("other", ""),
	})
	for _, tc := range []struct {
		name  string
		files map[string]string
		env   map[string]string
		want  ecosystem.Needed // of m
	}{
		{name: "nothing needs more", files: map[string]string{"m/go.mod": mod("m", leaf+"v1.3.0\n")},
			want: ecosystem.Needed{Version: "v1.1.0", Has: "v1.3.0"}},
		{name: "another module needs more", files: map[string]string{"m/go.mod": mod("m", lib+leaf+"v1.3.0\n")},
			want: ecosystem.Needed{Version: "v1.2.0", By: "example.com/lib v1.0.0", Has: "v1.3.0"}},
		{name: "without a line", files: map[string]string{"m/go.mod": mod("m", lib)},
			want: ecosystem.Needed{Version: "v1.2.0", By: "example.com/lib v1.0.0", Selected: "v1.2.0"}},
		{name: "with a replace", files: map[string]string{"m/go.mod": mod("m", lib+"replace example.com/leaf => example.com/leaf v1.0.0\n")},
			want: ecosystem.Needed{Version: "v1.2.0", By: "example.com/lib v1.0.0", Selected: "v1.2.0"}},
		{name: "only the version it has now brings the need in", files: map[string]string{"m/go.mod": mod("m", leaf+"v1.5.0\n")},
			want: ecosystem.Needed{Version: "v1.1.0", Has: "v1.5.0"}},
		{name: "another member requires more", files: map[string]string{"go.work": work, "m/go.mod": mod("m", leaf+"v1.3.0\n"), "n/go.mod": mod("n", leaf+"v1.3.0\n")},
			want: ecosystem.Needed{Version: "v1.1.0", Has: "v1.3.0", Used: "v1.3.0", UsedBy: "example.com/n", Workspace: "go.work"}},
		{name: "another member needs more", files: map[string]string{"go.work": work, "m/go.mod": mod("m", leaf+"v1.3.0\n"), "n/go.mod": mod("n", lib)},
			want: ecosystem.Needed{Version: "v1.1.0", Has: "v1.3.0", Used: "v1.2.0", UsedBy: "example.com/lib v1.0.0", Workspace: "go.work"}},
		{name: "the member's own graph needs more", files: map[string]string{"go.work": work, "m/go.mod": mod("m", lib+leaf+"v1.3.0\n"), "n/go.mod": mod("n", "")},
			want: ecosystem.Needed{Version: "v1.2.0", By: "example.com/lib v1.0.0", Has: "v1.3.0"}},
		{name: "GOWORK=off", env: map[string]string{"GOWORK": "off"}, files: map[string]string{"go.work": work, "m/go.mod": mod("m", leaf+"v1.3.0\n"), "n/go.mod": mod("n", lib)},
			want: ecosystem.Needed{Version: "v1.1.0", Has: "v1.3.0"}},
		{name: "go.work replaces it", files: map[string]string{"go.work": work + "\nreplace example.com/leaf => example.com/leaf v1.0.0\n", "m/go.mod": mod("m", ""), "n/go.mod": mod("n", lib)},
			want: ecosystem.Needed{Version: "v1.1.0"}},
		{name: "a go.work that does not use it", files: map[string]string{"go.work": strings.Replace(work, "\t./m\n", "", 1), "m/go.mod": mod("m", leaf+"v1.3.0\n"), "n/go.mod": mod("n", lib)},
			want: ecosystem.Needed{Version: "v1.1.0", Has: "v1.3.0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeTree(t, tc.files)
			env := map[string]string{"GOMODCACHE": cache, "GOPROXY": "off"}
			for k, v := range tc.env {
				env[k] = v
			}
			a := New(Options{Env: envOf(env)})
			// The go.work is above the folder guget was pointed at.
			project := loadOne(t, filepath.Join(dir, "m"), "go.mod")
			got := a.RaiseToNeed(context.Background(), []ecosystem.Project{project}, "example.com/leaf", "v1.1.0")[0]
			if len(got.Unchecked) > 0 {
				t.Fatalf("unchecked: %v", got.Unchecked)
			}
			if tc.want.Workspace != "" {
				tc.want.Workspace = filepath.Join(dir, tc.want.Workspace)
			}
			if !got.Declares || got.Version != tc.want.Version || got.By != tc.want.By || got.Has != tc.want.Has || got.Selected != tc.want.Selected ||
				got.Used != tc.want.Used || got.UsedBy != tc.want.UsedBy || got.Workspace != tc.want.Workspace {
				t.Errorf("got  %+v\nwant %+v", got, tc.want)
			}
		})
	}
	t.Run("members named together", func(t *testing.T) {
		dir := writeTree(t, map[string]string{"go.work": work, "m/go.mod": mod("m", leaf+"v1.3.0\n"), "n/go.mod": mod("n", leaf+"v1.3.0\n")})
		a := New(Options{Env: envOf(map[string]string{"GOMODCACHE": cache, "GOPROXY": "off"})})
		both := []ecosystem.Project{loadOne(t, filepath.Join(dir, "m"), "go.mod"), loadOne(t, filepath.Join(dir, "n"), "go.mod")}
		for i, got := range a.RaiseToNeed(context.Background(), both, "example.com/leaf", "v1.1.0") {
			if got.Version != "v1.1.0" || got.Used != "" {
				t.Errorf("%d: %+v", i, got)
			}
		}
	})
	t.Run("a graph that cannot be read", func(t *testing.T) {
		dir := writeTree(t, map[string]string{"go.work": work, "m/go.mod": mod("m", leaf+"v1.3.0\n"), "n/go.mod": mod("n", "require example.com/gone v1.0.0\n")})
		a := New(Options{Env: envOf(map[string]string{"GOMODCACHE": cache, "GOPROXY": "off"})})
		got := a.RaiseToNeed(context.Background(), []ecosystem.Project{loadOne(t, filepath.Join(dir, "m"), "go.mod")}, "example.com/leaf", "v1.1.0")[0]
		if got.Version != "v1.1.0" || len(got.Unchecked) != 1 || got.Unchecked[filepath.Join(dir, "go.work")] == nil {
			t.Errorf("%+v", got)
		}
	})
}
