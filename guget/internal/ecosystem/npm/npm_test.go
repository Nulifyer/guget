package npm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

const scenarios = "../testdata/scenarios"

// walkScenario collects the files the adapter wants, skipping the
// directories guget's workspace walk skips (packages, wwwroot, node_modules),
// so workspace members must come from glob expansion as they do in guget.
func walkScenario(t *testing.T, a ecosystem.Adapter, name string) (string, []string) {
	t.Helper()
	root, err := filepath.Abs(filepath.Join(scenarios, name))
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	err = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "node_modules", "packages", "wwwroot", "bin", "obj":
				return filepath.SkipDir
			}
			return nil
		}
		if a.Wants(d.Name()) {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return root, files
}

func loadScenario(t *testing.T, name string) (string, map[string]ecosystem.Project) {
	t.Helper()
	a := New(Options{Home: t.TempDir(), Env: func(string) string { return "" }})
	root, files := walkScenario(t, a, name)
	projects, warnings := a.Load(root, files)
	if len(warnings) > 0 {
		t.Fatalf("warnings: %v", warnings)
	}
	byManifest := map[string]ecosystem.Project{}
	for _, p := range projects {
		rel, _ := filepath.Rel(root, p.Manifest)
		byManifest[filepath.ToSlash(rel)] = p
	}
	return root, byManifest
}

func findDep(t *testing.T, p ecosystem.Project, kind, name string) ecosystem.Dependency {
	t.Helper()
	for _, d := range p.Dependencies {
		if d.Name == name && d.Kind == kind {
			return d
		}
	}
	t.Fatalf("%s has no %s %s; has %+v", p.Manifest, kind, name, p.Dependencies)
	return ecosystem.Dependency{}
}

type depFact struct {
	manifest, kind, name, spec, effective, resolved string
	editable                                        bool
}

type projectFact struct {
	manifest, name, tool, lockfile, workspaceRoot string
}

func checkScenario(t *testing.T, scenario string, projects []projectFact, deps []depFact) {
	t.Helper()
	root, got := loadScenario(t, scenario)
	if len(got) != len(projects) {
		var names []string
		for k := range got {
			names = append(names, k)
		}
		t.Fatalf("projects = %v, want %d", names, len(projects))
	}
	rel := func(path string) string {
		if path == "" {
			return ""
		}
		r, _ := filepath.Rel(root, path)
		return filepath.ToSlash(r)
	}
	for _, want := range projects {
		p, ok := got[want.manifest]
		if !ok {
			t.Errorf("missing project %s", want.manifest)
			continue
		}
		if p.Name != want.name || p.Tool != want.tool || rel(p.Lockfile) != want.lockfile || rel(p.WorkspaceRoot) != want.workspaceRoot {
			t.Errorf("%s = name %q tool %q lock %q root %q; want %+v", want.manifest, p.Name, p.Tool, rel(p.Lockfile), rel(p.WorkspaceRoot), want)
		}
	}
	for _, want := range deps {
		d := findDep(t, got[want.manifest], want.kind, want.name)
		effective := want.effective
		if effective == "" {
			effective = want.spec
		}
		if d.Spec != want.spec || d.EffectiveSpec != effective || d.Resolved != want.resolved || d.Edit.Supported != want.editable {
			t.Errorf("%s %s = spec %q effective %q resolved %q editable %v (%s); want %+v",
				want.manifest, want.name, d.Spec, d.EffectiveSpec, d.Resolved, d.Edit.Supported, d.Edit.Reason, want)
		}
	}
}

// Expected facts come from testdata/scenarios/README.md, which read them from
// lockfiles the real package managers wrote.

func TestLoadAspnetReactClientApp(t *testing.T) {
	checkScenario(t, "aspnet-react",
		[]projectFact{{"ClientApp/package.json", "clientapp", "npm", "ClientApp/package-lock.json", ""}},
		[]depFact{
			{"ClientApp/package.json", "dependencies", "axios", "0.21.1", "", "0.21.1", true},
			{"ClientApp/package.json", "dependencies", "react", "^18.2.0", "", "18.3.1", true},
			{"ClientApp/package.json", "dependencies", "react-router-dom", "~6.20.0", "", "6.20.1", true},
			{"ClientApp/package.json", "devDependencies", "@types/react", "^18.2.43", "", "18.3.32", true},
			// A bounded range is a hold: it moves inside itself.
			{"ClientApp/package.json", "devDependencies", "typescript", ">=5.2.2 <5.4.0", "", "5.3.3", true},
			{"ClientApp/package.json", "devDependencies", "vite", "^5.0.0", "", "5.4.21", true},
			{"ClientApp/package.json", "optionalDependencies", "fsevents", "~2.3.3", "", "2.3.3", true},
		})
}

