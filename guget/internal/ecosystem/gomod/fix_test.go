package gomod

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// A module the GOPRIVATE patterns match gets the Source its require gets
// in Load ("direct"), so Assess never names it to a proxy or
// the vulnerability database.
func TestGraphNodesCarryTheirProxy(t *testing.T) {
	dir := writeTree(t, map[string]string{"go.mod": "module example.com/svc\n\ngo 1.24\n\nrequire (\n\tcorp.example/other v1.0.0\n\tgithub.com/pub/a v1.0.0\n)\n"})
	cache := writeModCache(t, map[string]string{
		"corp.example/other@v1.0.0": "module corp.example/other\n\ngo 1.24\n",
		"github.com/pub/a@v1.0.0":   "module github.com/pub/a\n\ngo 1.24\n\nrequire (\n\tcorp.example/secret v0.3.0\n\tgithub.com/pub/b v1.1.0\n)\n",
	})
	_, srv := newFakeProxy(t, nil)
	a := New(Options{HTTP: srv.Client(), Proxy: srv.URL, Env: envOf(map[string]string{"GOPRIVATE": "corp.example", "GOMODCACHE": cache})})
	projects, _ := a.Load(dir, []string{filepath.Join(dir, "go.mod")})
	g, err := a.Graph(context.Background(), projects[0])
	if err != nil {
		t.Fatal(err)
	}
	declared := map[string]string{}
	for _, d := range projects[0].Dependencies {
		declared[d.Name] = d.Source
	}
	if declared["github.com/pub/a"] == declared["corp.example/other"] {
		t.Fatalf("public and private requires share source %q", declared["corp.example/other"])
	}
	for _, n := range g.Nodes {
		want := declared["github.com/pub/a"]
		if strings.HasPrefix(n.Name, "corp.example/") || n.Name == "example.com/svc" {
			want = declared["corp.example/other"]
		}
		if n.Source != want {
			t.Errorf("%s source = %q, want %q", n.Name, n.Source, want)
		}
	}
}

// Override is the require go get module@version leaves: a rewritten
// require when go.mod has one, // indirect included, and a new one
// otherwise.
func TestOverrideRequiresTheModule(t *testing.T) {
	mod := "module example.com/svc\n\ngo 1.24\n\nrequire (\n\tgithub.com/pub/a v1.0.0\n\tgithub.com/pub/b v1.1.0 // indirect\n)\n"
	dir := writeTree(t, map[string]string{"go.mod": mod})
	a := offlineAdapter()
	project := loadOne(t, dir, "go.mod")
	got := planOne(t)(a.Override(context.Background(), nil, project, "github.com/pub/b", "v1.1.4"))
	if want := strings.Replace(mod, "b v1.1.0", "b v1.1.4", 1); got != want {
		t.Errorf("rewrite:\n%s\nwant\n%s", got, want)
	}
	got = planOne(t)(a.Override(context.Background(), nil, project, "github.com/pub/c", "v0.2.0"))
	if !strings.Contains(got, "github.com/pub/c v0.2.0") {
		t.Errorf("add:\n%s", got)
	}
	if _, err := a.LockMove(project, "github.com/pub/b", "v1.1.4"); !errors.Is(err, ecosystem.ErrUnsupportedFix) {
		t.Errorf("LockMove: %v", err)
	}
}
