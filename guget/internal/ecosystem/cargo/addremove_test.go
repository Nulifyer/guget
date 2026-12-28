package cargo

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// The expected outputs below are what cargo add and cargo remove write for
// the same input (cargo 1.100); oracle_edit_integration_test.go checks them
// against the real cargo.

const pkg = "[package]\nname = \"probe\"\nversion = \"0.1.0\"\n"

// loadTree loads every Cargo.toml in files from a new tree.
func loadTree(t *testing.T, a *Adapter, files map[string]string) (string, []ecosystem.Project) {
	t.Helper()
	root := writeTree(t, files)
	var paths []string
	for name := range files {
		if filepath.Base(name) == "Cargo.toml" {
			paths = append(paths, filepath.Join(root, filepath.FromSlash(name)))
		}
	}
	projects, warnings := a.Load(root, paths)
	warnings = withoutLockNotes(warnings)
	if len(warnings) > 0 {
		t.Fatalf("warnings: %q", warnings)
	}
	return root, projects
}

func projectFor(t *testing.T, projects []ecosystem.Project, manifest string) ecosystem.Project {
	t.Helper()
	for _, p := range projects {
		if p.Manifest == manifest {
			return p
		}
	}
	t.Fatalf("no project %s", manifest)
	return ecosystem.Project{}
}

// afterChanges maps each changed file, relative to root, to its new text.
func afterChanges(t *testing.T, root string, changes []edit.Change) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, c := range changes {
		rel, _ := filepath.Rel(root, c.Path)
		out[filepath.ToSlash(rel)] = string(c.After)
	}
	return out
}

