package main

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// A warning recommends guget restore only for a project that command
// restores, and says what is true of the versions either way.
func TestRestoreHintNamesOnlyACommandThatWorks(t *testing.T) {
	for _, tc := range []struct {
		file, text string
		restores   bool
	}{
		{"package.json", `{"name": "web", "dependencies": {"zod": "^3.0.0"}}`, true},
		{"Cargo.toml", "[package]\nname = \"app\"\nversion = \"0.1.0\"\n\n[dependencies]\nserde = \"1\"\n", true},
		{"go.mod", "module example.com/m\n\ngo 1.22\n\nrequire github.com/pkg/errors v0.9.0\n", true},
		{"pom.xml", "<project><modelVersion>4.0.0</modelVersion><groupId>g</groupId><artifactId>app</artifactId><version>1</version><dependencies><dependency><groupId>com.google.code.gson</groupId><artifactId>gson</artifactId><version>[2.8,2.9)</version></dependency></dependencies></project>", false},
		{"requirements.txt", "requests>=2.25,<3\n", false},
		{"pyproject.toml", "[project]\nname = \"p\"\nversion = \"1\"\ndependencies = [\"requests>=2.25,<3\"]\n", false},
	} {
		t.Run(tc.file, func(t *testing.T) {
			isolateEcosystemHome(t)
			root := t.TempDir()
			mustWriteFile(t, filepath.Join(root, tc.file), tc.text)
			code, _, stderr := runHermetic(t, "restore", "--project", root, "--file", tc.file)
			if (code == ExitSuccess) != tc.restores || !tc.restores && code != ExitRefused {
				t.Fatalf("restore: code=%d stderr=%s", code, stderr)
			}

			snapshot, err := scanWorkspaceWith(root, workspaceScanOptions{AllowEcosystemOnly: true})
			if err != nil {
				t.Fatal(err)
			}
			projects, _ := loadCLIEcoProjects(snapshot, cliEcosystemScope{}, UpdateTargetCompatibleStable)
			if len(projects) != 1 || len(projects[0].project.Dependencies) != 1 {
				t.Fatalf("projects = %+v", projects)
			}
			p := projects[0]
			name := p.project.Dependencies[0].Name
			notes := unlockedNotes(root, projects, []cliPackageRow{{Ecosystem: string(p.project.Ecosystem), ProjectPath: p.project.Manifest, Package: name, AdvisoryVersion: "2.8.9"}})
			outdated := graphWarning(p, ecosystem.Graph{Outdated: "the lockfile lacks " + name})
			if len(notes) != 1 || !strings.Contains(notes[0], "no lockfile has "+name+"; vulnerabilities are those of the newest version the project allows") || !strings.Contains(outdated, "the lockfile lacks "+name) {
				t.Fatalf("notes = %q, graph warning = %q", notes, outdated)
			}
			for _, note := range append(notes, outdated) {
				if strings.Contains(note, "guget restore") != tc.restores {
					t.Errorf("restore exits %d, and the warning says %q", code, note)
				}
			}
		})
	}
}

// The members of a workspace share its lockfile, and get one hint that
// restores it: for the project beside the lockfile, or one member.
func TestRestoreHintNamesASharedLockfileOnce(t *testing.T) {
	npmFiles := func(extra map[string]string) map[string]string {
		files := map[string]string{
			"package.json":   `{"name": "root", "private": true, "workspaces": ["a", "b"]}`,
			"a/package.json": `{"name": "a", "version": "1.0.0", "dependencies": {"zod": "^3.0.0"}}`,
			"b/package.json": `{"name": "b", "version": "1.0.0", "dependencies": {"zod": "^3.0.0"}}`,
		}
		maps.Copy(files, extra)
		return files
	}
	cargoFiles := func(root string) map[string]string {
		member := func(name string) string {
			return "[package]\nname = \"" + name + "\"\nversion = \"0.1.0\"\n\n[dependencies]\nserde = \"1\"\n"
		}
		return map[string]string{"Cargo.toml": root + "[workspace]\nmembers = [\"a\", \"b\"]\n", "a/Cargo.toml": member("a"), "b/Cargo.toml": member("b"), "Cargo.lock": "version = 4\n"}
	}
	for _, tc := range []struct {
		name, tool, file string
		files            map[string]string
	}{
		{"npm", "npm", "package.json", npmFiles(map[string]string{"package-lock.json": `{"name": "root", "lockfileVersion": 3, "packages": {}}`})},
		{"pnpm", "pnpm", "package.json", npmFiles(map[string]string{"pnpm-workspace.yaml": "packages:\n  - a\n  - b\n", "pnpm-lock.yaml": "lockfileVersion: '9.0'\n"})},
		{"yarn", "yarn", "package.json", npmFiles(map[string]string{"yarn.lock": "# yarn lockfile v1\n"})},
		{"bun", "bun", "package.json", npmFiles(map[string]string{"bun.lock": `{"lockfileVersion": 1, "workspaces": {}, "packages": {}}`})},
		{"cargo", "cargo", "Cargo.toml", cargoFiles("[package]\nname = \"root\"\nversion = \"0.1.0\"\n\n")},
		{"cargo without a root package", "cargo", "Cargo.toml", cargoFiles("")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateEcosystemHome(t)
			root := t.TempDir()
			for name, content := range tc.files {
				mustWriteFile(t, filepath.Join(root, name), content)
			}
			snapshot, err := scanWorkspaceWith(root, workspaceScanOptions{AllowEcosystemOnly: true})
			if err != nil {
				t.Fatal(err)
			}
			projects, _ := loadCLIEcoProjects(snapshot, cliEcosystemScope{}, UpdateTargetCompatibleStable)
			members := slices.DeleteFunc(slices.Clone(projects), func(p *ecoProject) bool { return filepath.Dir(p.project.Manifest) == root })
			if len(members) != 2 || members[0].project.Lockfile == "" || members[0].project.Lockfile != members[1].project.Lockfile {
				t.Fatalf("members = %+v", members)
			}
			rows := lockfilesBehind(root, members, projects, nil, true)
			warnings := lockfileWarnings(root, rows, nil, true)
			if len(rows) != 2 || len(warnings) != 1 || strings.Count(warnings[0], "--file") != 1 {
				t.Fatalf("rows %+v, warnings %q", rows, warnings)
			}
			command, _, _ := strings.Cut(warnings[0][strings.Index(warnings[0], "guget restore"):], " later")
			if !strings.HasSuffix(command, " "+tc.file) {
				t.Errorf("not the lockfile's own project: %q", command)
			}
			installFakeTool(t, tc.tool, "record")
			t.Setenv("GUGET_FAKE_TOOL_LOG", filepath.Join(t.TempDir(), "calls"))
			if code, _, stderr := runHermetic(t, append(strings.Fields(command)[1:], "--project", root)...); code != ExitSuccess {
				t.Errorf("%s: code %d: %s", command, code, stderr)
			}
		})
	}
}
