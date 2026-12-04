package npm

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

func TestRolesFollowSections(t *testing.T) {
	_, got := loadScenario(t, "aspnet-react")
	client := got["ClientApp/package.json"]
	for _, tc := range []struct {
		kind, name string
		role       ecosystem.Role
	}{
		{"dependencies", "react", ecosystem.RoleRuntime},
		{"devDependencies", "vite", ecosystem.RoleDev},
		{"optionalDependencies", "fsevents", ecosystem.RoleOptional},
	} {
		if d := findDep(t, client, tc.kind, tc.name); d.Role != tc.role || d.Kind != tc.kind {
			t.Errorf("%s %s: role %q kind %q", tc.kind, tc.name, d.Role, d.Kind)
		}
	}
	_, got = loadScenario(t, "npm-workspaces")
	if d := findDep(t, got["packages/core/package.json"], "peerDependencies", "debug"); d.Role != ecosystem.RolePeer {
		t.Errorf("peer debug role = %q", d.Role)
	}
}

func TestViaAndVersionRef(t *testing.T) {
	_, pnpm := loadScenario(t, "pnpm-workspace")
	app := pnpm["packages/app/package.json"]
	if d := findDep(t, app, "dependencies", "zod"); d.Via != ecosystem.ViaCatalog || d.VersionRef != "zod" || d.Spec != "catalog:" || d.EffectiveSpec != "^3.22.0" {
		t.Errorf("pnpm catalog zod = %+v", d)
	}
	if d := findDep(t, app, "dependencies", "express"); d.Via != "" || d.VersionRef != "" {
		t.Errorf("a version written on the declaration has no Via: %+v", d)
	}

	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		".yarnrc.yml":  "catalogs:\n  legacy:\n    lodash: ^4.17.0\n",
		"package.json": `{"name":"b","packageManager":"yarn@4.10.3","dependencies":{"lodash":"catalog:legacy","left-pad":"^1.0.0"},"resolutions":{"**/left-pad":"1.3.0"}}`,
	})
	a := New(Options{Home: t.TempDir(), Env: envMap(nil)})
	p := loadDir(t, a, root)["package.json"]
	if d := findDep(t, p, "dependencies", "lodash"); d.Via != ecosystem.ViaCatalog || d.VersionRef != "legacy/lodash" {
		t.Errorf("named catalog = via %q ref %q", d.Via, d.VersionRef)
	}
	if d := findDep(t, p, "dependencies", "left-pad"); d.Via != ecosystem.ViaOverride || d.VersionRef != "**/left-pad" || d.Spec != "^1.0.0" || d.EffectiveSpec != "1.3.0" {
		t.Errorf("resolution = %+v", d)
	}
}

func TestProjectInputs(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	writeFiles(t, root, map[string]string{
		"pnpm-workspace.yaml":       "packages:\n  - packages/*\n",
		"package.json":              `{"name":"root"}`,
		"pnpm-lock.yaml":            "lockfileVersion: '9.0'\n",
		"packages/app/package.json": `{"name":"app","dependencies":{"zod":"^3.0.0"}}`,
		"berry/package.json":        `{"name":"berry","packageManager":"yarn@4.5.0"}`,
		"bunny/package.json":        `{"name":"bunny","packageManager":"bun@1.2.0"}`,
	})
	a := New(Options{Home: home, Env: envMap(nil)})
	projects := loadDir(t, a, root)
	j := func(parts ...string) string { return filepath.Join(append([]string{root}, parts...)...) }

	app := projects["packages/app/package.json"].Inputs
	for _, want := range []string{
		j("packages", "app", "package.json"), j("pnpm-lock.yaml"), j("pnpm-workspace.yaml"), j("package.json"),
		j("package-lock.json"), // not there yet, but would change the tool
		j(".npmrc"), j("packages", "app", ".npmrc"), filepath.Join(home, ".npmrc"),
	} {
		if !slices.Contains(app, want) {
			t.Errorf("pnpm member inputs lack %s: %q", want, app)
		}
	}
	if !slices.IsSorted(app) {
		t.Errorf("inputs are not sorted: %q", app)
	}

	berry := projects["berry/package.json"].Inputs
	if !slices.Contains(berry, j("berry", ".yarnrc.yml")) || !slices.Contains(berry, filepath.Join(home, ".yarnrc.yml")) || slices.Contains(berry, j("berry", ".npmrc")) {
		t.Errorf("yarn 2+ inputs = %q; want .yarnrc.yml files and no .npmrc", berry)
	}
	bunny := projects["bunny/package.json"].Inputs
	if !slices.Contains(bunny, j("bunny", "bunfig.toml")) || !slices.Contains(bunny, filepath.Join(home, ".bunfig.toml")) || !slices.Contains(bunny, j("bunny", ".npmrc")) {
		t.Errorf("bun inputs = %q", bunny)
	}
}

func TestInfoAndPackageURL(t *testing.T) {
	a := New(Options{Home: t.TempDir(), Env: envMap(nil)})
	info := a.Info()
	if info.DisplayName != "npm" || !slices.Equal(info.Manifests, []string{"package.json", "pnpm-workspace.yaml"}) || info.Registries["registry.npmjs.org"] != "npmjs" || info.Registries["registry.yarnpkg.com"] != "yarnpkg" {
		t.Errorf("info = %+v", info)
	}
	for _, m := range info.Manifests {
		if !a.Wants(m) {
			t.Errorf("Wants(%s) = false", m)
		}
	}
	for _, tc := range []struct{ source, name, want string }{
		{DefaultRegistry, "@types/node", "https://www.npmjs.com/package/@types/node"},
		{"https://registry.yarnpkg.com", "react", "https://www.npmjs.com/package/react"},
		{"https://npm.internal.example/", "react", ""},
		{"", "react", ""},
	} {
		if got := a.PackageURL(ecosystem.Dependency{Name: tc.name, Source: tc.source}); got != tc.want {
			t.Errorf("PackageURL(%s from %q) = %q, want %q", tc.name, tc.source, got, tc.want)
		}
	}
}
