package npm

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm/pnpmlock"
)

const pnpmLockLeftPad = `lockfileVersion: '9.0'

settings:
  autoInstallPeers: true
  excludeLinksFromLockfile: false

importers:

  .:
    dependencies:
      left-pad:
        specifier: ^1.0.0
        version: 1.0.0

packages:

  left-pad@1.0.0:
    resolution: {integrity: sha512-1.0.0}

snapshots:

  left-pad@1.0.0: {}
`

// pnpmProject writes a pnpm 10 project locking left-pad ^1.0.0 at 1.0.0.
func pnpmProject(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("package.json", `{
  "name": "web",
  "packageManager": "pnpm@10.34.10",
  "dependencies": {
    "left-pad": "^1.0.0"
  }
}
`)
	write("pnpm-lock.yaml", pnpmLockLeftPad)
	return dir
}

// An update guget makes is written into pnpm-lock.yaml as pnpm writes it;
// what the writer does not cover is left to pnpm with the reason.
func TestWritePnpmLock(t *testing.T) {
	srv := lockRegistryServer(t)
	dir := pnpmProject(t)
	lockfile := filepath.Join(dir, "pnpm-lock.yaml")
	a := lockAdapter(t, srv.URL)
	if !a.WritesLock(lockfile) {
		t.Fatal("pnpm-lock.yaml is not written")
	}
	projects, problems := a.Load(dir, []string{filepath.Join(dir, "package.json")})
	if len(problems) > 0 || len(projects) != 1 {
		t.Fatalf("load: %v, %d projects", problems, len(projects))
	}
	p := projects[0]
	ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})
	for _, version := range []string{"1.1.0", "2.0.0"} {
		up, err := a.UpdateVersion(context.Background(), nil, p, 0, version)
		if err != nil {
			t.Fatal(err)
		}
		change, held, ok, why, err := a.WriteLock(context.Background(), lockfile, up.Changes, up.Lock)
		if err != nil || !ok || len(held) > 0 {
			t.Fatalf("%s: ok %v, why %q, held %v, err %v", version, ok, why, held, err)
		}
		spec := "^1.0.0"
		if len(up.Changes) > 0 {
			spec = "^" + version
		}
		want := strings.NewReplacer("specifier: ^1.0.0", "specifier: "+spec, "1.0.0", version).Replace(pnpmLockLeftPad)
		if got := string(change.After); got != want {
			t.Errorf("%s wrote:\n%s\nwant:\n%s", version, got, want)
		}
	}

	if err := os.WriteFile(filepath.Join(dir, ".pnpmfile.cjs"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, why, err := a.WriteLock(context.Background(), lockfile, nil, []ecosystem.LockMove{{Name: "left-pad", Version: "1.1.0"}}); ok || why != "it has .pnpmfile.cjs" || err != nil {
		t.Errorf("pnpmfile: ok %v, why %q, err %v", ok, why, err)
	}
	if _, _, ok, why, err := a.WriteLock(context.Background(), filepath.Join(t.TempDir(), "pnpm-lock.yaml"), nil, nil); ok || why != "" || err != nil {
		t.Errorf("missing lockfile: ok %v, why %q, err %v", ok, why, err)
	}
}

// An update of a version a pnpm catalog holds is written into
// pnpm-lock.yaml too.
func TestWritePnpmLockCatalog(t *testing.T) {
	srv := lockRegistryServer(t)
	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("package.json", `{
  "name": "web",
  "packageManager": "pnpm@10.34.10",
  "dependencies": {
    "left-pad": "catalog:"
  }
}
`)
	write("pnpm-workspace.yaml", "packages:\n  - .\ncatalog:\n  left-pad: ^1.0.0\n")
	lock := strings.Replace(pnpmLockLeftPad, "        specifier: ^1.0.0\n", "        specifier: 'catalog:'\n", 1)
	lock = strings.Replace(lock, "importers:", "catalogs:\n  default:\n    left-pad:\n      specifier: ^1.0.0\n      version: 1.0.0\n\nimporters:", 1)
	write("pnpm-lock.yaml", lock)
	lockfile := filepath.Join(dir, "pnpm-lock.yaml")
	a := lockAdapter(t, srv.URL)
	projects, problems := a.Load(dir, []string{filepath.Join(dir, "package.json"), filepath.Join(dir, "pnpm-workspace.yaml")})
	if len(problems) > 0 || len(projects) != 1 {
		t.Fatalf("load: %v, %d projects", problems, len(projects))
	}
	p := projects[0]
	ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})
	up, err := a.UpdateVersion(context.Background(), nil, p, 0, "2.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if len(up.Lock) != 1 || up.Lock[0].Name != "left-pad" || up.Lock[0].Version != "2.0.0" {
		t.Fatalf("lock moves %+v", up.Lock)
	}
	change, _, ok, why, err := a.WriteLock(context.Background(), lockfile, up.Changes, up.Lock)
	if err != nil || !ok {
		t.Fatalf("ok %v, why %q, err %v", ok, why, err)
	}
	got := string(change.After)
	for _, want := range []string{"      specifier: ^2.0.0\n      version: 2.0.0\n", "        specifier: 'catalog:'\n        version: 2.0.0\n", "  left-pad@2.0.0:"} {
		if !strings.Contains(got, want) {
			t.Errorf("lockfile lacks %q:\n%s", want, got)
		}
	}
}

