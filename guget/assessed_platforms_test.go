package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/model"
)

// parentReleaseAdapter is a Maven adapter whose Assess learns the
// project's Java release, as one read through a parent POM in a
// repository is learned.
type parentReleaseAdapter struct{ ecosystem.Adapter }

func (p parentReleaseAdapter) Assess(_ context.Context, projects []ecosystem.Project, emit func(project, dep int, a ecosystem.Assessment)) {
	for i, project := range projects {
		for j := range project.Dependencies {
			emit(i, j, ecosystem.Assessment{Platforms: []string{"17"}, Advisories: []ecosystem.Advisory{}, Versions: []ecosystem.PublishedVersion{
				{Version: "3.0.0", Compat: ecosystem.Incompatible, Reason: "3.0.0 needs Java 21, but this project builds for Java 17."},
				{Version: "2.0.0", Compat: ecosystem.Compatible},
				{Version: "1.0.0"},
			}})
		}
	}
}

// A Java release learned while assessing is the project's platform in
// list's JSON once assessed, and null before.
func TestListShowsTheJavaReleaseAssessLearned(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GRADLE_USER_HOME", t.TempDir())
	t.Setenv("MAVEN_HOME", "")
	t.Setenv("M2_HOME", "")
	resetEcosystemsAfter(t)
	useFakeManagers(t, func(a ecosystem.Adapter) ecosystem.Adapter {
		if a.ID() != ecosystem.Maven {
			return a
		}
		return parentReleaseAdapter{a}
	})
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "app", "pom.xml"), `<project>
  <parent><groupId>org.springframework.boot</groupId><artifactId>spring-boot-starter-parent</artifactId><version>3.3.0</version><relativePath/></parent>
  <artifactId>app</artifactId>
  <dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>1.0.0</version></dependency></dependencies>
</project>`)
	for _, tc := range []struct {
		args             []string
		platform, target string
	}{
		{[]string{"list"}, "", ""},
		{[]string{"list", "--metadata"}, "java 17", "2.0.0"},
	} {
		code, stdout, stderr := runHermetic(t, append(tc.args, "--project", root, "--format", "json")...)
		if code != ExitSuccess && code != ExitPartial {
			t.Fatalf("%v: code %d: %s", tc.args, code, stderr)
		}
		var doc listDocument
		if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, row := range doc.Packages {
			if row.Package != "com.example:lib" {
				continue
			}
			found = true
			if deref(row.Platform) != tc.platform || deref(row.UpdateTarget) != tc.target {
				t.Errorf("%v: platform %q, update target %q", tc.args, deref(row.Platform), deref(row.UpdateTarget))
			}
		}
		if !found {
			t.Errorf("%v: no row:\n%s", tc.args, stdout)
		}
	}
}

// The TUI's rows read a release learned while assessing; a release the
// project's files set is kept.
func TestModelProjectTakesAssessedPlatforms(t *testing.T) {
	learned := []ecosystem.Assessment{{}, {Platforms: []string{"17"}}}
	p := &ecoProject{project: ecosystem.Project{Ecosystem: ecosystem.Maven}, assessments: learned}
	if got := model.PlatformLabel(p.modelProject().Project); got != "java 17" {
		t.Errorf("label %q", got)
	}
	if len(p.project.Platforms) != 0 {
		t.Errorf("project changed: %q", p.project.Platforms)
	}
	p.project.Platforms = []string{"11"}
	if got := model.PlatformLabel(p.modelProject().Project); got != "java 11" {
		t.Errorf("own release: label %q", got)
	}
	p = &ecoProject{project: ecosystem.Project{Ecosystem: ecosystem.Maven}}
	if got := model.PlatformLabel(p.modelProject().Project); got != "" {
		t.Errorf("not assessed: label %q", got)
	}
}
