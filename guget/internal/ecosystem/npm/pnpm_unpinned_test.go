package npm

import (
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// A pnpm project that pins no pnpm version may be installed by pnpm 10,
// which reads npm_config_registry, npm's global npmrc, and member .npmrc
// files. A registry set only there must still keep names off npmjs.
func TestUnpinnedPnpmKeepsPrivateRoutes(t *testing.T) {
	files := map[string]string{
		"package.json":              `{"name":"r"}`,
		"pnpm-workspace.yaml":       "packages:\n  - packages/*\n",
		".npmrc":                    "@root:registry=https://root.example/\n",
		"packages/app/package.json": `{"name":"app","dependencies":{"internal-lib":"^1.0.0","@member/x":"^1.0.0","@root/y":"^1.0.0"}}`,
		"packages/app/.npmrc":       "@member:registry=https://member.example/\n",
	}
	root := t.TempDir()
	writeFiles(t, root, files)
	a := New(Options{Home: t.TempDir(), Env: envMap(map[string]string{"npm_config_registry": "https://npm.corp.example/"})})
	p := loadDir(t, a, root)["packages/app/package.json"]
	cfg := a.client.projectConfig(p)

	for name, want := range map[string]string{
		"internal-lib": "https://npm.corp.example/",
		"@member/x":    "https://member.example/",
		"@root/y":      "https://root.example/",
	} {
		reg := cfg.registryFor(name)
		if reg != want {
			t.Errorf("registryFor(%s) = %s, want %s", name, reg, want)
		}
		if publicPackage(cfg, reg, name) {
			t.Errorf("%s counts as public", name)
		}
	}
	if cfg.gate.min != 24*time.Hour {
		t.Errorf("release age = %v, want pnpm 11's default of a day", cfg.gate.min)
	}
	if !slices.Contains(p.Inputs, filepath.Join(root, "pnpm-workspace.yaml")) || !slices.Contains(p.Inputs, filepath.Join(root, "packages", "app", ".npmrc")) {
		t.Errorf("inputs = %q, want both pnpm 10 and pnpm 11 files", p.Inputs)
	}

	// pnpm 11's own routes still apply when pnpm 10's reading is public.
	root = t.TempDir()
	writeFiles(t, root, map[string]string{
		"package.json":        `{"name":"r","dependencies":{"@corp/a":"^1.0.0"}}`,
		"pnpm-workspace.yaml": "registries:\n  \"@corp\": https://corp.example/\n",
	})
	a = New(Options{Home: t.TempDir(), Env: envMap(nil)})
	cfg = a.client.projectConfig(loadDir(t, a, root)["package.json"])
	if got := cfg.registryFor("@corp/a"); got != "https://corp.example/" {
		t.Errorf("pnpm-workspace.yaml route: registryFor(@corp/a) = %s", got)
	}
	if cfg.registry != DefaultRegistry {
		t.Errorf("registry = %s, want npmjs when nothing names another", cfg.registry)
	}
}
