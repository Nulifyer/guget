package cargo

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

const editManifest = `# Top comment, kept.
[package]
name = "edits"   # trailing comment
version = "0.1.0"

[dependencies]
bare     = "1.2.3"                       # aligned comment
caret = "^0.4"
tilde = { version = "~1.9", default-features = false }   # inline table
exact = {version='=2.0.1',features=["x"]}
literal = '3.1'
spaced = {   version   =   "4.0"   ,  optional = true }
dotted.version = "5.0.0"
dotted.features = ["a"]
range = ">=1, <2"
star = "*"
wild = "1.*"
pathdep = { path = "../p", version = "1" }
gitdep = { git = "https://example.com/r" }
old_rand = { package = "rand", version = "0.7" }
rand = "0.8"

[dependencies.tabled]
# comment inside the table
version = "6.1"     # keep me
features = ["serde"]

[dev-dependencies]
bare = "1.2.3"
gte = ">=1.0"

[target.'cfg(unix)'.dependencies]
unixy = { version = "0.2.1" }
`

func editTree(t *testing.T, content string) (string, ecosystem.Project, *Adapter) {
	t.Helper()
	root := writeTree(t, map[string]string{"Cargo.toml": content})
	a := newTestAdapter(t, Options{})
	projects, warnings := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
	warnings = withoutLockNotes(warnings)
	if len(warnings) != 0 || len(projects) != 1 {
		t.Fatalf("load: %d projects, warnings %q", len(projects), warnings)
	}
	return root, projects[0], a
}

// depIndex finds the dependency with this kind, name, and spec.
func depIndex(t *testing.T, project ecosystem.Project, kind, name, spec string) int {
	t.Helper()
	for i, d := range project.Dependencies {
		if d.Kind == kind && d.Name == name && d.Spec == spec {
			return i
		}
	}
	t.Fatalf("%s has no %s %s %q", project.Manifest, kind, name, spec)
	return -1
}

func TestUpdateVersionPreservesBytes(t *testing.T) {
	tests := []struct {
		kind, name, spec, version string
		from, to                  string // the only text that may change
	}{
		{"dependencies", "bare", "1.2.3", "1.4.0", "bare     = \"1.2.3\"", "bare     = \"1.4.0\""},
		// The same crate in [dev-dependencies] is its own declaration.
		{"dev-dependencies", "bare", "1.2.3", "1.5.0", "\nbare = \"1.2.3\"", "\nbare = \"1.5.0\""},
		{"dependencies", "caret", "^0.4", "0.5.2", `caret = "^0.4"`, `caret = "^0.5.2"`},
		{"dependencies", "tilde", "~1.9", "1.10.0", `version = "~1.9"`, `version = "~1.10.0"`},
		{"dependencies", "exact", "=2.0.1", "2.1.0", `version='=2.0.1'`, `version='=2.1.0'`},
		{"dependencies", "literal", "3.1", "3.2.0", `literal = '3.1'`, `literal = '3.2.0'`},
		{"dependencies", "spaced", "4.0", "4.1.0", `version   =   "4.0"`, `version   =   "4.1.0"`},
		{"dependencies", "dotted", "5.0.0", "5.1.0", `dotted.version = "5.0.0"`, `dotted.version = "5.1.0"`},
		{"dependencies", "tabled", "6.1", "6.2.0", `version = "6.1"     # keep me`, `version = "6.2.0"     # keep me`},
		{"dev-dependencies", "gte", ">=1.0", "1.5.0", `gte = ">=1.0"`, `gte = ">=1.5.0"`},
		{"dependencies", "unixy", "0.2.1", "0.3.0", `unixy = { version = "0.2.1" }`, `unixy = { version = "0.3.0" }`},
		// Two declarations of rand: the index picks exactly one.
		{"dependencies", "rand", "0.8", "0.8.5", `rand = "0.8"` + "\n\n", `rand = "0.8.5"` + "\n\n"},
		{"dependencies", "rand", "0.7", "0.8.5", `old_rand = { package = "rand", version = "0.7" }`, `old_rand = { package = "rand", version = "0.8.5" }`},
	}
	for _, crlf := range []bool{false, true} {
		content := editManifest
		if crlf {
			content = strings.ReplaceAll(content, "\n", "\r\n")
		}
		for _, tt := range tests {
			_, project, a := editTree(t, content)
			change, err := manifestChange(a.UpdateVersion(context.Background(), nil, project, depIndex(t, project, tt.kind, tt.name, tt.spec), tt.version))
			if err != nil {
				t.Errorf("crlf=%v %s: %v", crlf, tt.name, err)
				continue
			}
			from, to := tt.from, tt.to
			if crlf {
				from, to = strings.ReplaceAll(from, "\n", "\r\n"), strings.ReplaceAll(to, "\n", "\r\n")
			}
			if strings.Count(content, from) != 1 {
				t.Fatalf("%s: test text %q must occur once", tt.name, from)
			}
			want := strings.Replace(content, from, to, 1)
			if string(change.After) != want {
				t.Errorf("crlf=%v %s %s:\n got %q\nwant %q", crlf, tt.kind, tt.name, change.After, want)
			}
			if string(change.Before) != content {
				t.Errorf("%s: Before is not the file", tt.name)
			}
		}
	}
}

