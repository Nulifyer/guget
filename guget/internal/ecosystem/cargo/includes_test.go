package cargo

import (
	"path/filepath"
	"slices"
	"testing"
)

// A separate workspace's Cargo.lock includes the crates it reaches by path
// outside itself: through an inherited declaration, and through another
// such crate, but not through that crate's dev-dependencies, not its own
// members, and not a crate its Cargo.lock does not list.
func TestLoadSetsLockIncludes(t *testing.T) {
	pkg := func(name, deps string) string {
		return "[package]\nname = \"" + name + "\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n" + deps
	}
	lock := func(paths ...string) string {
		out := "version = 4\n"
		for _, p := range paths {
			out += "\n[[package]]\nname = \"" + p + "\"\nversion = \"0.1.0\"\n"
		}
		return out
	}
	root := writeTree(t, map[string]string{
		"Cargo.toml":             "[workspace]\nmembers = [\"crates/app\", \"crates/core\"]\n\n[workspace.dependencies]\ncore = { path = \"crates/core\" }\n",
		"Cargo.lock":             lock("app", "core"),
		"crates/app/Cargo.toml":  pkg("app", "[dependencies]\ncore.workspace = true\n\n[dev-dependencies]\ntestkit = { path = \"../../testkit\" }\n"),
		"crates/core/Cargo.toml": pkg("core", ""),
		"testkit/Cargo.toml":     pkg("testkit", ""),
		"fuzz/Cargo.toml":        pkg("app-fuzz", "[workspace]\nmembers = [\".\"]\n\n[dependencies]\napp = { path = \"../crates/app\" }\nhelper = { path = \"helper\" }\n"),
		"fuzz/helper/Cargo.toml": pkg("helper", ""),
		"fuzz/Cargo.lock":        lock("app", "app-fuzz", "core", "helper"),
		"stale/Cargo.toml":       pkg("stale", "[dependencies]\ntestkit = { path = \"../testkit\" }\n"),
		"stale/Cargo.lock":       lock("stale"),
	})
	var files []string
	for _, f := range []string{"Cargo.toml", "crates/app/Cargo.toml", "crates/core/Cargo.toml", "testkit/Cargo.toml", "fuzz/Cargo.toml", "fuzz/helper/Cargo.toml", "stale/Cargo.toml"} {
		files = append(files, filepath.Join(root, filepath.FromSlash(f)))
	}
	projects, _ := newTestAdapter(t, Options{}).Load(root, files)
	got := map[string][]string{}
	for _, p := range projects {
		rel, _ := filepath.Rel(root, p.Manifest)
		for _, inc := range p.LockIncludes {
			r, _ := filepath.Rel(root, inc)
			got[filepath.ToSlash(rel)] = append(got[filepath.ToSlash(rel)], filepath.ToSlash(r))
		}
		if len(p.References) > 0 {
			t.Errorf("%s: References = %q, want none", rel, p.References)
		}
	}
	want := map[string][]string{"fuzz/Cargo.toml": {"crates/app/Cargo.toml", "crates/core/Cargo.toml"}}
	if len(got) != len(want) || !slices.Equal(got["fuzz/Cargo.toml"], want["fuzz/Cargo.toml"]) {
		t.Errorf("LockIncludes = %q, want %q", got, want)
	}
}
