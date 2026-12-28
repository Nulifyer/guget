package cargo

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestAddSources(t *testing.T) {
	home := t.TempDir()
	writeTreeAt(t, home, map[string]string{".cargo/config.toml": "[registries.home-reg]\nindex = \"sparse+https://home.example/\"\n[registries.tokenonly]\ntoken = \"x\"\n"})
	environ := []string{
		"CARGO_REGISTRIES_ENV_ONLY_INDEX=sparse+https://env.example/",
		"CARGO_REGISTRIES_HOME_REG_INDEX=sparse+https://home-override.example/", // the same registry as home-reg
		"CARGO_REGISTRIES_EMPTY_INDEX=",
		"CARGO_REGISTRIES_CORP_TOKEN=secret",
		"PATH=/bin",
	}
	env := func(k string) string {
		for _, kv := range environ {
			if key, value, _ := strings.Cut(kv, "="); key == k {
				return value
			}
		}
		return ""
	}
	a := newTestAdapter(t, Options{Home: home, Env: env, Environ: func() []string { return environ }})
	_, projects := loadTree(t, a, map[string]string{
		"Cargo.toml":         pkg,
		".cargo/config.toml": "[registries.corp]\nindex = \"sparse+https://corp.example/\"\n",
	})
	if got, want := a.AddSources(projects[0]), []string{"crates-io", "corp", "env-only", "home-reg"}; !reflect.DeepEqual(got, want) {
		t.Errorf("AddSources = %v, want %v", got, want)
	}

	_, projects = loadTree(t, a, map[string]string{
		"Cargo.toml":         pkg,
		".cargo/config.toml": "[registry]\ndefault = \"corp\"\n[registries.corp]\nindex = \"sparse+https://corp.example/\"\n",
	})
	if got, want := a.AddSources(projects[0]), []string{"corp", "crates-io", "env-only", "home-reg"}; !reflect.DeepEqual(got, want) {
		t.Errorf("AddSources with a default = %v, want %v", got, want)
	}

	// Without Environ, an adapter given Env sees no other variables.
	b := newTestAdapter(t, Options{Home: home, Env: env})
	if got, want := b.AddSources(projects[0]), []string{"corp", "crates-io", "home-reg"}; !reflect.DeepEqual(got, want) {
		t.Errorf("AddSources without Environ = %v, want %v", got, want)
	}
}

func TestAddDependencySource(t *testing.T) {
	cfg := "[registries.corp]\nindex = \"sparse+https://corp.example/\"\n"
	tests := []struct {
		name, manifest, config, dep, version, kind, source, line string
	}{
		{"named registry", "Cargo.toml", cfg, "corp-lib", "2.1.0", "dependencies", "corp", `corp-lib = { version = "2.1.0", registry = "corp" }`},
		{"dev table", "Cargo.toml", cfg, "corp-lib", "2.1.0", "dev-dependencies", "corp", `corp-lib = { version = "2.1.0", registry = "corp" }`},
		{"crates-io writes no key", "Cargo.toml", cfg + "[registry]\ndefault = \"corp\"\n", "log", "0.4.20", "dependencies", "crates-io", `log = "0.4.20"`},
		{"empty source is the default", "Cargo.toml", cfg + "[registry]\ndefault = \"corp\"\n", "log", "0.4.20", "dependencies", "", `log = { version = "0.4.20", registry = "corp" }`},
		{"member, workspace declares it, from a registry", "m/Cargo.toml", cfg, "corp-lib", "2.1.0", "dependencies", "corp", `corp-lib = { version = "2.1.0", registry = "corp" }`},
		{"member inherits from crates-io", "m/Cargo.toml", cfg, "log", "0.4.22", "dependencies", "crates-io", `log.workspace = true`},
		{"member inherits a registry entry through crates-io", "m/Cargo.toml", cfg, "corp-lib", "2.1.0", "dependencies", "crates-io", `corp-lib.workspace = true`},
		{"member with a default registry does not inherit", "m/Cargo.toml", cfg + "[registry]\ndefault = \"corp\"\n", "corp-lib", "2.1.0", "dependencies", "", `corp-lib = { version = "2.1.0", registry = "corp" }`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestAdapter(t, Options{})
			root, projects := loadTree(t, a, map[string]string{
				"Cargo.toml":         "[workspace]\nmembers = [\"m\"]\n\n[workspace.dependencies]\ncorp-lib = { version = \"2\", registry = \"corp\" }\nlog = \"0.4\"\n",
				"m/Cargo.toml":       pkg,
				".cargo/config.toml": tc.config,
			})
			if tc.manifest == "Cargo.toml" {
				root, projects = loadTree(t, a, map[string]string{"Cargo.toml": pkg, ".cargo/config.toml": tc.config})
			}
			project := projectFor(t, projects, filepath.Join(root, filepath.FromSlash(tc.manifest)))
			changes, err := a.AddDependencySource(context.Background(), nil, project, tc.dep, tc.version, tc.kind, tc.source)
			if err != nil {
				t.Fatal(err)
			}
			got := afterChanges(t, root, changes)[tc.manifest]
			if !strings.Contains(got, "["+tc.kind+"]\n"+tc.line+"\n") {
				t.Errorf("got:\n%s\nwant the line %s", got, tc.line)
			}
		})
	}

	a := newTestAdapter(t, Options{})
	_, projects := loadTree(t, a, map[string]string{"Cargo.toml": pkg})
	if _, err := a.AddDependencySource(context.Background(), nil, projects[0], "x", "1.0.0", "dependencies", "nowhere"); err == nil || !strings.Contains(err.Error(), `no registry named "nowhere"`) {
		t.Errorf("unknown registry: %v", err)
	}
}