// pnpm's lockfile settings at their defaults change nothing, and the
// writer follows them; at other values it leaves the lockfile to pnpm.
func TestWritePnpmLockSettingsAtDefaults(t *testing.T) {
	srv := lockRegistryServer(t)
	cases := []struct{ file, content, why string }{
		{".npmrc", "auto-install-peers = true\nresolution-mode=highest\ndedupe-peer-dependents=true\n", ""},
		{".npmrc", "link-workspace-packages=true\n", ""},
		{".npmrc", "auto-install-peers=false\n", ".npmrc sets auto-install-peers"},
		{".npmrc", "dedupe-direct-deps=true\n", ".npmrc sets dedupe-direct-deps"},
		{"pnpm-workspace.yaml", "packages:\n  - .\nautoInstallPeers: true\nignoreWorkspaceRootCheck: true\nlinkWorkspacePackages: true\n", ""},
		{"pnpm-workspace.yaml", "packages:\n  - .\nautoInstallPeers: false\n", "pnpm-workspace.yaml sets autoInstallPeers"},
		{"pnpm-workspace.yaml", "packages:\n  - .\nlinkWorkspacePackages: deep\n", "pnpm-workspace.yaml sets linkWorkspacePackages"},
		{"pnpm-workspace.yaml", "packages:\n  - .\npreferFrozenLockfile: false\n", ""},
	}
	for _, c := range cases {
		dir := pnpmProject(t)
		if err := os.WriteFile(filepath.Join(dir, c.file), []byte(c.content), 0o644); err != nil {
			t.Fatal(err)
		}
		a := lockAdapter(t, srv.URL)
		_, _, ok, why, err := a.WriteLock(context.Background(), filepath.Join(dir, "pnpm-lock.yaml"), nil,
			[]ecosystem.LockMove{{Name: "left-pad", Version: "1.1.0"}})
		if err != nil || ok != (c.why == "") || why != c.why {
			t.Errorf("%s %q: ok %v, why %q, err %v; want why %q", c.file, c.content, ok, why, err, c.why)
		}
	}
}

// Only pnpm 11 and later edit the lockfile without resolving it, which
// preferFrozenLockfile turns off.
func TestPnpmLockSettingPreferFrozen(t *testing.T) {
	for _, c := range []struct {
		major int
		value string
		want  bool
	}{{10, "false", true}, {11, "false", false}, {12, "false", false}, {11, "true", true}} {
		if got := pnpmLockSetting("prefer-frozen-lockfile", c.value, &pnpmlock.Input{Major: c.major}); got != c.want {
			t.Errorf("pnpm %d with %s: %v, want %v", c.major, c.value, got, c.want)
		}
	}
}

// minimumReleaseAgeExcludePrune is followed where pnpm would prune nothing.
func TestPnpmExcludePrune(t *testing.T) {
	lock := []byte(pnpmLockLeftPad)
	for _, c := range []struct{ ws, why string }{
		{"minimumReleaseAgeExclude:\n  - left-pad\n", ""},
		{"minimumReleaseAgeExcludePrune: true\nminimumReleaseAgeExclude:\n  - left-pad\n  - '@types/*'\n  - left-pad@1.0.0\n", ""},
		{"minimumReleaseAgeExcludePrune: true\nminimumReleaseAgeExclude:\n  - right-pad\n", "pnpm prunes right-pad from minimumReleaseAgeExclude"},
		{"minimumReleaseAgeExcludePrune: true\nminimumReleaseAgeExclude:\n  - left-pad@1.0.0 || 1.1.0\n", "pnpm prunes left-pad@1.0.0 || 1.1.0 from minimumReleaseAgeExclude"},
	} {
		if why := pnpmExcludePrune(parseYAMLite([]byte(c.ws)), lock); why != c.why {
			t.Errorf("%q: why %q, want %q", c.ws, why, c.why)
		}
	}
}

