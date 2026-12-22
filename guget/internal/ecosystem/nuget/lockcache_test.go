package nuget

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
)

func TestLockCacheKeyedOnContent(t *testing.T) {
	dir := t.TempDir()
	project := filepath.Join(dir, "App.csproj")
	config := filepath.Join(dir, "nuget.config")
	write := func(body string) {
		if err := os.WriteFile(config, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	plain := `<configuration><packageSources><clear /><add key="feed" value="https://feed.example/v3/index.json" /></packageSources></configuration>`
	mapped := `<configuration><packageSources><clear /><add key="feed" value="https://feed.example/v3/index.json" /></packageSources>
<packageSourceMapping><packageSource key="feed"><package pattern="Acme.*" /></packageSource></packageSourceMapping></configuration>`
	load := func() (*nugetconfig.PackageSourceMapping, int, []*feed.NugetService) {
		ws, err := nugetconfig.ResolveWorkspace([]nugetconfig.Project{{Path: project}})
		if err != nil {
			t.Fatal(err)
		}
		scope := ws.Mapping.ScopesForPaths(project)[0]
		sources, _ := ws.Mapping.ScopeSources(scope)
		var services []*feed.NugetService
		for _, source := range sources {
			service, err := feed.NewDeferredNugetService(source, sources)
			if err != nil {
				t.Fatal(err)
			}
			services = append(services, service)
		}
		return ws.Mapping, scope, services
	}
	a := &Adapter{}
	folder := filepath.Join(dir, "packages")

	write(plain)
	m1, s1, svc1 := load()
	first := a.lockCacheFor(m1, s1, folder, svc1)
	m2, s2, svc2 := load()
	if m1 == m2 || svc1[0] == svc2[0] {
		t.Fatal("reload should make new mapping and services")
	}
	if got := a.lockCacheFor(m2, s2, folder, svc2); got != first {
		t.Error("an equal mapping after a reload makes a new cache")
	}
	if got := a.lockCacheFor(m2, s2, filepath.Join(dir, "other"), svc2); got == first {
		t.Error("another packages folder shares the cache")
	}

	write(mapped)
	m3, s3, svc3 := load()
	if got := a.lockCacheFor(m3, s3, folder, svc3); got == first {
		t.Error("an edited mapping shares the cache")
	}

	for _, c := range a.lockCaches {
		c.made = time.Now().Add(-2 * lockCacheTTL)
	}
	write(plain)
	m4, s4, svc4 := load()
	fresh := a.lockCacheFor(m4, s4, folder, svc4)
	if fresh == first {
		t.Error("an expired cache is reused")
	}
	if len(a.lockCaches) != 1 {
		t.Errorf("expired caches are kept: %d caches", len(a.lockCaches))
	}
}