func TestUpdateVersionRefusals(t *testing.T) {
	_, project, a := editTree(t, editManifest)
	byName := func(name string) int {
		for i, d := range project.Dependencies {
			if d.Name == name {
				return i
			}
		}
		t.Fatalf("no %s", name)
		return -1
	}
	tests := []struct {
		dep           int
		version, want string
	}{
		// A held range is edited by hand to go past it; a wildcard keeps
		// its form, so one it already allows has nothing to rewrite.
		{byName("range"), "2.5.0", "edit Cargo.toml by hand to go past it"},
		{byName("star"), "1.0.0", "wildcard"},
		{byName("wild"), "1.5.0", "already allows 1.5.0"},
		{byName("pathdep"), "1.5.0", "path dependency"},
		{byName("gitdep"), "1.5.0", "git dependency"},
		{-1, "1.0.0", "has no dependency -1"},
		{len(project.Dependencies), "1.0.0", "has no dependency"},
		{byName("bare"), "not-a-version", "is not a version"},
		{byName("bare"), "1.4", "is not a version"},
	}
	for _, tt := range tests {
		_, err := manifestChange(a.UpdateVersion(context.Background(), nil, project, tt.dep, tt.version))
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("UpdateVersion(%d, %s) = %v, want error containing %q", tt.dep, tt.version, err, tt.want)
		}
	}
}

func TestUpdateVersionWorkspaceInheritance(t *testing.T) {
	// In range with Cargo.lock these move the lockfile (TestUpdateVersionMovesTheLockfileInRange);
	// this checks where the manifest edit lands.
	root := workspaceTree(t)
	a := newTestAdapter(t, Options{})
	projects, _ := a.Load(root, []string{filepath.Join(root, "Cargo.toml"), filepath.Join(root, "crates/app/Cargo.toml")})
	var app, virtual ecosystem.Project
	for _, p := range projects {
		switch p.Manifest {
		case filepath.Join(root, "crates/app/Cargo.toml"):
			app = p
		case filepath.Join(root, "Cargo.toml"):
			virtual = p
		}
	}
	rootManifest := filepath.Join(root, "Cargo.toml")
	tests := []struct {
		project           ecosystem.Project
		kind, name, spec  string
		version, from, to string
	}{
		{app, "dependencies", "serde", "workspace", "1.0.200", `serde = { version = "1.0.190", features = ["derive"] }`, `serde = { version = "1.0.200", features = ["derive"] }`},
		{app, "dev-dependencies", "serde", "workspace", "1.0.201", `serde = { version = "1.0.190", features = ["derive"] }`, `serde = { version = "1.0.201", features = ["derive"] }`},
		{app, "dependencies", "tokio", "workspace", "1.40.0", `tokio = "1.32"`, `tokio = "1.40.0"`},
		{app, "dependencies", "rand", "workspace", "0.7.3", `rand07 = { package = "rand", version = "0.7" }`, `rand07 = { package = "rand", version = "0.7.3" }`},
		// The virtual root's own rows edit the same entries.
		{virtual, "workspace", "tokio", "1.32", "1.41.0", `tokio = "1.32"`, `tokio = "1.41.0"`},
	}
	for _, tt := range tests {
		change, err := a.editVersion(tt.project, depIndex(t, tt.project, tt.kind, tt.name, tt.spec), tt.version)
		if err != nil {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		if change.Path != rootManifest {
			t.Errorf("%s: edits %s, want the workspace root", tt.name, change.Path)
		}
		if want := strings.Replace(workspaceRoot, tt.from, tt.to, 1); string(change.After) != want {
			t.Errorf("%s:\n got %q\nwant %q", tt.name, change.After, want)
		}
	}
	// The member's own declarations edit the member.
	change, err := a.editVersion(app, depIndex(t, app, "dependencies", "anyhow", "1.0"), "1.0.80")
	if err != nil {
		t.Fatal(err)
	}
	if change.Path != filepath.Join(root, "crates/app/Cargo.toml") ||
		string(change.After) != strings.Replace(appManifest, `anyhow = "1.0" # comment`, `anyhow = "1.0.80" # comment`, 1) {
		t.Errorf("anyhow edit = %s %q", change.Path, change.After)
	}
	if _, err := a.editVersion(app, depIndex(t, app, "dependencies", "missing", "workspace"), "1.0.0"); err == nil || !strings.Contains(err.Error(), "workspace does not declare") {
		t.Errorf("missing inherited dep: %v", err)
	}
}

func TestUpdateVersionStaleFile(t *testing.T) {
	root, project, a := editTree(t, editManifest)
	path := filepath.Join(root, "Cargo.toml")
	caret := depIndex(t, project, "dependencies", "caret", "^0.4")
	// The declared version changed after Load.
	if err := os.WriteFile(path, []byte(strings.Replace(editManifest, `caret = "^0.4"`, `caret = "^0.9"`, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := manifestChange(a.UpdateVersion(context.Background(), nil, project, caret, "1.0.0")); err == nil || !strings.Contains(err.Error(), "changed since it was read") {
		t.Errorf("changed version: %v", err)
	}
	// A declaration was inserted above it, shifting the indexes.
	if err := os.WriteFile(path, []byte(strings.Replace(editManifest, "[dependencies]\n", "[dependencies]\nnewcomer = \"1\"\n", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := manifestChange(a.UpdateVersion(context.Background(), nil, project, caret, "1.0.0")); err == nil || !strings.Contains(err.Error(), "changed since it was read") {
		t.Errorf("shifted declarations: %v", err)
	}
}
