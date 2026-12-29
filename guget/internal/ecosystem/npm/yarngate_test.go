package npm

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// berryLockAt is an empty yarn 2+ lockfile of a version.
func berryLockAt(version string) string {
	return strings.Replace(berryLock0, "version: 10", "version: "+version, 1)
}

// yarn 4.15.0 and later hold versions back for a day when nothing sets
// npmMinimalAgeGate (yarn config get npmMinimalAgeGate prints 1440 from
// 4.15.0 on, 0 on 4.14.1).
func TestYarnDefaultReleaseAge(t *testing.T) {
	const day = 24 * time.Hour
	pin := func(version string) string { return `{"name":"app","packageManager":"yarn@` + version + `"}` }
	for _, tc := range []struct {
		name  string
		files map[string]string
		env   map[string]string
		want  time.Duration
	}{
		{"4.15.0", map[string]string{"package.json": pin("4.15.0"), "yarn.lock": berryLockAt("10")}, nil, day},
		{"4.19.0 with a hash", map[string]string{"package.json": pin("4.19.0+sha512.abc"), "yarn.lock": berryLockAt("10")}, nil, day},
		{"4.19.0 without a lockfile", map[string]string{"package.json": pin("4.19.0")}, nil, day},
		{"5.0.0", map[string]string{"package.json": pin("5.0.0")}, nil, day},
		{"4.14.1", map[string]string{"package.json": pin("4.14.1"), "yarn.lock": berryLockAt("9")}, nil, 0},
		{"4.14.1 without a lockfile", map[string]string{"package.json": pin("4.14.1")}, nil, 0},
		{"3.8.7", map[string]string{"package.json": pin("3.8.7")}, nil, 0},
		{"yarn 1", map[string]string{"package.json": pin("1.22.22")}, nil, 0},
		{"yarn 1 lockfile", map[string]string{"package.json": `{"name":"app"}`, "yarn.lock": yarnV1Header + "\n\n"}, nil, 0},

		// yarn install sets npmMinimalAgeGate: 0 for a lockfile this old.
		{"4.19.0 with an older lockfile", map[string]string{"package.json": pin("4.19.0"), "yarn.lock": berryLockAt("8")}, nil, 0},
		{"unknown with an older lockfile", map[string]string{"package.json": `{"name":"app"}`, "yarn.lock": berryLockAt("9")}, nil, 0},

		{"unknown", map[string]string{"package.json": `{"name":"app"}`, "yarn.lock": berryLockAt("10")}, nil, day},
		{"devEngines", map[string]string{"package.json": `{"devEngines":{"packageManager":{"name":"yarn","version":"4.14.1"}}}`, "yarn.lock": berryLockAt("10")}, nil, 0},
		{"devEngines range", map[string]string{"package.json": `{"devEngines":{"packageManager":{"name":"yarn","version":"^4.0.0"}}}`, "yarn.lock": berryLockAt("10")}, nil, day},
		{"yarnPath over packageManager", map[string]string{"package.json": pin("4.14.1"), "yarn.lock": berryLockAt("10"), ".yarnrc.yml": "yarnPath: .yarn/releases/yarn-4.19.0.cjs\n"}, nil, day},
		{"older yarnPath", map[string]string{"package.json": `{"name":"app"}`, "yarn.lock": berryLockAt("10"), ".yarnrc.yml": "yarnPath: .yarn/releases/yarn-4.12.0.cjs\n"}, nil, 0},

		{"set to 0", map[string]string{"package.json": pin("4.19.0"), "yarn.lock": berryLockAt("10"), ".yarnrc.yml": "npmMinimalAgeGate: 0\n"}, nil, 0},
		{"set to 3d", map[string]string{"package.json": pin("4.19.0"), "yarn.lock": berryLockAt("10"), ".yarnrc.yml": "npmMinimalAgeGate: 3d\n"}, nil, 3 * day},
		{"set on 4.12.0", map[string]string{"package.json": pin("4.12.0"), "yarn.lock": berryLockAt("8"), ".yarnrc.yml": "npmMinimalAgeGate: 60\n"}, nil, time.Hour},
		{"set in the environment", map[string]string{"package.json": pin("4.19.0")}, map[string]string{"YARN_NPM_MINIMAL_AGE_GATE": "0"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeFiles(t, root, tc.files)
			a := New(Options{Home: t.TempDir(), Env: envMap(tc.env)})
			cfg := a.client.projectConfig(loadDir(t, a, root)["package.json"])
			if cfg.gate.min != tc.want {
				t.Errorf("release age = %v, want %v", cfg.gate.min, tc.want)
			}
		})
	}

	// A member follows the yarn its workspace root pins.
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"package.json":   `{"name":"r","packageManager":"yarn@4.14.1","workspaces":["m"]}`,
		"m/package.json": `{"name":"m"}`,
		"yarn.lock":      berryLockAt("10"),
	})
	a := New(Options{Home: t.TempDir(), Env: envMap(nil)})
	if got := a.client.projectConfig(loadDir(t, a, root)["m/package.json"]).gate.min; got != 0 {
		t.Errorf("member: release age = %v, want the root's yarn 4.14.1 to have none", got)
	}
}

