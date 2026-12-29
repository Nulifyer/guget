package npm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// Graph nodes carry the registry Load would give a declaration of the same
// package, so Assess keeps a private scope's names away from the public
// registry; workspace packages get none.
func TestGraphNodesCarryTheirRegistry(t *testing.T) {
	for _, tool := range []string{"npm", "pnpm", "yarn", "bun", "berry"} {
		t.Run(tool, func(t *testing.T) {
			root, err := filepath.Abs(filepath.Join("testdata", "graph", tool))
			if err != nil {
				t.Fatal(err)
			}
			home := t.TempDir()
			writeFiles(t, home, map[string]string{
				".npmrc":      "@corp:registry=https://npm.corp.example/\n",
				".yarnrc.yml": "npmScopes:\n  corp:\n    npmRegistryServer: \"https://npm.corp.example/\"\n",
			})
			a := New(Options{Home: home, Env: func(string) string { return "" }})
			files := []string{filepath.Join(root, "package.json")}
			if _, err := os.Stat(filepath.Join(root, "pnpm-workspace.yaml")); err == nil {
				files = append(files, filepath.Join(root, "pnpm-workspace.yaml"))
			}
			projects, _ := a.Load(root, files)
			var app ecosystem.Project
			for _, p := range projects {
				if p.Name == "app" {
					app = p
				}
			}
			g, err := a.Graph(context.Background(), app)
			if err != nil {
				t.Fatal(err)
			}
			sources := map[string]string{}
			for _, n := range g.Nodes {
				sources[n.Name] = n.Source
			}
			if !strings.Contains(sources["@corp/thing"], "npm.corp.example") {
				t.Errorf("@corp/thing source = %q", sources["@corp/thing"])
			}
			if s := sources["zeta"]; s == "" || strings.Contains(s, "corp") {
				t.Errorf("zeta source = %q", s)
			}
			if s := sources["lib"]; s != "" {
				t.Errorf("workspace package lib has source %q", s)
			}
			tp, _ := ecosystem.TransitiveProject(app, g)
			for _, d := range tp.Dependencies {
				if d.Role != ecosystem.RoleTransitive || d.Source != sources[d.Name] || d.Edit.Supported {
					t.Errorf("transitive dependency %+v", d)
				}
			}
		})
	}
}

func TestLockMoveByTool(t *testing.T) {
	a := New(Options{Home: t.TempDir(), Env: func(string) string { return "" }})
	root := t.TempDir()
	lock := filepath.Join(root, "package-lock.json")
	cmds, err := a.LockMove(ecosystem.Project{Name: "web", Manifest: filepath.Join(root, "package.json"), Lockfile: lock, Tool: "npm"}, "qs", "6.13.0")
	if err != nil || len(cmds) != 1 || cmds[0].Dir != root || strings.Join(cmds[0].Argv, " ") != "npm update qs --package-lock-only --ignore-scripts --no-save --no-audit --no-fund" {
		t.Errorf("npm: %+v, %v", cmds, err)
	}
	for _, tool := range []string{"pnpm", "bun"} {
		_, err := a.LockMove(ecosystem.Project{Name: "web", Manifest: filepath.Join(root, "package.json"), Lockfile: lock, Tool: tool}, "qs", "6.13.0")
		if !errors.Is(err, ecosystem.ErrUnsupportedFix) {
			t.Errorf("%s: %v", tool, err)
		}
	}
	if _, err := a.LockMove(ecosystem.Project{Name: "web", Manifest: filepath.Join(root, "package.json"), Tool: "npm"}, "qs", "6.13.0"); err == nil {
		t.Error("moved a package without a lockfile")
	}
	if _, err := a.LockMove(ecosystem.Project{Name: "web", Manifest: filepath.Join(root, "package.json"), Lockfile: lock, Tool: "npm"}, "--global", "6.13.0"); err == nil {
		t.Error("took a flag as a package name")
	}
}