func TestAddDependency(t *testing.T) {
	tests := []struct {
		name, before, dep, version, kind, after string
	}{
		{"sorted", pkg + "\n[dependencies]\nanyhow = \"1\"\nrand = \"0.8\"\n", "log", "0.4.20", "dependencies",
			pkg + "\n[dependencies]\nanyhow = \"1\"\nlog = \"0.4.20\"\nrand = \"0.8\"\n"},
		{"before a commented key", pkg + "\n[dependencies]\nanyhow = \"1\"\n\n# about rand\nrand = \"0.8\"\n", "log", "0.4.20", "dependencies",
			pkg + "\n[dependencies]\nanyhow = \"1\"\nlog = \"0.4.20\"\n\n# about rand\nrand = \"0.8\"\n"},
		{"unsorted appends", pkg + "\n[dependencies]\nrand = \"0.8\"\nanyhow = \"1\"\n\n[dependencies.tokio]\nversion = \"1\"\n", "log", "0.4.20", "dependencies",
			pkg + "\n[dependencies]\nrand = \"0.8\"\nanyhow = \"1\"\nlog = \"0.4.20\"\n\n[dependencies.tokio]\nversion = \"1\"\n"},
		{"subtables do not count for order", pkg + "\n[dependencies]\nanyhow = \"1\"\ntokio = \"1\"\n\n[dependencies.rand]\nversion = \"0.8\"\n", "log", "0.4.20", "dependencies",
			pkg + "\n[dependencies]\nanyhow = \"1\"\nlog = \"0.4.20\"\ntokio = \"1\"\n\n[dependencies.rand]\nversion = \"0.8\"\n"},
		{"sorting orders dotted keys", pkg + "\n[dependencies]\nanyhow = \"1\"\ntokio.version = \"1\"\ntokio.features = [\"rt\"]\n", "log", "0.4.20", "dependencies",
			pkg + "\n[dependencies]\nanyhow = \"1\"\nlog = \"0.4.20\"\ntokio.features = [\"rt\"]\ntokio.version = \"1\"\n"},
		{"empty table", pkg + "\n[dev-dependencies]\n", "log", "0.4.20", "dev-dependencies",
			pkg + "\n[dev-dependencies]\nlog = \"0.4.20\"\n"},
		{"implicit table", pkg + "\n# about anyhow\n[dependencies.anyhow]\nversion = \"1\"\n", "log", "0.4.20", "dependencies",
			pkg + "\n[dependencies]\nlog = \"0.4.20\"\n\n# about anyhow\n[dependencies.anyhow]\nversion = \"1\"\n"},
		{"new table before closing comments", pkg + "\n[dev-dependencies]\nrand = \"0.8\"\n\n# end\n", "log", "0.4.20", "dependencies",
			pkg + "\n[dev-dependencies]\nrand = \"0.8\"\n\n[dependencies]\nlog = \"0.4.20\"\n\n# end\n"},
		{"no final newline", strings.TrimSuffix(pkg, "\n"), "log", "0.4.20", "build-dependencies",
			pkg + "\n[build-dependencies]\nlog = \"0.4.20\"\n"},
		{"indented keys", pkg + "\n[dependencies]\n  anyhow   =   \"1\"\n  rand = \"0.8\" # r\n[dev-dependencies]\n", "tokio", "1.40.0", "dependencies",
			pkg + "\n[dependencies]\n  anyhow   =   \"1\"\n  rand = \"0.8\" # r\ntokio = \"1.40.0\"\n[dev-dependencies]\n"},
		{"CRLF", strings.ReplaceAll(pkg+"\n[dependencies]\nrand = \"0.8\"\n", "\n", "\r\n"), "anyhow", "1.0.80", "dependencies",
			strings.ReplaceAll(pkg+"\n[dependencies]\nanyhow = \"1.0.80\"\nrand = \"0.8\"\n", "\n", "\r\n")},
		{"prerelease", pkg, "serde", "2.0.0-alpha.1", "dependencies", pkg + "\n[dependencies]\nserde = \"2.0.0-alpha.1\"\n"},
		{"same crate in another table", pkg + "\n[dependencies]\nlog = \"0.4\"\n", "log", "0.4.20", "dev-dependencies",
			pkg + "\n[dependencies]\nlog = \"0.4\"\n\n[dev-dependencies]\nlog = \"0.4.20\"\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestAdapter(t, Options{})
			root, projects := loadTree(t, a, map[string]string{"Cargo.toml": tc.before})
			changes, err := a.AddDependency(context.Background(), nil, projects[0], tc.dep, tc.version, tc.kind)
			if err != nil {
				t.Fatal(err)
			}
			if got := afterChanges(t, root, changes)["Cargo.toml"]; got != tc.after {
				t.Errorf("got:\n%s\nwant:\n%s", got, tc.after)
			}
		})
	}
}

const wsRootManifest = `[workspace]
members = ["a", "b"]

[workspace.dependencies]
# log for everyone
log = "0.4.20"
tokio = { version = "1" }   # unused
rand07 = { package = "rand", version = "0.7" }
serde = "1"
anyhow = "=1.0.80"
git-only = { git = "https://example.com/g" }
`

const wsMemberA = `[package]
name = "a"

[dependencies]
anyhow = "1"
log.workspace = true
serde = { workspace = true, optional = true }
`

const wsMemberB = `[package]
name = "b"

[dependencies]
log = { workspace = true }

[dev-dependencies]
serde.workspace = true
`

func wsFiles() map[string]string {
	return map[string]string{"Cargo.toml": wsRootManifest, "a/Cargo.toml": wsMemberA, "b/Cargo.toml": wsMemberB}
}

func TestAddDependencyWorkspace(t *testing.T) {
	tests := []struct {
		name, dep, version, kind, line string
	}{
		{"inherits when the workspace requirement matches", "serde", "1.0.200", "dependencies", "serde.workspace = true"},
		{"inherits for a build dependency", "tokio", "1.40.0", "build-dependencies", "tokio.workspace = true"},
		{"inherits a git dependency", "git-only", "0.1.0", "dependencies", "git-only.workspace = true"},
		{"writes the version outside the requirement", "anyhow", "1.0.90", "dependencies", `anyhow = "1.0.90"`},
		{"matches the key, not the package", "rand", "0.7.3", "dependencies", `rand = "0.7.3"`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestAdapter(t, Options{})
			root, projects := loadTree(t, a, wsFiles())
			b := projectFor(t, projects, filepath.Join(root, "b", "Cargo.toml"))
			changes, err := a.AddDependency(context.Background(), nil, b, tc.dep, tc.version, tc.kind)
			if err != nil {
				t.Fatal(err)
			}
			got := afterChanges(t, root, changes)
			if len(got) != 1 || !strings.Contains(got["b/Cargo.toml"], "\n"+tc.line+"\n") {
				t.Errorf("got %q, want a line %q", got, tc.line)
			}
		})
	}
}