// A scope's npmMinimalAgeGate takes the place of the top-level one, of the
// variable too, for the scope's packages. From yarn 4.17.0 an npmScopes entry
// without one gets a day, whatever the top level says; earlier yarns read none
// there. Checked with yarn 4.12, 4.15, 4.16, 4.17, 4.18 and 4.19.
func TestYarnScopeReleaseAgeReplacesTheTopLevelOne(t *testing.T) {
	const (
		day    = 24 * time.Hour
		server = "    npmRegistryServer: https://corp.example\n"
		gate2  = "    npmMinimalAgeGate: 2d\n"
		scope  = "npmScopes:\n  corp:\n"
	)
	for _, tc := range []struct {
		name, yarn, lock, home, rc, env string
		corp, other                     time.Duration
	}{
		{"scope over top", "4.19.0", "10", "", "npmMinimalAgeGate: 5d\n" + scope + gate2, "", 2 * day, 5 * day},
		{"scope over 0", "4.19.0", "10", "", "npmMinimalAgeGate: 0\n" + scope + gate2, "", 2 * day, 0},
		{"scope of 0", "4.19.0", "10", "", "npmMinimalAgeGate: 5d\n" + scope + "    npmMinimalAgeGate: 0\n", "", 0, 5 * day},
		{"scope over the variable", "4.19.0", "10", "", scope + gate2, "0", 2 * day, 0},
		{"entry without a gate", "4.19.0", "10", "", "npmMinimalAgeGate: 5d\n" + scope + server, "", day, 5 * day},
		{"entry without a gate, top 0", "4.17.0", "10", "", "npmMinimalAgeGate: 0\n" + scope + server, "", day, 0},
		{"entry without a gate, older lockfile", "4.19.0", "8", "", scope + server, "", day, 0},
		{"gate from the home file", "4.19.0", "10", scope + gate2, scope + server, "", 2 * day, day},
		{"project over the home file", "4.19.0", "10", scope + gate2, scope + "    npmMinimalAgeGate: 3d\n", "", 3 * day, day},
		{"scope written with @", "4.19.0", "10", "", "npmScopes:\n  \"@corp\":\n" + gate2, "", day, day},
		{"4.16.0", "4.16.0", "10", "", "npmMinimalAgeGate: 5d\n" + scope + server, "", 5 * day, 5 * day},
		{"yarn not known", "", "10", "", scope + gate2, "", 2 * day, day},
		{"yarn not known, the longer one", "", "10", "", "npmMinimalAgeGate: 5d\n" + scope + server, "", 5 * day, 5 * day},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, home := t.TempDir(), t.TempDir()
			manifest := `{"name":"app"}`
			if tc.yarn != "" {
				manifest = `{"name":"app","packageManager":"yarn@` + tc.yarn + `"}`
			}
			writeFiles(t, root, map[string]string{"package.json": manifest, "yarn.lock": berryLockAt(tc.lock), ".yarnrc.yml": tc.rc})
			writeFiles(t, home, map[string]string{".yarnrc.yml": tc.home})
			env := map[string]string{}
			if tc.env != "" {
				env["YARN_NPM_MINIMAL_AGE_GATE"] = tc.env
			}
			a := New(Options{Home: home, Env: envMap(env)})
			cfg := a.client.projectConfig(loadDir(t, a, root)["package.json"])
			for name, want := range map[string]time.Duration{"@corp/a": tc.corp, "a": tc.other, "@other/a": tc.other} {
				got := time.Duration(0)
				if gate := cfg.gateFor(name); gate != nil {
					got = gate.min
				}
				if got != want {
					t.Errorf("%s: release age = %v, want %v", name, got, want)
				}
			}
		})
	}

	// The row, add and the lockfile follow the scope's gate, and
	// npmPreapprovedPackages exempts from it.
	pkgs := []fakePkg{
		fpkg("@corp/a", rel("1.0.0", 0), rel("1.1.0", 0).young()),
		fpkg("@corp/ok", rel("1.0.0", 0), rel("1.1.0", 0).young()),
		fpkg("b", rel("1.0.0", 0).with("@corp/a", "^1.0.0", "@corp/ok", "^1.0.0"), rel("1.1.0", 0).with("@corp/a", "^1.0.0", "@corp/ok", "^1.0.0").young()),
	}
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"package.json": `{"name":"app","packageManager":"yarn@4.19.0","dependencies":{"@corp/a":"^1.0.0","b":"^1.0.0"}}`,
		"yarn.lock":    berryLockAt("10"),
		".yarnrc.yml":  "npmMinimalAgeGate: 0\nnpmPreapprovedPackages:\n  - \"@corp/ok\"\n" + scope + gate2,
	})
	a := New(Options{HTTP: handlerDoer{newFakeNpm(fakeRegistryURL, pkgs...)}, Home: t.TempDir(), Env: envMap(map[string]string{"YARN_NPM_REGISTRY_SERVER": strings.TrimSuffix(fakeRegistryURL, "/")})})
	p := loadDir(t, a, root)["package.json"]
	results := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})[0]
	const why = "1.1.0 is less than 2 days old: the configured minimum release age holds it back."
	if v := depResult(t, p, results, "@corp/a").Versions[0]; !v.Unlisted || v.Reason != why {
		t.Errorf("@corp/a: %+v, want it held: %s", v, why)
	}
	if v := depResult(t, p, results, "b").Versions[0]; v.Unlisted {
		t.Errorf("b is held: %+v", v)
	}
	if info, err := a.Package(context.Background(), p, "@corp/a"); err != nil || len(info.Versions) != 1 || len(info.LeftOut) != 1 {
		t.Errorf("Package = %+v, %v; want 1.1.0 left out", info, err)
	}
	change, _, ok, whyNot, err := a.WriteLock(context.Background(), filepath.Join(root, "yarn.lock"), nil, nil)
	if err != nil || !ok {
		t.Fatalf("yarn.lock not written: %s, %v", whyNot, err)
	}
	for _, want := range []string{"@corp/a@npm:1.0.0", "@corp/ok@npm:1.1.0", "b@npm:1.1.0"} {
		if !strings.Contains(string(change.After), `resolution: "`+want+`"`) {
			t.Errorf("yarn.lock has no %s:\n%s", want, change.After)
		}
	}
}