func TestOverrideByTool(t *testing.T) {
	a := New(Options{Home: t.TempDir(), Env: func(string) string { return "" }})
	for _, tc := range []struct {
		name, tool, lockfile string
		files                map[string]string
		file, want           string
	}{{
		name: "npm adds overrides", tool: "npm", lockfile: "package-lock.json",
		files: map[string]string{"package.json": "{\n  \"name\": \"web\"\n}\n"},
		file:  "package.json", want: "{\n  \"name\": \"web\",\n  \"overrides\": {\n    \"qs\": \"6.7.3\"\n  }\n}\n",
	}, {
		name: "npm rewrites an override", tool: "npm", lockfile: "package-lock.json",
		files: map[string]string{"package.json": "{\n  \"overrides\": {\n    \"qs\": \"6.7.0\",\n    \"x\": \"1.0.0\"\n  }\n}\n"},
		file:  "package.json", want: "{\n  \"overrides\": {\n    \"qs\": \"6.7.3\",\n    \"x\": \"1.0.0\"\n  }\n}\n",
	}, {
		name: "yarn writes resolutions", tool: "yarn", lockfile: "yarn.lock",
		files: map[string]string{"package.json": "{\n  \"name\": \"web\"\n}\n"},
		file:  "package.json", want: "{\n  \"name\": \"web\",\n  \"resolutions\": {\n    \"qs\": \"6.7.3\"\n  }\n}\n",
	}, {
		name: "pnpm 10 writes pnpm.overrides", tool: "pnpm", lockfile: "pnpm-lock.yaml",
		files: map[string]string{"package.json": "{\n  \"name\": \"web\",\n  \"packageManager\": \"pnpm@10.0.0\"\n}\n"},
		file:  "package.json", want: "{\n  \"name\": \"web\",\n  \"packageManager\": \"pnpm@10.0.0\",\n  \"pnpm\": {\n    \"overrides\": {\n      \"qs\": \"6.7.3\"\n    }\n  }\n}\n",
	}, {
		name: "pnpm prefers the workspace file", tool: "pnpm", lockfile: "pnpm-lock.yaml",
		files: map[string]string{"package.json": "{}\n", "pnpm-workspace.yaml": "packages:\n  - app\n"},
		file:  "pnpm-workspace.yaml", want: "packages:\n  - app\noverrides:\n  qs: 6.7.3\n",
	}} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeFiles(t, root, tc.files)
			p := ecosystem.Project{Name: "web", Manifest: filepath.Join(root, "package.json"), Lockfile: filepath.Join(root, tc.lockfile), Tool: tc.tool}
			changes, err := a.Override(context.Background(), nil, p, "qs", "6.7.3")
			if err != nil {
				t.Fatal(err)
			}
			if len(changes) != 1 || changes[0].Path != filepath.Join(root, tc.file) {
				t.Fatalf("changes = %+v", changes)
			}
			if got := string(changes[0].After); got != tc.want {
				t.Errorf("%s =\n%s\nwant\n%s", tc.file, got, tc.want)
			}
		})
	}
}

func TestOverrideRefusals(t *testing.T) {
	a := New(Options{Home: t.TempDir(), Env: func(string) string { return "" }})
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"package.json": "{\n  \"overrides\": {\n    \"qs\": {\".\": \"6.7.0\", \"side\": \"1.0.0\"}\n  }\n}\n"})
	p := ecosystem.Project{Name: "web", Manifest: filepath.Join(root, "package.json"), Lockfile: filepath.Join(root, "package-lock.json"), Tool: "npm"}
	if _, err := a.Override(context.Background(), nil, p, "qs", "6.7.3"); err == nil {
		t.Error("rewrote an override with nested rules")
	}
	if _, err := a.Override(context.Background(), nil, p, "qs", "^6.7.3"); err == nil {
		t.Error("took a range as the override version")
	}
	// pnpm 11 reads overrides from pnpm-workspace.yaml alone, and guget
	// creates no file.
	writeFiles(t, root, map[string]string{"package.json": "{\"packageManager\": \"pnpm@11.0.0\"}\n"})
	p.Tool = "pnpm"
	p.Lockfile = filepath.Join(root, "pnpm-lock.yaml")
	if _, err := a.Override(context.Background(), nil, p, "qs", "6.7.3"); !errors.Is(err, ecosystem.ErrUnsupportedFix) || !strings.Contains(err.Error(), "no pnpm-workspace.yaml beside pnpm-lock.yaml") {
		t.Errorf("pnpm 11 without pnpm-workspace.yaml: %v", err)
	}
}
