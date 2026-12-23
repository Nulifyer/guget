package npm

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, text := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// In a member's directory, Load reads the workspace above it for its
// lockfile, catalogs and links, and returns the member alone.
func TestLoadFindsTheWorkspaceAbove(t *testing.T) {
	root := writeTree(t, map[string]string{
		"pnpm-workspace.yaml":      "packages:\n  - apps/*\ncatalog:\n  vitest: ^1.0.0\n",
		"package.json":             `{"name":"root"}`,
		"pnpm-lock.yaml":           "lockfileVersion: '9.0'\ncatalogs:\n  default:\n    vitest:\n      specifier: ^1.0.0\n      version: 1.6.1\nimporters:\n  apps/web:\n    dependencies:\n      ui:\n        specifier: workspace:*\n        version: link:../ui\n      vitest:\n        specifier: 'catalog:'\n        version: 1.6.1\n",
		"apps/web/package.json":    `{"name":"web","dependencies":{"vitest":"catalog:","ui":"workspace:*"}}`,
		"apps/ui/package.json":     `{"name":"ui","version":"2.0.0","engines":{"node":">=18"},"dependencies":{"vitest":"catalog:"}}`,
		"other/package.json":       `{"name":"other","dependencies":{"a":"^1.0.0"}}`,
		"apps/deep/x/package.json": `{"name":"x","dependencies":{"a":"^1.0.0"}}`,
	})
	a := New(Options{Home: t.TempDir(), Env: envMap(nil)})
	load := func(dir string) ecosystem.Project {
		t.Helper()
		dir = filepath.Join(root, filepath.FromSlash(dir))
		projects, warnings := a.Load(dir, []string{filepath.Join(dir, "package.json")})
		if len(projects) != 1 || len(warnings) > 0 {
			t.Fatalf("%s: %d projects, %q", dir, len(projects), warnings)
		}
		return projects[0]
	}
	web := load("apps/web")
	vitest, ui := web.Dependencies[0], web.Dependencies[1]
	if web.Tool != "pnpm" || web.Lockfile != filepath.Join(root, "pnpm-lock.yaml") || web.WorkspaceRoot != filepath.Join(root, "package.json") {
		t.Errorf("tool %s, lockfile %s, workspace %s", web.Tool, web.Lockfile, web.WorkspaceRoot)
	}
	if vitest.EffectiveSpec != "^1.0.0" || vitest.Resolved != "1.6.1" || vitest.VersionOwner != filepath.Join(root, "pnpm-workspace.yaml") || !vitest.Edit.Supported {
		t.Errorf("vitest %+v", vitest)
	}
	if ui.Resolved != "2.0.0" || ui.Edit.Supported {
		t.Errorf("ui %+v", ui)
	}
	// The lockfile's writer needs every member, and the catalog's version
	// is also that of ui, which runs on Node.js 18.
	if n := len(a.membersOf(root)); n != 3 {
		t.Errorf("%d members", n)
	}
	if floor := a.nodeFor(web, vitest); floor == nil || floor.of != "ui" || floor.oldest.Major != 18 {
		t.Errorf("Node.js floor %+v", floor)
	}
	// Neither is a member.
	for _, dir := range []string{"other", "apps/deep/x"} {
		if p := load(dir); p.WorkspaceRoot != "" || p.Lockfile != "" {
			t.Errorf("%s: workspace %q, lockfile %q", dir, p.WorkspaceRoot, p.Lockfile)
		}
	}
}

// With sharedWorkspaceLockfile: false each member's versions come from its
// own lockfile, from the root as from its directory; guget leaves it to
// pnpm, as the catalogs and overrides are the workspace's.
func TestMembersCanHaveTheirOwnLockfiles(t *testing.T) {
	root := writeTree(t, map[string]string{
		"pnpm-workspace.yaml": "packages:\n  - a\nsharedWorkspaceLockfile: false\n",
		"package.json":        `{"name":"root"}`,
		"pnpm-lock.yaml":      "lockfileVersion: '9.0'\nimporters:\n  .: {}\n",
		"a/package.json":      `{"name":"a","dependencies":{"ms":"^1.0.0"}}`,
		"a/pnpm-lock.yaml":    "lockfileVersion: '9.0'\nimporters:\n  .:\n    dependencies:\n      ms:\n        specifier: ^1.0.0\n        version: 1.0.0\n",
	})
	a, own := New(Options{Home: t.TempDir(), Env: envMap(nil)}), filepath.Join(root, "a", "pnpm-lock.yaml")
	for dir, files := range map[string][]string{root: {"package.json", "pnpm-workspace.yaml"}, filepath.Join(root, "a"): {"package.json"}} {
		for i := range files {
			files[i] = filepath.Join(dir, files[i])
		}
		projects, warnings := a.Load(dir, files)
		p := projects[0] // a/package.json comes before package.json
		if len(warnings) > 0 || p.Name != "a" || p.Lockfile != own || p.Dependencies[0].Resolved != "1.0.0" {
			t.Errorf("%s: %+v, %q", dir, p, warnings)
		}
	}
	if _, _, ok, why, err := writePnpmLock(context.Background(), a, own, os.ReadFile, nil); ok || err != nil || why != "pnpm-workspace.yaml sets sharedWorkspaceLockfile" {
		t.Errorf("written %v, %q, %v", ok, why, err)
	}
}