func TestAddDependencyDefaultRegistry(t *testing.T) {
	a := newTestAdapter(t, Options{})
	root, projects := loadTree(t, a, map[string]string{
		"Cargo.toml":         pkg + "\n[dependencies]\nanyhow = \"1\"\n",
		".cargo/config.toml": "[registry]\ndefault = \"corp\"\n[registries.corp]\nindex = \"sparse+https://corp.example/\"\n",
	})
	changes, err := a.AddDependency(context.Background(), nil, projects[0], "log", "0.4.20", "dependencies")
	if err != nil {
		t.Fatal(err)
	}
	want := pkg + "\n[dependencies]\nanyhow = \"1\"\nlog = { version = \"0.4.20\", registry = \"corp\" }\n"
	if got := afterChanges(t, root, changes)["Cargo.toml"]; got != want {
		t.Errorf("got:\n%s", got)
	}
	// CARGO_REGISTRY_DEFAULT=crates-io overrides the file.
	a = newTestAdapter(t, Options{Env: func(k string) string {
		if k == "CARGO_REGISTRY_DEFAULT" {
			return "crates-io"
		}
		return ""
	}})
	projects, _ = a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
	changes, err = a.AddDependency(context.Background(), nil, projects[0], "log", "0.4.20", "dependencies")
	if err != nil {
		t.Fatal(err)
	}
	if got := afterChanges(t, root, changes)["Cargo.toml"]; !strings.Contains(got, "\nlog = \"0.4.20\"\n") {
		t.Errorf("got:\n%s", got)
	}
}

func TestAddDependencyRefusals(t *testing.T) {
	tests := []struct {
		name, manifest, dep, version, kind, want string
	}{
		{"declared", pkg + "\n[dependencies]\nlog = \"0.4\"\n", "log", "0.4.20", "dependencies", "already declares log"},
		{"declared renamed", pkg + "\n[dependencies]\nlogger = { package = \"log\", version = \"0.4\" }\n", "log", "0.4.20", "dependencies", "already declares log"},
		{"virtual", "[workspace]\nmembers = []\n", "log", "0.4.20", "dependencies", "virtual workspace manifest"},
		{"virtual without a kind", "[workspace]\nmembers = []\n", "log", "0.4.20", "", "virtual workspace manifest"},
		{"kind", pkg, "log", "0.4.20", "devDependencies", "no \"devDependencies\" table"},
		{"name", pkg, "9lives", "1.0.0", "dependencies", "not a crate name"},
		{"version", pkg, "log", "^0.4", "dependencies", "not a version"},
		{"underscore", pkg + "\n[dev_dependencies]\nrand = \"0.8\"\n", "log", "0.4.20", "dev-dependencies", "[dev_dependencies] spelling"},
		{"inline table", "dependencies = { rand = \"0.8\" }\n" + pkg, "log", "0.4.20", "dependencies", "inline table or dotted keys"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestAdapter(t, Options{})
			root := writeTree(t, map[string]string{"Cargo.toml": tc.manifest})
			project := ecosystem.Project{Ecosystem: ecosystem.Cargo, Manifest: filepath.Join(root, "Cargo.toml")}
			before, _ := os.ReadFile(project.Manifest)
			_, err := a.AddDependency(context.Background(), nil, project, tc.dep, tc.version, tc.kind)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
			if after, _ := os.ReadFile(project.Manifest); string(after) != string(before) {
				t.Error("a refused add wrote the file")
			}
		})
	}
}