// Under yarn's default a version younger than a day is held back with the
// reason, from the row's versions and from add's.
func TestYarnDefaultReleaseAgeHoldsVersions(t *testing.T) {
	reg := newFakeNpm("", fpkg("a", rel("1.0.0", 0), rel("1.1.0", 0).young()), fpkg("ok", rel("1.0.0", 0), rel("1.1.0", 0).young()))
	srv := httptest.NewServer(reg)
	defer srv.Close()
	reg.base = srv.URL + "/"
	for _, tc := range []struct {
		name, yarn, lock, rc string
		held                 bool
		reason               string
	}{
		{"default", "4.19.0", "10", "", true, "1.1.0 is less than 1 day old: yarn 4.15 and later hold new versions back that long by default."},
		{"set", "4.19.0", "10", "npmMinimalAgeGate: 3d\n", true, "1.1.0 is less than 3 days old: the configured minimum release age holds it back."},
		{"set to 0", "4.19.0", "10", "npmMinimalAgeGate: 0\n", false, ""},
		{"4.14.0", "4.14.0", "9", "", false, ""},
		{"set on 4.12.0", "4.12.0", "8", "npmMinimalAgeGate: 1440\n", true, "1.1.0 is less than 1 day old: the configured minimum release age holds it back."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeFiles(t, root, map[string]string{
				"package.json": `{"name":"app","packageManager":"yarn@` + tc.yarn + `","dependencies":{"a":"^1.0.0","ok":"^1.0.0"}}`,
				"yarn.lock":    berryLockAt(tc.lock),
				".yarnrc.yml":  "npmRegistryServer: \"" + srv.URL + "\"\nnpmPreapprovedPackages:\n  - ok\n" + tc.rc,
			})
			a := New(Options{Home: t.TempDir(), Env: envMap(nil)})
			p := loadDir(t, a, root)["package.json"]
			results := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})[0]
			got := depResult(t, p, results, "a")
			if len(got.Versions) != 2 {
				t.Fatalf("versions = %+v, error %q", got.Versions, got.Err)
			}
			if v := got.Versions[0]; v.Version != "1.1.0" || v.Unlisted != tc.held || v.Reason != tc.reason {
				t.Errorf("newest = %+v; want held %v, reason %q", v, tc.held, tc.reason)
			}
			if v := depResult(t, p, results, "ok").Versions[0]; v.Unlisted || v.Reason != "" {
				t.Errorf("a preapproved package is held: %+v", v)
			}
			info, err := a.Package(context.Background(), p, "a")
			if err != nil || (len(info.Versions) == 1) != tc.held {
				t.Errorf("Package versions = %+v, %v; want 1.1.0 left out: %v", info.Versions, err, tc.held)
			}
		})
	}
}

