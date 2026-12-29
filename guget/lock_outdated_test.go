package main

import (
	"path/filepath"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
)

// A project whose lockfile no longer fits it says so on its second line.
func TestProjectDescriptionSaysTheLockfileIsBehind(t *testing.T) {
	p := &ecoProject{adapter: npm.New(npm.Options{}), project: ecosystem.Project{Ecosystem: ecosystem.NPM, Tool: "bun", Dependencies: []ecosystem.Dependency{{Name: "zod"}}}}
	if got := ecoProjectDescription(p, 40); got != "bun · 1 package" {
		t.Errorf("current: %q", got)
	}
	p.project.LockOutdated = "bun.lock is out of date: it lacks zod"
	for width, want := range map[int]string{40: "bun · 1 package · lockfile behind", 20: "lockfile behind"} {
		if got := ecoProjectDescription(p, width); got != want {
			t.Errorf("width %d: %q, want %q", width, got, want)
		}
	}
}

// What a graph's title and warnings say of where it came from.
func TestGraphNotes(t *testing.T) {
	project := func(name, outdated string) *ecoProject {
		return &ecoProject{adapter: npm.New(npm.Options{}), project: ecosystem.Project{Ecosystem: ecosystem.NPM, Name: name, Manifest: "/w/" + name + "/package.json", LockOutdated: outdated}}
	}
	behind := "bun.lock is out of date: it lacks zod"
	projects := []*ecoProject{project("a", behind), project("b", ""), project("c", behind), project("d", "")}
	graphs := []ecosystem.Graph{{Approximate: true}, {Approximate: true, From: "package.json"}, {Approximate: true}, {}}
	notes := estimateNotes(projects, graphs)
	want := []string{
		"b: guget estimated this graph from package.json; the package manager can resolve differently",
		"a, c: " + behind + "; guget resolved the difference itself, and the package manager can resolve it differently",
	}
	if len(notes) != 2 || notes[0] != want[0] || notes[1] != want[1] {
		t.Errorf("notes %q", notes)
	}
	for _, tc := range []struct {
		graph            ecosystem.Graph
		quality, warning string
	}{
		{ecosystem.Graph{}, "", ""},
		{ecosystem.Graph{Approximate: true}, " · approximate", ""},
		{ecosystem.Graph{Approximate: true, Incomplete: "zod: no answer"}, " · approximate · incomplete", "a: the graph is incomplete: zod: no answer"},
		{ecosystem.Graph{Outdated: behind + "; guget cannot resolve it: no answer"}, " · out of date", "a: " + behind + "; guget cannot resolve it: no answer. Restore it with: guget restore --project " + filepath.FromSlash("/w/a") + " --file package.json"},
	} {
		if got := graphQuality(tc.graph); got != tc.quality {
			t.Errorf("quality %q, want %q", got, tc.quality)
		}
		if got := graphWarning(projects[0], tc.graph); got != tc.warning {
			t.Errorf("warning %q, want %q", got, tc.warning)
		}
	}
	lacks := ecosystem.Graph{Approximate: true, Incomplete: "zod: no answer"}
	if got := graphWarnings(projects, []ecosystem.Graph{lacks, {}, {Outdated: "old"}, lacks}); len(got) != 2 ||
		got[0] != "a, d: the graph is incomplete: zod: no answer" || got[1] != "c: old. Restore it with: guget restore --project "+filepath.FromSlash("/w/c")+" --file package.json" {
		t.Errorf("warnings %q", got)
	}
}