func TestSearchAndPackageSource(t *testing.T) {
	cratesIO, cratesIOSrv := newFakeAPI(t)
	cratesIndex, cratesIndexSrv := newFakeIndex(t, map[string]string{"serde": serdeIndex()})
	corpAPI, corpAPISrv := newFakeAPI(t)
	corp, corpSrv := newFakeIndex(t, map[string]string{"serde": indexLines("serde", "7.0.0")})
	corp.files["config.json"] = `{"dl":"x","api":"` + corpAPISrv.URL + `","auth-required":true}`
	env := map[string]string{"CARGO_REGISTRIES_CORP_TOKEN": "Bearer corp", "CARGO_REGISTRY_GLOBAL_CREDENTIAL_PROVIDERS": "cargo:token"}
	a := newTestAdapter(t, Options{Index: cratesIndexSrv.URL + "/", API: cratesIOSrv.URL + "/", Env: func(k string) string { return env[k] }})
	_, projects := loadTree(t, a, map[string]string{
		// The project takes serde from crates.io; PackageSource still asks
		// the registry it names.
		"Cargo.toml":         pkg + "\n[dependencies]\nserde = \"1\"\n",
		".cargo/config.toml": "[registries.corp]\nindex = \"sparse+" + corpSrv.URL + "/\"\n",
	})
	results, err := a.SearchSource(context.Background(), projects[0], "corp", "serde", 1)
	if err != nil || len(results) != 1 || results[0].Source != corpSrv.URL+"/" {
		t.Fatalf("search corp: %+v, %v", results, err)
	}
	info, err := a.PackageSource(context.Background(), projects[0], "corp", "serde")
	if err != nil || info.Source != corpSrv.URL+"/" || len(info.Versions) != 1 || info.Versions[0].Version != "7.0.0" {
		t.Fatalf("package from corp: %+v, %v", info, err)
	}
	if calls := cratesIO.calls(); len(calls) != 0 || len(cratesIndex.hits) != 0 {
		t.Errorf("a corp lookup reached crates.io: %q %v", calls, cratesIndex.hits)
	}
	for _, auth := range corpAPI.auth {
		if auth != "Bearer corp" {
			t.Errorf("corp API Authorization = %q", auth)
		}
	}

	// crates-io and the empty source both mean crates.io here.
	for _, source := range []string{"crates-io", ""} {
		info, err := a.PackageSource(context.Background(), projects[0], source, "serde")
		if err != nil || info.Source != cratesIndexSrv.URL+"/" || info.Versions[0].Version != "2.0.0-alpha.1" {
			t.Errorf("package from %q: %+v, %v", source, info, err)
		}
	}
	if _, err := a.SearchSource(context.Background(), projects[0], "nowhere", "serde", 5); err == nil {
		t.Error("searched an unknown registry")
	}
}
