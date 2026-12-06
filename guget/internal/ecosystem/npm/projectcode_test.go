package npm

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// A lockfile-only update loads pnpm's .pnpmfile.cjs and the Yarn release
// a yarnPath or yarn-path names; Load lists them on the project, and
// nothing for npm.
func TestLoadListsTheProjectCodeALockfileUpdateRuns(t *testing.T) {
	write := func(t *testing.T, dir string, files map[string]string) {
		for name, content := range files {
			path := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	cases := []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"pnpm", map[string]string{"pnpm-lock.yaml": "lockfileVersion: '9.0'\n", ".pnpmfile.cjs": "module.exports = {}\n"}, []string{".pnpmfile.cjs"}},
		{"yarn berry", map[string]string{"yarn.lock": "__metadata:\n  version: 8\n", ".yarnrc.yml": "nodeLinker: node-modules\nyarnPath: .yarn/releases/yarn-4.5.0.cjs # pinned\n"}, []string{".yarn/releases/yarn-4.5.0.cjs"}},
		{"yarn classic", map[string]string{"yarn.lock": "# yarn lockfile v1\n", ".yarnrc": "yarn-path \"./bin/yarn.js\"\n"}, []string{"bin/yarn.js"}},
		{"npm", map[string]string{"package-lock.json": "{\"lockfileVersion\":3,\"packages\":{}}", ".pnpmfile.cjs": "module.exports = {}\n"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, tc.files)
			write(t, dir, map[string]string{"package.json": `{"name":"app","dependencies":{"lodash":"^4.17.0"}}`})
			projects, _ := New(Options{Home: t.TempDir(), Env: func(string) string { return "" }}).Load(dir, []string{filepath.Join(dir, "package.json")})
			if len(projects) != 1 {
				t.Fatalf("projects = %d", len(projects))
			}
			var got []string
			for _, path := range projects[0].Loads {
				rel, _ := filepath.Rel(dir, path)
				got = append(got, filepath.ToSlash(rel))
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("Loads = %q, want %q (tool %s)", got, tc.want, projects[0].Tool)
			}
		})
	}
}
