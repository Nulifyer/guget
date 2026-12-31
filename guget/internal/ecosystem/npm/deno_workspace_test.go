package npm

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// Members that only deno.json names share the root's deno.lock, from the
// root and from a member's own folder.
func TestLoadDenoWorkspace(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"deno.lock": `{"version":"5","specifiers":{"npm:a@1":"1.0.0"},"npm":{"a@1.0.0":{"integrity":"x"}},"workspace":{"members":{"x":{"packageJson":{"dependencies":["npm:a@1"]}}}}}`,
		"deno.jsonc": `{
			// members
			"workspace": ["x", "y", "z"],
		}`,
		"x/package.json":     `{"name":"x","version":"1.0.0","dependencies":{"a":"^1.0.0","y":"workspace:*"}}`,
		"y/package.json":     `{"name":"y","version":"1.0.0"}`,
		"z/deno.json":        `{}`,
		"other/package.json": `{"name":"other","dependencies":{"a":"^1.0.0"}}`,
	})
	at := func(rel string) string { return filepath.Join(root, filepath.FromSlash(rel)) }
	files := []string{at("x/package.json"), at("other/package.json")}
	for _, tc := range []struct {
		from, files []string
		want        []string
	}{
		{from: []string{root}, files: files, want: []string{at("other/package.json"), at("x/package.json"), at("y/package.json")}},
		{from: []string{at("x")}, files: files[:1], want: []string{at("x/package.json")}},
	} {
		projects, warnings := New(Options{Home: t.TempDir(), Env: envMap(nil)}).Load(tc.from[0], tc.files)
		if len(warnings) > 0 {
			t.Error(warnings)
		}
		var got []string
		for _, p := range projects {
			got = append(got, p.Manifest)
			if p.Name == "other" {
				if p.Lockfile != "" || p.WorkspaceRoot != "" {
					t.Errorf("other is in the workspace: %q %q", p.Lockfile, p.WorkspaceRoot)
				}
				continue
			}
			if p.Lockfile != at("deno.lock") || p.WorkspaceRoot != at("deno.jsonc") || p.Tool != "deno" {
				t.Errorf("%s: lockfile %q, workspace root %q, tool %q", p.Name, p.Lockfile, p.WorkspaceRoot, p.Tool)
			}
			if p.Name == "x" {
				i := slices.IndexFunc(p.Dependencies, func(d ecosystem.Dependency) bool { return d.Name == "a" })
				if p.Dependencies[i].Resolved != "1.0.0" || p.LockOutdated != "" {
					t.Errorf("a is %q, lockfile %q", p.Dependencies[i].Resolved, p.LockOutdated)
				}
				if !slices.Contains(p.Inputs, at("deno.json")) {
					t.Errorf("inputs %q lack deno.json", p.Inputs)
				}
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("projects %q, want %q", got, tc.want)
		}
	}
}
