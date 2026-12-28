package npm

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// npmLockedProject writes an npm project whose package-lock.json resolves
// each dependency at the version given, and loads it with an adapter that
// reads the registry at registry.
func npmLockedProject(t *testing.T, registry string, deps map[string][2]string) (*Adapter, ecosystem.Project) {
	t.Helper()
	root := t.TempDir()
	var specs, packages []string
	for name, d := range deps {
		specs = append(specs, `"`+name+`": "`+d[0]+`"`)
		packages = append(packages, `"node_modules/`+name+`": {"version": "`+d[1]+`"}`)
	}
	slices.Sort(specs)
	manifest := "{\n  \"name\": \"web\",\n  \"dependencies\": {" + strings.Join(specs, ", ") + "}\n}\n"
	lock := `{"name": "web", "lockfileVersion": 3, "requires": true, "packages": {"": {"name": "web", "dependencies": {` +
		strings.Join(specs, ", ") + `}}, ` + strings.Join(packages, ", ") + `}}`
	for name, body := range map[string]string{"package.json": manifest, "package-lock.json": lock} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	a := New(Options{Home: t.TempDir(), Env: func(k string) string {
		if k == "npm_config_registry" {
			return registry
		}
		return ""
	}})
	projects := loadDir(t, a, root)
	p, ok := projects["package.json"]
	if !ok || p.Tool != "npm" {
		t.Fatalf("projects = %+v", projects)
	}
	return a, p
}

// npm update moves a package in package-lock.json alone, to the version
// npm-pick-manifest chooses. guget uses it for a version inside the range
// only when that is npm's own choice, as the last Assess saw it.
func TestUpdateVersionMovesNpmLockfileOnlyToNpmsOwnPick(t *testing.T) {
	srv, _ := fakeRegistry(t, map[string]string{
		"semver": `{"dist-tags":{"latest":"7.7.3"},"versions":{"7.5.0":{},"7.6.0":{},"7.7.3":{}}}`,
		// latest lags behind a newer backport: npm update installs latest.
		"lagging": `{"dist-tags":{"latest":"1.2.0"},"versions":{"1.0.0":{},"1.2.0":{},"1.3.0":{}}}`,
		// The newest in range is deprecated: npm passes over it.
		"worn":   `{"dist-tags":{"latest":"2.1.0"},"versions":{"2.0.0":{},"2.0.5":{},"2.1.0":{"deprecated":"broken"}}}`,
		"pinned": `{"dist-tags":{"latest":"1.1.0"},"versions":{"1.0.0":{},"1.1.0":{}}}`,
	}, `{}`)
	a, p := npmLockedProject(t, srv.URL, map[string][2]string{
		"semver":  {"^7.5.0", "7.5.0"},
		"lagging": {"^1.0.0", "1.0.0"},
		"worn":    {"^2.0.0", "2.0.0"},
		"pinned":  {"1.0.0", "1.0.0"},
	})
	update := func(name, version string) ecosystem.Update {
		t.Helper()
		u, err := a.UpdateVersion(context.Background(), nil, p, depIndex(t, p, name), version)
		if err != nil {
			t.Fatalf("%s %s: %v", name, version, err)
		}
		return u
	}
	isEdit := func(u ecosystem.Update) bool { return len(u.Commands) == 0 && len(u.Changes) == 1 }

	// NeedsPick says which versions an Assess could turn into a move:
	// upwards, inside the range, never for an exact version's edit.
	for _, tt := range []struct {
		name, version string
		want          bool
	}{
		{"semver", "7.7.3", true},
		{"semver", "7.5.0", false}, // already there
		{"semver", "8.0.0", false}, // past the range
		{"pinned", "1.1.0", false}, // the exact spec does not allow it
	} {
		if got := a.NeedsPick(p, depIndex(t, p, tt.name), tt.version); got != tt.want {
			t.Errorf("NeedsPick(%s, %s) = %v, want %v", tt.name, tt.version, got, tt.want)
		}
	}

	// Before Assess guget cannot tell what npm would pick: it edits.
	if u := update("semver", "7.7.3"); !isEdit(u) {
		t.Errorf("before Assess: %d edits, %v; want one edit", len(u.Changes), u.Commands)
	}
	ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})

	for _, tt := range []struct{ name, version string }{
		{"semver", "7.7.3"},
		{"lagging", "1.2.0"},
		{"worn", "2.0.5"},
	} {
		u := update(tt.name, tt.version)
		want := []string{"npm", "update", tt.name, "--package-lock-only", "--ignore-scripts", "--no-save", "--no-audit", "--no-fund"}
		if len(u.Changes) != 0 || len(u.Commands) != 1 || !slices.Equal(u.Commands[0].Argv, want) || u.Commands[0].Dir != filepath.Dir(p.Lockfile) {
			t.Errorf("%s %s = %d edits, %+v; want %v in %s", tt.name, tt.version, len(u.Changes), u.Commands, want, filepath.Dir(p.Lockfile))
		}
	}
	for _, tt := range []struct{ name, version, want string }{
		{"semver", "7.6.0", `"semver": "^7.6.0"`},   // in range, but npm would take 7.7.3
		{"semver", "8.0.0", `"semver": "^8.0.0"`},   // past the range
		{"lagging", "1.3.0", `"lagging": "^1.3.0"`}, // npm would stop at latest
		{"worn", "2.1.0", `"worn": "^2.1.0"`},       // npm would pass over the deprecated version
		{"pinned", "1.1.0", `"pinned": "1.1.0"`},    // an exact version keeps its form
	} {
		u := update(tt.name, tt.version)
		if !isEdit(u) || !strings.Contains(string(u.Changes[0].After), tt.want) {
			t.Errorf("%s %s = %d edits, %v; want an edit to %s", tt.name, tt.version, len(u.Changes), u.Commands, tt.want)
		}
	}
}