func TestLoadBunWorkspaces(t *testing.T) {
	checkScenario(t, "bun-workspaces",
		[]projectFact{
			{"package.json", "acme-monorepo", "bun", "bun.lock", ""},
			{"apps/web/package.json", "@acme/web", "bun", "bun.lock", "package.json"},
			{"packages/ui/package.json", "@acme/ui", "bun", "bun.lock", "package.json"},
			{"packages/utils/package.json", "@acme/utils", "bun", "bun.lock", "package.json"},
		},
		[]depFact{
			{"package.json", "devDependencies", "prettier", "~3.1.0", "", "3.1.1", true},
			{"apps/web/package.json", "dependencies", "react", "catalog:", "^18.2.0", "18.3.1", true},
			{"apps/web/package.json", "dependencies", "@acme/ui", "workspace:*", "", "0.1.0", false},
			{"apps/web/package.json", "devDependencies", "@types/react", "^18.2.43", "", "18.3.32", true},
			{"packages/ui/package.json", "peerDependencies", "react", ">=17.0.0", "", "18.3.1", true},
			{"packages/ui/package.json", "devDependencies", "react", "catalog:", "^18.2.0", "18.3.1", true},
			{"packages/ui/package.json", "devDependencies", "typescript", "~5.3.0", "", "5.3.3", true},
			{"packages/utils/package.json", "dependencies", "lodash", "4.17.15", "", "4.17.15", true},
			{"packages/utils/package.json", "optionalDependencies", "chalk", "^4.1.0", "", "4.1.2", true},
		})
	_, got := loadScenario(t, "bun-workspaces")
	react := findDep(t, got["apps/web/package.json"], "dependencies", "react")
	if !strings.HasSuffix(react.VersionOwner, filepath.Join("bun-workspaces", "package.json")) {
		t.Errorf("catalog react owner = %s, want the root package.json", react.VersionOwner)
	}
}

func TestLoadPnpmWorkspace(t *testing.T) {
	checkScenario(t, "pnpm-workspace",
		[]projectFact{
			{"package.json", "pnpm-workspace-root", "pnpm", "pnpm-lock.yaml", ""},
			{"packages/app/package.json", "@demo/app", "pnpm", "pnpm-lock.yaml", "package.json"},
			{"packages/shared/package.json", "@demo/shared", "pnpm", "pnpm-lock.yaml", "package.json"},
		},
		[]depFact{
			{"package.json", "devDependencies", "typescript", "~5.3.3", "", "5.3.3", true},
			{"packages/app/package.json", "dependencies", "@demo/shared", "workspace:^", "", "1.2.0", false},
			{"packages/app/package.json", "dependencies", "express", "4.17.1", "", "4.17.1", true},
			{"packages/app/package.json", "dependencies", "zod", "catalog:", "^3.22.0", "3.25.76", true},
			{"packages/app/package.json", "devDependencies", "@types/express", "~4.17.21", "", "4.17.25", true},
			{"packages/app/package.json", "devDependencies", "@types/node", "catalog:", "^20.10.0", "20.19.43", true},
			{"packages/shared/package.json", "dependencies", "date-fns", "^2.30.0", "", "2.30.0", true},
		})
	_, got := loadScenario(t, "pnpm-workspace")
	zod := findDep(t, got["packages/app/package.json"], "dependencies", "zod")
	if filepath.Base(zod.VersionOwner) != "pnpm-workspace.yaml" {
		t.Errorf("catalog zod owner = %s, want pnpm-workspace.yaml", zod.VersionOwner)
	}
}

func TestLoadNpmWorkspaces(t *testing.T) {
	checkScenario(t, "npm-workspaces",
		[]projectFact{
			{"package.json", "npm-workspaces-root", "npm", "package-lock.json", ""},
			{"packages/core/package.json", "@nw/core", "npm", "package-lock.json", "package.json"},
			{"packages/cli/package.json", "@nw/cli", "npm", "package-lock.json", "package.json"},
		},
		[]depFact{
			{"package.json", "devDependencies", "eslint", "^8.50.0", "", "8.57.1", true},
			{"packages/core/package.json", "dependencies", "request", "2.88.2", "", "2.88.2", true},
			{"packages/core/package.json", "dependencies", "semver", "~7.5.0", "", "7.5.4", true},
			{"packages/core/package.json", "peerDependencies", "debug", ">=4.0.0", "", "4.4.3", true},
			// A version-range dependency on a sibling is still a link.
			{"packages/cli/package.json", "dependencies", "@nw/core", "^1.0.0", "", "1.0.0", false},
			{"packages/cli/package.json", "dependencies", "minimist", "1.2.5", "", "1.2.5", true},
			{"packages/cli/package.json", "devDependencies", "@types/node", "^18.0.0", "", "18.19.130", true},
		})
	_, got := loadScenario(t, "npm-workspaces")
	if core := findDep(t, got["packages/cli/package.json"], "dependencies", "@nw/core"); core.Source != "" {
		t.Errorf("workspace link must not be looked up in a registry; source = %q", core.Source)
	}
}

