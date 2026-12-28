//go:build integration

package cargo

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// corpCrates is a second registry. Its log shares a name with the first
// registry's, at a version only it publishes.
var corpCrates = []fakeCrate{
	{name: "corp-lib", version: "2.0.0"},
	{name: "corp-lib", version: "2.1.0"},
	{name: "corp-extra", version: "0.1.0"},
	{name: "log", version: "9.0.0"},
}

const corpWorkspace = `[workspace]
members = ["m"]
resolver = "2"

[workspace.dependencies]
corp-lib = { version = "2", registry = "corp" }
log = "0.4"
`

const corpMember = `[package]
name = "m"
version = "0.1.0"
edition = "2021"

[dependencies]
anyhow = "1"
`

// sourceAdd is one cargo add --registry and guget's AddDependencySource.
type sourceAdd struct {
	name     string
	files    map[string]string
	dir      string
	cargo    []string
	dep      []string // name, version, kind, source
	extraCfg string
}

// TestOracleAddFromRegistry compares AddDependencySource with cargo add
// --registry, byte for byte, with two registries served, then refreshes
// guget's copy and checks cargo accepts the lockfile with --locked.
func TestOracleAddFromRegistry(t *testing.T) {
	ws := map[string]string{"Cargo.toml": corpWorkspace, "m/Cargo.toml": corpMember}
	tests := []sourceAdd{
		{name: "plain table", files: map[string]string{"Cargo.toml": pkgHeader + "\n[dependencies]\nrand = \"0.8\"\nanyhow = \"1\"\n"},
			cargo: []string{"add", "--registry", "corp", "corp-lib@2.1.0"}, dep: []string{"corp-lib", "2.1.0", "dependencies", "corp"}},
		{name: "sorted table", files: map[string]string{"Cargo.toml": pkgHeader + "\n[dependencies]\nanyhow = \"1\"\nrand = \"0.8\"\n"},
			cargo: []string{"add", "--registry", "corp", "corp-lib@2.1.0"}, dep: []string{"corp-lib", "2.1.0", "dependencies", "corp"}},
		{name: "dev-dependency", files: map[string]string{"Cargo.toml": pkgHeader + "\n[dependencies]\nanyhow = \"1\"\n\n[dev-dependencies]\nrand = \"0.8\"\n"},
			cargo: []string{"add", "--dev", "--registry", "corp", "corp-lib@2.0.0"}, dep: []string{"corp-lib", "2.0.0", "dev-dependencies", "corp"}},
		{name: "new build table", files: map[string]string{"Cargo.toml": pkgHeader},
			cargo: []string{"add", "--build", "--registry", "corp", "corp-extra@0.1.0"}, dep: []string{"corp-extra", "0.1.0", "build-dependencies", "corp"}},
		{name: "same name in another registry", files: map[string]string{"Cargo.toml": pkgHeader + "\n[dependencies]\nanyhow = \"1\"\n"},
			cargo: []string{"add", "--registry", "corp", "log@9.0.0"}, dep: []string{"log", "9.0.0", "dependencies", "corp"}},
		{name: "workspace member declaring the workspace's crate", files: ws, dir: "m",
			cargo: []string{"add", "--registry", "corp", "corp-lib@2.1.0"}, dep: []string{"corp-lib", "2.1.0", "dependencies", "corp"}},
		{name: "workspace member inheriting from crates-io", files: ws, dir: "m",
			cargo: []string{"add", "--registry", "crates-io", "log"}, dep: []string{"log", "0.4.22", "dependencies", "crates-io"}},
		{name: "registry that replaces crates-io, by name", files: map[string]string{"Cargo.toml": pkgHeader + "\n[dependencies]\nanyhow = \"1\"\n"},
			cargo: []string{"add", "--registry", "fake", "tokio@1.40.0"}, dep: []string{"tokio", "1.40.0", "dependencies", "fake"}},
		{name: "crates-io over registry.default", extraCfg: "\n[registry]\ndefault = \"corp\"\n", files: map[string]string{"Cargo.toml": pkgHeader + "\n[dependencies]\nanyhow = \"1\"\n"},
			cargo: []string{"add", "--registry", "crates-io", "log@0.4.20"}, dep: []string{"log", "0.4.20", "dependencies", "crates-io"}},
		{name: "registry.default in a workspace member", extraCfg: "\n[registry]\ndefault = \"corp\"\n", files: ws, dir: "m",
			cargo: []string{"add", "corp-lib@2.1.0"}, dep: []string{"corp-lib", "2.1.0", "dependencies", ""}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			o := newOracle(t, tc.extraCfg)
			o.addRegistry(t, "corp", corpCrates)
			base := o.tree(tc.files)
			o.mustCargo(t, base, "generate-lockfile")
			cargoDir, gugetDir := copyTree(t, base), copyTree(t, base)
			o.mustCargo(t, filepath.Join(cargoDir, tc.dir), tc.cargo...)

			a := o.adapter()
			manifest := filepath.Join(gugetDir, tc.dir, "Cargo.toml")
			project := projectAt(t, loadAll(t, a, gugetDir), manifest)
			changes, err := a.AddDependencySource(context.Background(), nil, project, tc.dep[0], tc.dep[1], tc.dep[2], tc.dep[3])
			if err != nil {
				t.Fatal(err)
			}
			apply(t, changes)
			diffManifests(t, manifests(t, cargoDir), manifests(t, gugetDir))
			runRefresh(t, o, a, gugetDir, manifest)
		})
	}
}