func TestNpmUpdatePick(t *testing.T) {
	list := func(versions ...string) []ecosystem.PublishedVersion {
		var out []ecosystem.PublishedVersion
		for _, v := range versions {
			pv := ecosystem.PublishedVersion{Version: strings.TrimSuffix(strings.TrimSuffix(v, "!"), "~")}
			pv.Unlisted = strings.HasSuffix(v, "~")
			if strings.HasSuffix(v, "!") {
				pv.Deprecated = "deprecated"
			}
			out = append(out, pv)
		}
		return out
	}
	for _, tt := range []struct {
		versions     []ecosystem.PublishedVersion
		latest, spec string
		want         string
	}{
		{list("1.3.0", "1.2.0", "1.0.0"), "1.3.0", "^1.0.0", "1.3.0"},
		{list("1.3.0", "1.2.0", "1.0.0"), "1.2.0", "^1.0.0", "1.2.0"},
		{list("2.0.0", "1.3.0", "1.2.0"), "2.0.0", "^1.0.0", "1.3.0"},
		{list("1.3.0!", "1.2.0", "1.0.0"), "1.3.0", "^1.0.0", "1.2.0"},
		{list("1.3.0!", "1.2.0!"), "1.3.0", "^1.0.0", "1.3.0"},
		{list("1.3.0~", "1.2.0"), "1.3.0", "^1.0.0", "1.2.0"},
		{list("1.3.0-beta.1", "1.2.0"), "1.3.0-beta.1", "^1.0.0", "1.2.0"},
		{list("3.0.0"), "3.0.0", "^1.0.0", ""},
	} {
		if got := updatePick(tt.versions, tt.latest, tt.spec); got != tt.want {
			t.Errorf("updatePick(%v, latest %s, %s) = %q, want %q", tt.versions, tt.latest, tt.spec, got, tt.want)
		}
	}
}

// A package with thousands of versions, as typescript has, is picked for
// on every reassessment, so a pick parses the spec once.
func BenchmarkUpdatePick(b *testing.B) {
	var versions []ecosystem.PublishedVersion
	for major := 4; major >= 0; major-- {
		for minor := 29; minor >= 0; minor-- {
			for patch := 19; patch >= 0; patch-- {
				versions = append(versions, ecosystem.PublishedVersion{Version: fmt.Sprintf("%d.%d.%d", major, minor, patch)})
			}
		}
	}
	for range b.N {
		if got := updatePick(versions, "9.0.0", "~1.2.3"); got != "1.2.19" {
			b.Fatalf("pick %q", got)
		}
	}
}