// pnpm 12 writes itself in a document ahead of the lockfile when the
// project pins it; an update keeps that document as it is.
func TestWritePnpmLockPnpm12Document(t *testing.T) {
	srv := lockRegistryServer(t)
	dir := pnpmProject(t)
	doc := "---\nlockfileVersion: '9.0'\n\nimporters:\n\n  .:\n    configDependencies: {}\n" +
		"    packageManagerDependencies:\n      pnpm:\n        specifier: 12.30.1\n        version: 12.30.1\n\n" +
		"packages:\n\n  pnpm@12.30.1:\n    resolution: {integrity: sha512-pnpm}\n\n" +
		"snapshots:\n\n  pnpm@12.30.1: {}\n\n---\n"
	manifest := filepath.Join(dir, "package.json")
	data, _ := os.ReadFile(manifest)
	os.WriteFile(manifest, []byte(strings.Replace(string(data), "pnpm@10.34.10", "pnpm@12.30.1", 1)), 0o644)
	lockfile := filepath.Join(dir, "pnpm-lock.yaml")
	os.WriteFile(lockfile, []byte(doc+pnpmLockLeftPad), 0o644)
	a := New(Options{Home: t.TempDir(), Env: envMap(map[string]string{"pnpm_config_registry": srv.URL})})
	projects, problems := a.Load(dir, []string{manifest})
	if len(problems) > 0 || len(projects) != 1 {
		t.Fatalf("load: %v, %d projects", problems, len(projects))
	}
	ecosystem.AssessAll(context.Background(), a, projects)
	up, err := a.UpdateVersion(context.Background(), nil, projects[0], 0, "1.1.0")
	if err != nil {
		t.Fatal(err)
	}
	change, _, ok, why, err := a.WriteLock(context.Background(), lockfile, up.Changes, up.Lock)
	if err != nil || !ok {
		t.Fatalf("ok %v, why %q, err %v", ok, why, err)
	}
	want := doc + strings.NewReplacer("specifier: ^1.0.0", "specifier: ^1.1.0", "1.0.0", "1.1.0").Replace(pnpmLockLeftPad)
	if got := string(change.After); got != want {
		t.Errorf("wrote:\n%s\nwant:\n%s", got, want)
	}

	os.WriteFile(manifest, []byte(strings.Replace(string(data), "pnpm@10.34.10", "pnpm@12.29.0", 1)), 0o644)
	if _, _, ok, why, _ := a.WriteLock(context.Background(), lockfile, nil, []ecosystem.LockMove{{Name: "left-pad", Version: "1.1.0"}}); ok || why != "its pnpm document records pnpm 12.30.1, not the pinned 12.29.0" {
		t.Errorf("other pnpm: ok %v, why %q", ok, why)
	}
}

// Each pnpm reads whether to leave packages as they are from other files.
func TestPnpmIgnoreCompatibilityDb(t *testing.T) {
	const npmrc, workspace = "ignore-compatibility-db=true\n", "packages:\n  - .\nignoreCompatibilityDb: true\n"
	for _, c := range []struct {
		flavor        string
		major         int
		file, content string
		want          bool
		why           string
	}{
		{flavorPnpm, 9, ".npmrc", npmrc, true, ""},
		{flavorPnpm, 9, "pnpm-workspace.yaml", workspace, false, ""},
		{flavorPnpm, 10, ".npmrc", npmrc, true, ""},
		{flavorPnpm, 10, "pnpm-workspace.yaml", workspace, true, ""},
		{flavorPnpm11, 11, ".npmrc", npmrc, false, ""},
		{flavorPnpm11, 11, "pnpm-workspace.yaml", workspace, true, ""},
		{flavorPnpm11, 12, ".npmrc", npmrc, false, ""},
		{flavorPnpm11, 12, "pnpm-workspace.yaml", workspace, true, ""},
		{flavorPnpmUnpinned, 11, ".npmrc", npmrc, false, ".npmrc sets ignore-compatibility-db, which pnpm 11 does not read"},
		{flavorPnpmUnpinned, 11, ".npmrc", "ignore-compatibility-db=false\n", false, ""},
		{flavorPnpmUnpinned, 11, "pnpm-workspace.yaml", workspace, true, ""},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, c.file), []byte(c.content), 0o644); err != nil {
			t.Fatal(err)
		}
		in := pnpmlock.Input{Major: c.major}
		why, err := pnpmLockConfig(lockAdapter(t, "http://localhost"), dir, []byte("{}"), c.flavor, os.ReadFile, &in)
		if err != nil || why != c.why || in.IgnoreCompat != c.want {
			t.Errorf("pnpm %d (%s) %s %q: ignored %v, why %q, err %v; want %v, %q", c.major, c.flavor, c.file, c.content, in.IgnoreCompat, why, err, c.want, c.why)
		}
	}
}

// pnpm reads its settings from pnpm-workspace.yaml since 10.5.0.
func TestPnpmWorkspaceSettingsByRelease(t *testing.T) {
	dir := t.TempDir()
	workspace := "packages:\n  - .\noverrides:\n  a: 1.0.0\n"
	if err := os.WriteFile(filepath.Join(dir, "pnpm-workspace.yaml"), []byte(workspace), 0o644); err != nil {
		t.Fatal(err)
	}
	for version, want := range map[string]string{
		"9.15.9": "pnpm 9.15.9 does not read overrides from pnpm-workspace.yaml",
		"10.4.0": "pnpm 10.4.0 does not read overrides from pnpm-workspace.yaml",
		"10.5.0": "", "10.34.10": "",
	} {
		major := 10
		if strings.HasPrefix(version, "9.") {
			major = 9
		}
		in := pnpmlock.Input{Major: major, Version: version}
		why, err := pnpmLockConfig(lockAdapter(t, "http://localhost"), dir, []byte("{}"), flavorPnpm, os.ReadFile, &in)
		if err != nil || why != want || (want == "") != (len(in.Overrides) == 1) {
			t.Errorf("pnpm %s: why %q, err %v, overrides %v; want %q", version, why, err, in.Overrides, want)
		}
	}
}