// TestOracleSearchAndPackageFromRegistry checks SearchSource against cargo
// search --registry, and that a crate name asked of one registry never
// reaches the other.
func TestOracleSearchAndPackageFromRegistry(t *testing.T) {
	o := newOracle(t, "")
	corp := o.addRegistry(t, "corp", corpCrates)
	a := o.adapter()
	dir := o.tree(map[string]string{"Cargo.toml": pkgHeader})
	project := loadAll(t, a, dir)[0]

	if got, want := a.AddSources(project), []string{"crates-io", "corp", "fake"}; !reflect.DeepEqual(got, want) {
		t.Errorf("AddSources = %v, want %v", got, want)
	}

	for _, q := range []string{"corp", "log"} {
		out := o.mustCargo(t, dir, "search", "--registry", "corp", q, "--limit", "5")
		var want []string
		for _, line := range splitLines(out) {
			if m := searchLine.FindStringSubmatch(line); m != nil {
				want = append(want, m[1]+"@"+m[2])
			}
		}
		results, err := a.SearchSource(context.Background(), project, "corp", q, 5)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, r := range results {
			got = append(got, r.Name+"@"+r.Latest)
		}
		if len(want) == 0 || strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("search %q: guget %v, cargo %v", q, got, want)
		}
	}

	info, err := a.PackageSource(context.Background(), project, "corp", "log")
	if err != nil {
		t.Fatal(err)
	}
	if len(info.Versions) != 1 || info.Versions[0].Version != "9.0.0" {
		t.Errorf("corp's log = %+v", info.Versions)
	}
	if _, err := a.PackageSource(context.Background(), project, "corp", "corp-lib"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.PackageSource(context.Background(), project, "nowhere", "corp-lib"); err == nil || !strings.Contains(err.Error(), `no registry named "nowhere"`) {
		t.Errorf("unknown registry: %v", err)
	}
	o.reg.mu.Lock()
	leaked := o.reg.hits[indexPath("corp-lib")] + o.reg.hits["api/v1/crates"]
	o.reg.mu.Unlock()
	if leaked != 0 {
		t.Errorf("corp's crates reached the crates-io registry %d times", leaked)
	}
	corp.mu.Lock()
	asked := corp.hits[indexPath("corp-lib")]
	corp.mu.Unlock()
	if asked == 0 {
		t.Error("corp's index was never asked")
	}
}