func TestLoadYarnClassic(t *testing.T) {
	checkScenario(t, "yarn-classic",
		[]projectFact{{"package.json", "yarn-classic-app", "yarn", "yarn.lock", ""}},
		[]depFact{
			{"package.json", "dependencies", "@babel/runtime", "^7.20.0", "", "7.29.17", true},
			{"package.json", "dependencies", "chalk", "^2.4.2", "", "2.4.2", true},
			// Not 4.18.1, which lodash@^4.7.0 resolves to for a transitive dependent.
			{"package.json", "dependencies", "lodash", "~4.17.15", "", "4.17.23", true},
			{"package.json", "dependencies", "moment", "2.29.1", "", "2.29.1", true},
			{"package.json", "devDependencies", "@types/jest", "^26.0.0", "", "26.0.24", true},
		})
}

func TestNpmrcScopesAndAuth(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	os.WriteFile(filepath.Join(home, ".npmrc"), []byte("registry=https://user.example/npm\n//npm.acme.test/:_authToken=${ACME_TOKEN}\n"), 0o644)
	os.WriteFile(filepath.Join(dir, ".npmrc"), []byte("@acme:registry=https://npm.acme.test/\n"), 0o644)
	env := map[string]string{"ACME_TOKEN": "s3cret"}
	c := newRegistryClient(Options{Home: home, Env: func(k string) string { return env[k] }})
	cfg := c.config(dir, flavorNPM)
	if got := cfg.registryFor("@acme/ui"); got != "https://npm.acme.test/" {
		t.Errorf("scoped registry = %s", got)
	}
	if got := cfg.registryFor("react"); got != "https://user.example/npm/" {
		t.Errorf("default registry = %s", got)
	}
	if got := cfg.authorization("https://npm.acme.test/"); got != "Bearer s3cret" {
		t.Errorf("auth = %q", got)
	}
	if got := cfg.authorization("https://user.example/npm/"); got != "" {
		t.Errorf("credential leaked to another registry: %q", got)
	}
}

func TestDenoLockResolvesNpmSpecifiers(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"name":"d","dependencies":{"markdown-it":"14.2.0","esbuild":"^0.28.1"}}`), 0o644)
	// From a real deno.lock (version 5). esbuild ^0.28.1 is absent because
	// that lockfile recorded ~0.28.1: guget reports it unresolved.
	os.WriteFile(filepath.Join(dir, "deno.lock"), []byte(`{"version":"5","specifiers":{"npm:markdown-it@14.2.0":"14.2.0","npm:esbuild@~0.28.1":"0.28.1","jsr:@std/path@1.1.2":"1.1.2"}}`), 0o644)
	a := New(Options{Home: t.TempDir(), Env: func(string) string { return "" }})
	projects, warnings := a.Load(dir, []string{filepath.Join(dir, "package.json")})
	if len(warnings) > 0 || len(projects) != 1 {
		t.Fatalf("projects %v warnings %v", projects, warnings)
	}
	p := projects[0]
	if p.Tool != "deno" || p.Dependencies[0].Resolved != "14.2.0" || p.Dependencies[1].Resolved != "" {
		t.Errorf("project = %+v", p)
	}
}

func TestBinaryBunLockbIsReadThroughBun(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"name":"legacy","dependencies":{"is-odd":"^3.0.1"}}`), 0o644)
	os.WriteFile(filepath.Join(dir, "bun.lockb"), []byte("\x00binary"), 0o644)
	original := printBunLockb
	t.Cleanup(func() { printBunLockb = original })
	printBunLockb = func(string) ([]byte, error) {
		return []byte("# yarn lockfile v1\n\n\"is-odd@^3.0.1\":\n  version \"3.0.1\"\n"), nil
	}
	a := New(Options{Home: t.TempDir(), Env: func(string) string { return "" }})
	projects, warnings := a.Load(dir, []string{filepath.Join(dir, "package.json")})
	if len(warnings) > 0 || len(projects) != 1 {
		t.Fatalf("projects %v warnings %v", projects, warnings)
	}
	if p := projects[0]; p.Tool != "bun" || p.Dependencies[0].Resolved != "3.0.1" {
		t.Errorf("project = %+v", p)
	}
}