func TestAddPlaces(t *testing.T) {
	a := newTestAdapter(t, Options{})
	root, projects := loadTree(t, a, wsFiles())
	if got := ecosystem.PlaceKinds(a.AddPlaces(projectFor(t, projects, filepath.Join(root, "a", "Cargo.toml")))); !reflect.DeepEqual(got, []string{"dependencies", "dev-dependencies", "build-dependencies"}) {
		t.Errorf("member kinds = %v", got)
	}
	if got := ecosystem.PlaceKinds(a.AddPlaces(projectFor(t, projects, filepath.Join(root, "Cargo.toml")))); len(got) != 0 {
		t.Errorf("virtual root kinds = %v", got)
	}
}

// removeAt removes the declaration with this key, kind, and target from
// the project at manifest, and returns the changed files.
func removeAt(t *testing.T, a *Adapter, root string, projects []ecosystem.Project, manifest, key, kind, target string) (map[string]string, error) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(manifest))
	data, _ := os.ReadFile(path)
	m, err := parseManifest(path, data)
	if err != nil {
		t.Fatal(err)
	}
	entries := append(append([]*depEntry(nil), m.deps...), m.wsDeps...)
	for i, e := range entries {
		if e.key == key && e.kind == kind && e.target == target {
			changes, err := a.RemoveDependency(context.Background(), nil, projectFor(t, projects, path), i)
			if err != nil {
				return nil, err
			}
			return afterChanges(t, root, changes), nil
		}
	}
	t.Fatalf("no %s in %s", key, manifest)
	return nil, nil
}

const featuresManifest = pkg + `
[features]
multi = [
    "rand/std",
    # keep this note
    "log",
]
last = [
    "anyhow",
    "rand?/std", # trailing note
]
first = [ "rand", "anyhow" ]
trail = ["anyhow", "rand",]
only = [
  "rand"
]
named = ["log/std"]

[dependencies]
anyhow = { version = "1", optional = true }
rand = { version = "0.8", optional = true }
log = { version = "0.4", optional = true }
`

