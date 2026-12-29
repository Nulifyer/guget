package main

import (
	"path/filepath"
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
