//go:build integration

package npm

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestResolvedMatchesNpmLs compares the versions guget reads from
// package-lock.json with what npm itself reports for the same lockfile.
// npm reads only the lockfile, with a fake HOME, so it needs no network.
func TestResolvedMatchesNpmLs(t *testing.T) {
	if _, err := exec.LookPath("npm"); err != nil {
		t.Skip("npm is not installed")
	}
	for _, tc := range []struct {
		scenario   string
		dir        string
		workspaces bool
	}{
		{"aspnet-react", "ClientApp", false},
		{"npm-workspaces", "", true},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			root := copyScenario(t, tc.scenario)
			a := New(Options{Home: t.TempDir(), Env: func(string) string { return "" }})
			projects := loadDir(t, a, root)

			args := []string{"ls", "--json", "--package-lock-only", "--all=false"}
			if tc.workspaces {
				args = append(args, "--workspaces", "--include-workspace-root")
			}
			cmd := exec.Command("npm", args...)
			cmd.Dir = filepath.Join(root, tc.dir)
			home := t.TempDir()
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "npm_config_cache=" + filepath.Join(home, ".npm"),
				"npm_config_offline=true", "npm_config_update_notifier=false"}
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("npm ls: %v\n%s", err, out)
			}
			type node struct {
				Version      string          `json:"version"`
				Dependencies map[string]node `json:"dependencies"`
			}
			var tree node
			if err := json.Unmarshal(out, &tree); err != nil {
				t.Fatal(err)
			}

			compared := 0
			for manifest, project := range projects {
				// npm ls nests each workspace's dependencies under its name.
				deps := tree.Dependencies
				if project.WorkspaceRoot != "" {
					deps = tree.Dependencies[project.Name].Dependencies
				}
				for _, dep := range project.Dependencies {
					want, ok := deps[dep.Name]
					if !ok {
						continue // npm ls omits unmet optional or peer deps
					}
					compared++
					if dep.Resolved != want.Version {
						t.Errorf("%s %s: guget %q, npm %q", manifest, dep.Name, dep.Resolved, want.Version)
					}
				}
			}
			if compared == 0 {
				t.Fatal("nothing compared")
			}
			t.Logf("%d dependencies agree with npm ls", compared)
		})
	}
}