func TestRemoveDependency(t *testing.T) {
	tests := []struct {
		name, before, key, kind, target, after string
	}{
		{"leading comments go too", pkg + "\n[dependencies]\nanyhow = \"1\"\n\n# about rand\nrand = \"0.8\"\ntokio = \"1\"   # keep\n", "rand", "dependencies", "",
			pkg + "\n[dependencies]\nanyhow = \"1\"\ntokio = \"1\"   # keep\n"},
		{"subtable", pkg + "\n[dependencies]\nserde = \"1\"\n\n[dependencies.log]\nversion = \"0.4\"\n\n[dev-dependencies]\ntokio = \"1\"\n", "log", "dependencies", "",
			pkg + "\n[dependencies]\nserde = \"1\"\n\n[dev-dependencies]\ntokio = \"1\"\n"},
		{"dotted keys", pkg + "\n[dependencies]\nanyhow = \"1\"\ntokio.version = \"1\"\ntokio.features = [\"rt\"]\n", "tokio", "dependencies", "",
			pkg + "\n[dependencies]\nanyhow = \"1\"\n"},
		{"emptied table goes", pkg + "\n[dev-dependencies]\ntokio = \"1\"\n\n[target.'cfg(unix)'.dependencies]\ntokio = \"1\"\n", "tokio", "dev-dependencies", "",
			pkg + "\n[target.'cfg(unix)'.dependencies]\ntokio = \"1\"\n"},
		{"target table", pkg + "\n[dev-dependencies]\ntokio = \"1\"\n\n[target.'cfg(unix)'.dependencies]\ntokio = \"1\"\n", "tokio", "dependencies", "cfg(unix)",
			pkg + "\n[dev-dependencies]\ntokio = \"1\"\n"},
		{"implicit table's last subtable", pkg + "\n# about anyhow\n[dependencies.anyhow]\nversion = \"1\"\n\n[dev-dependencies]\nrand = \"0.8\"\n", "anyhow", "dependencies", "",
			pkg + "\n[dev-dependencies]\nrand = \"0.8\"\n"},
		{"CRLF", strings.ReplaceAll(pkg+"\n[dependencies]\nanyhow = \"1\"\nrand = \"0.8\"\n", "\n", "\r\n"), "anyhow", "dependencies", "",
			strings.ReplaceAll(pkg+"\n[dependencies]\nrand = \"0.8\"\n", "\n", "\r\n")},
		{"features, none left", featuresManifest, "rand", "dependencies", "", pkg + `
[features]
multi = [

    # keep this note
    "log",
]
last = [
    "anyhow",
 # trailing note
]
first = [ "anyhow" ]
trail = ["anyhow",]
only = [

]
named = ["log/std"]

[dependencies]
anyhow = { version = "1", optional = true }
log = { version = "0.4", optional = true }
`},
		{"features, required left", featuresManifest + "\n[dev-dependencies]\nrand = \"0.8\"\n", "rand", "dependencies", "", pkg + `
[features]
multi = [
    "rand/std",
    # keep this note
    "log",
]
last = [
    "anyhow",
    "rand/std", # trailing note
]
first = [ "anyhow" ]
trail = ["anyhow",]
only = [

]
named = ["log/std"]

[dependencies]
anyhow = { version = "1", optional = true }
log = { version = "0.4", optional = true }

[dev-dependencies]
rand = "0.8"
`},
		{"features, optional left", featuresManifest + "\n[dev-dependencies]\nrand = \"0.8\"\n", "rand", "dev-dependencies", "", featuresManifest},
		{"explicit dep: activation", pkg + "\n[features]\nx = [\"dep:rand\", \"rand/std\"]\ny = [\"rand?/std\", \"x\"]\nrand = []\n\n[dependencies]\nrand = { version = \"0.8\", optional = true }\n\n[dev-dependencies]\nrand = \"0.8\"\n",
			"rand", "dependencies", "",
			pkg + "\n[features]\nx = [ \"rand/std\"]\ny = [\"rand/std\", \"x\"]\nrand = []\n\n[dev-dependencies]\nrand = \"0.8\"\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestAdapter(t, Options{})
			root, projects := loadTree(t, a, map[string]string{"Cargo.toml": tc.before})
			got, err := removeAt(t, a, root, projects, "Cargo.toml", tc.key, tc.kind, tc.target)
			if err != nil {
				t.Fatal(err)
			}
			if got["Cargo.toml"] != tc.after {
				t.Errorf("got:\n%s\nwant:\n%s", got["Cargo.toml"], tc.after)
			}
		})
	}
}

func TestRemoveDependencyWorkspace(t *testing.T) {
	a := newTestAdapter(t, Options{})
	root, projects := loadTree(t, a, wsFiles())

	// Removing anything from a member drops the workspace entries no member
	// inherits, as cargo remove does.
	got, err := removeAt(t, a, root, projects, "a/Cargo.toml", "anyhow", "dependencies", "")
	if err != nil {
		t.Fatal(err)
	}
	wantRoot := `[workspace]
members = ["a", "b"]

[workspace.dependencies]
# log for everyone
log = "0.4.20"
serde = "1"
`
	if got["Cargo.toml"] != wantRoot {
		t.Errorf("root:\n%s", got["Cargo.toml"])
	}
	if got["a/Cargo.toml"] != strings.Replace(wsMemberA, "anyhow = \"1\"\n", "", 1) {
		t.Errorf("a:\n%s", got["a/Cargo.toml"])
	}

	// log stays while b inherits it.
	got, err = removeAt(t, a, root, projects, "a/Cargo.toml", "log", "dependencies", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got["Cargo.toml"], "\nlog = \"0.4.20\"\n") {
		t.Errorf("root lost log while b inherits it:\n%s", got["Cargo.toml"])
	}

	// A workspace entry members inherit cannot be removed directly.
	if _, err := removeAt(t, a, root, projects, "Cargo.toml", "log", "workspace", ""); err == nil || !strings.Contains(err.Error(), "a, b") {
		t.Errorf("removing an inherited workspace entry: %v", err)
	}
	// One no member uses can.
	got, err = removeAt(t, a, root, projects, "Cargo.toml", "tokio", "workspace", "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got["Cargo.toml"], "tokio") || !strings.Contains(got["Cargo.toml"], "rand07") {
		t.Errorf("root:\n%s", got["Cargo.toml"])
	}
}