// The yarn.lock written holds back young versions of transitive packages
// too, as yarn install resolves them.
func TestYarnLockFollowsTheReleaseAge(t *testing.T) {
	pkgs := []fakePkg{
		fpkg("a", rel("1.0.0", 0).with("b", "^1.0.0", "ok", "^1.0.0", "tagged", "latest")),
		fpkg("b", rel("1.0.0", 0), rel("1.1.0", 0).young()),
		fpkg("ok", rel("1.0.0", 0), rel("1.1.0", 0).young()),
		fpkg("tagged", rel("1.0.0", 0), rel("1.1.0-rc.1", 0), rel("1.1.0", 0).young()),
		fpkg("new", rel("1.0.0", 0), rel("1.1.0", 0).young()),
	}
	write := func(t *testing.T, yarn, lock, rc, deps string) (string, bool, string) {
		t.Helper()
		dir := t.TempDir()
		writeScenarioFiles(t, dir, map[string]string{
			"package.json": `{"name":"app","packageManager":"yarn@` + yarn + `","dependencies":{` + deps + `}}`,
			"yarn.lock":    berryLockAt(lock),
			".yarnrc.yml":  "npmPreapprovedPackages:\n  - ok\n" + rc,
		})
		a := New(Options{HTTP: handlerDoer{newFakeNpm(fakeRegistryURL, pkgs...)}, Home: t.TempDir(), Env: envMap(map[string]string{"YARN_NPM_REGISTRY_SERVER": strings.TrimSuffix(fakeRegistryURL, "/")})})
		change, _, ok, why, err := a.WriteLock(context.Background(), filepath.Join(dir, "yarn.lock"), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return string(change.After), ok, why
	}
	for _, tc := range []struct {
		name, yarn, lock, rc string
		b, tagged            string
	}{
		{"default", "4.19.0", "10", "", "1.0.0", "1.0.0"},
		{"set", "4.19.0", "10", "npmMinimalAgeGate: 2h\n", "1.0.0", "1.0.0"},
		{"set to 0", "4.19.0", "10", "npmMinimalAgeGate: 0\n", "1.1.0", "1.1.0"},
		{"4.14.0", "4.14.0", "9", "", "1.1.0", "1.1.0"},
		{"set on 4.14.0", "4.14.0", "9", "npmMinimalAgeGate: 1440\n", "1.0.0", "1.0.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok, why := write(t, tc.yarn, tc.lock, tc.rc, `"a":"^1.0.0"`)
			if !ok {
				t.Fatalf("not written: %s", why)
			}
			for _, want := range []string{"b@npm:" + tc.b, "ok@npm:1.1.0", "tagged@npm:" + tc.tagged} {
				if !strings.Contains(got, `resolution: "`+want+`"`) {
					t.Errorf("yarn.lock has no %s:\n%s", want, got)
				}
			}
		})
	}
	// yarn install fails when a range allows only young versions (YN0016).
	if _, ok, why := write(t, "4.19.0", "10", "", `"new":"^1.1.0"`); ok || why != "the release-age gate holds back every version of new that ^1.1.0 allows" {
		t.Errorf("ok %v, why %q", ok, why)
	}
}