func TestRemoveDependencyRootPackage(t *testing.T) {
	before := pkg + "\n[workspace]\n\n[workspace.dependencies]\nlog = \"0.4\"\nanyhow = \"1\"\n\n[dependencies]\nanyhow.workspace = true\nlog = { workspace = true }\n"
	a := newTestAdapter(t, Options{})
	root, projects := loadTree(t, a, map[string]string{"Cargo.toml": before})
	got, err := removeAt(t, a, root, projects, "Cargo.toml", "log", "dependencies", "")
	if err != nil {
		t.Fatal(err)
	}
	want := pkg + "\n[workspace]\n\n[workspace.dependencies]\nanyhow = \"1\"\n\n[dependencies]\nanyhow.workspace = true\n"
	if len(got) != 1 || got["Cargo.toml"] != want {
		t.Errorf("got %q", got)
	}
}

func TestRemoveDependencyRefusals(t *testing.T) {
	a := newTestAdapter(t, Options{})
	root, projects := loadTree(t, a, map[string]string{"Cargo.toml": pkg + "\n[dev_dependencies]\nrand = \"0.8\"\n"})
	if _, err := removeAt(t, a, root, projects, "Cargo.toml", "rand", "dev-dependencies", ""); err == nil || !strings.Contains(err.Error(), "dev_dependencies") {
		t.Errorf("underscore: %v", err)
	}
	root, projects = loadTree(t, a, map[string]string{"Cargo.toml": pkg + "\n[target.'cfg(unix)']\ndependencies = { rand = \"0.8\" }\n"})
	if _, err := removeAt(t, a, root, projects, "Cargo.toml", "rand", "dependencies", "cfg(unix)"); err == nil || !strings.Contains(err.Error(), "inline table") {
		t.Errorf("inline: %v", err)
	}
	if _, err := a.RemoveDependency(context.Background(), nil, projects[0], 5); err == nil {
		t.Error("out of range index accepted")
	}
	// A file changed since Load is not edited blindly.
	os.WriteFile(projects[0].Manifest, []byte(pkg+"\n[dependencies]\nlog = \"0.4\"\n"), 0o644)
	if _, err := a.RemoveDependency(context.Background(), nil, projects[0], 0); err == nil || !strings.Contains(err.Error(), "changed since it was read") {
		t.Errorf("stale: %v", err)
	}
}

func TestScanStatements(t *testing.T) {
	doc := "a = \"x # not a comment [\"\n" +
		"b = [\n  \"]\", # ]\n  '''\n]'''\n]\n" +
		"\"quoted.key\".'lit' = { c = [1, 2], d = \"}\" }\r\n" +
		"\n# c\n[ target . 'cfg(unix)' . dependencies ] # h\n" +
		"[[bin]]\nname = \"\"\"\nx\"\"\"\"\n"
	var got []string
	for _, s := range scanStatements([]byte(doc)) {
		got = append(got, strings.Join(s.key, "|")+"="+doc[s.start:s.end])
	}
	want := []string{
		"a=a = \"x # not a comment [\"\n",
		"b=b = [\n  \"]\", # ]\n  '''\n]'''\n]\n",
		"quoted.key|lit=\"quoted.key\".'lit' = { c = [1, 2], d = \"}\" }\r\n",
		"=\n",
		"=# c\n",
		"target|cfg(unix)|dependencies=[ target . 'cfg(unix)' . dependencies ] # h\n",
		"bin=[[bin]]\n",
		"name=name = \"\"\"\nx\"\"\"\"\n",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}
