package main

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ui"
	"github.com/nulifyer/guget/internal/ui/text"
)

// / on All Projects asks for the projects, then the version, then the section.

// pickerSays is the open version picker's text on one line.
func pickerSays(g *goldenApp) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(text.Strip(g.m.ecoPicker.Render()), "│", " ")), " ")
}

// The picker opens on the version add writes to the projects chosen, and says
// what keeps a newer one from any of them.
func TestAddPickerFitsEveryProjectChosen(t *testing.T) {
	files := map[string]string{"one/one.csproj": netProject("Y", "3.0.0"), "two/two.csproj": netProject("Y", "2.1.0")}
	for _, tc := range []struct {
		name, pkg  string
		projects   []string
		starts     string
		says, lack string
	}{
		{"both", "X", []string{"one", "two"}, "1.5.0", "! 2.0.0: it needs Y >=3.0.0, declared as 2.1.0 (two.csproj)", ""},
		{"the one that takes the newest", "X", []string{"one"}, "2.0.0", "", "it needs"},
		{"the other", "X", []string{"two"}, "1.5.0", "! 2.0.0: it needs Y >=3.0.0, declared as 2.1.0 (two.csproj)", ""},
		{"no version fits one of them", "Only", []string{"one", "two"}, "1.0.0", "! two.csproj: no version of Only fits; 1.0.0: it needs Y >=3.0.0, declared as 2.1.0 (two.csproj)", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := linkedCLIRoot(t, files, downgradeFeed)
			args, chosen := []string{"add", tc.pkg, "--project", root, "--dry-run", "--format", "json"}, []string{}
			for _, name := range tc.projects {
				args, chosen = append(args, "--file", filepath.Join(root, name, name+".csproj")), append(chosen, name+".csproj")
			}
			_, stdout, stderr := runHermetic(t, args...)
			changes := decodePlan(t, stdout).Changes
			if len(changes) == 0 || changes[0].Version != tc.starts {
				t.Errorf("add writes %+v, want %s: %s", changes, tc.starts, stderr)
			}
			g := resultToAdd(t, root, "", tc.pkg, "")
			g.chooseProjects(chosen...)
			if !g.m.ecoPicker.active {
				t.Fatalf("no picker: %s", g.m.ctx.StatusLine)
			}
			if starts := g.m.ecoPicker.info.Versions[g.m.ecoPicker.cursor].Version; starts != tc.starts {
				t.Errorf("/ opens on %s, want %s", starts, tc.starts)
			}
			if frame := pickerSays(g); !strings.Contains(frame, tc.says) || tc.lack != "" && strings.Contains(frame, tc.lack) {
				t.Errorf("the picker says %q, want %q", frame, tc.says)
			}
		})
	}
}

// nodeOfOne is a registry whose "x" 3.0.0 the project "one" cannot use. two
// lacks 2.0.0 (onlyInOne).
type nodeOfOne struct {
	onlyInOne
	mu     *sync.Mutex
	marked *[]string
}

func (f nodeOfOne) Package(ctx context.Context, p ecosystem.Project, name string) (ecosystem.PackageInfo, error) {
	info, err := f.onlyInOne.Package(ctx, p, name)
	info.Versions = slices.Clone(info.Versions)
	for i := range info.Versions {
		info.Versions[i].Compat = ecosystem.Compatible
		if p.Name == "one" && info.Versions[i].Version == "3.0.0" {
			info.Versions[i].Compat, info.Versions[i].Reason = ecosystem.Incompatible, "3.0.0 needs Node.js 22, but this project says 18."
		}
	}
	return info, err
}

func (f nodeOfOne) MarkVersions(_ context.Context, p ecosystem.Project, _ ecosystem.Dependency, info ecosystem.PackageInfo) ecosystem.PackageInfo {
	f.mu.Lock()
	*f.marked = append(*f.marked, p.Name)
	f.mu.Unlock()
	info.Versions = slices.Clone(info.Versions)
	for i := range info.Versions {
		if p.Name == "two" && info.Versions[i].Version == "1.0.0" {
			info.Versions[i].Advisories = []ecosystem.Advisory{{ID: "GHSA-1", Severity: "high"}}
		}
	}
	return info
}

// The marks are those of every project chosen: a version one of them cannot
// use or get names it, and one vulnerable for one of them is marked.
func TestAddPickerMarksWhatAnyProjectCannotUse(t *testing.T) {
	bubble(func(t *testing.T) {
		var mu sync.Mutex
		var marked []string
		serveAdds(t, func(f *fakeManager) ecosystem.Adapter { return nodeOfOne{onlyInOne{f}, &mu, &marked} },
			ecosystem.PackageInfo{Name: "x", Versions: []ecosystem.PublishedVersion{{Version: "3.0.0"}, {Version: "2.0.0"}, {Version: "1.5.0"}, {Version: "1.0.0"}}})
		root := t.TempDir()
		for _, dir := range []string{"one", "two"} {
			mustWriteFile(t, filepath.Join(root, dir, "package.json"), packageJSON(dir, `"dependencies":{"other":"1.0.0"}`))
		}
		g := resultToAdd(t, root, "", "x", "")
		g.chooseProjects()
		if !g.m.ecoPicker.active {
			t.Fatalf("no picker: %s %s", g.m.ecoChoice.problem, g.m.ctx.StatusLine)
		}
		if at := g.m.ecoPicker.info.Versions[g.m.ecoPicker.cursor].Version; at != "1.5.0" {
			t.Errorf("the picker opens on %s", at)
		}
		slices.Sort(marked)
		if !slices.Equal(marked, []string{"one", "two"}) {
			t.Errorf("asked for the marks of %q", marked)
		}
		g.press("g")
		for _, want := range []string{"3.0.0 ✗ one: needs Node.js 22", "2.0.0 ✗ two: not published", "1.5.0 ✓", "1.0.0 ▲ ✓"} {
			if frame := pickerSays(g); !strings.Contains(frame, want) {
				t.Errorf("the picker lacks %q: %s", want, frame)
			}
			g.press("down")
		}
	})(t)
}

// addStep names the step / shows, and what is chosen in it.
func addStep(g *goldenApp) string {
	m := g.m
	switch {
	case m.search.active:
		return "search " + m.search.ecoResults[m.search.cursor].Name
	case m.ecoPicker.active:
		return "version " + m.ecoPicker.info.Versions[m.ecoPicker.cursor].Version
	case m.ecoChoice.active && m.ecoChoice.multi:
		var chosen []string
		for _, item := range m.ecoChoice.items {
			if item.selected {
				chosen = append(chosen, item.label)
			}
		}
		return "projects " + strings.Join(chosen, " ")
	case m.ecoChoice.active:
		return "section"
	}
	return "closed"
}

// addStepsRoot is a workspace of the npm projects one and two, whose registry
// has x.
func addStepsRoot(t *testing.T, wrap func(*fakeManager) ecosystem.Adapter) string {
	t.Helper()
	serveAdds(t, wrap, ecosystem.PackageInfo{Name: "x", Versions: []ecosystem.PublishedVersion{{Version: "2.0.0"}, {Version: "1.0.0"}}})
	root := t.TempDir()
	for _, dir := range []string{"one", "two"} {
		mustWriteFile(t, filepath.Join(root, dir, "package.json"), "{\n  \"name\": \""+dir+"\",\n  \"dependencies\": {\n    \"other\": \"1.0.0\"\n  }\n}\n")
	}
	return root
}

// esc goes back one step at a time, each as it was left, and closes the search
// last. It never quits. q ends the add from any step.
func TestEscGoesBackOneStepOfAnAdd(t *testing.T) {
	bubble(func(t *testing.T) {
		root := addStepsRoot(t, nil)
		is := func(g *goldenApp, want string) {
			t.Helper()
			if got := addStep(g); got != want {
				t.Fatalf("/ shows %q, want %q: %s", got, want, g.m.ctx.StatusLine)
			}
		}
		press := func(g *goldenApp, key, want string) {
			t.Helper()
			g.press(key)
			g.settle()
			is(g, want)
		}
		g := resultToAdd(t, root, "", "x", "")
		is(g, "projects ")
		press(g, "down", "projects ")
		press(g, "space", "projects two")
		press(g, "enter", "version 2.0.0")
		press(g, "down", "version 1.0.0")
		press(g, "enter", "section")
		press(g, "esc", "version 1.0.0")
		press(g, "esc", "projects two")
		press(g, "esc", "search x")
		press(g, "enter", "projects ")
		press(g, "esc", "search x")
		press(g, "esc", "closed")
		if g.m.confirmQuit.active || manifestsWith(t, root, `"x"`, "one", "two") != "" {
			t.Error("esc asked to quit, or wrote")
		}

		// A selected project has no project step.
		g = resultToAdd(t, root, "two/package.json", "x", "")
		is(g, "version 2.0.0")
		press(g, "enter", "section")
		press(g, "esc", "version 2.0.0")
		press(g, "esc", "search x")

		for _, keys := range [][]string{{"q"}, {"enter", "q"}, {"enter", "enter", "q"}} {
			g = resultToAdd(t, root, "", "x", "")
			for _, key := range keys {
				g.press(key)
				g.settle()
			}
			is(g, "closed")
		}

		// What was gone back over is not written.
		g = resultToAdd(t, root, "", "x", "")
		g.chooseProjects("two")
		press(g, "esc", "projects two")
		g.chooseProjects("one")
		press(g, "enter", "section")
		press(g, "enter", "closed")
		if got := manifestsWith(t, root, `"x"`, "one", "two"); got != "one" {
			t.Errorf("added to %q, want one: %s", got, g.m.ctx.StatusLine)
		}
	})(t)
}

// failsFor is a registry that cannot answer for the project named.
type failsFor struct {
	*fakeManager
	project string
}

func (f failsFor) Package(ctx context.Context, p ecosystem.Project, name string) (ecosystem.PackageInfo, error) {
	if p.Name == f.project {
		return ecosystem.PackageInfo{}, errors.New("registry.example: 503 Service Unavailable")
	}
	return f.fakeManager.Package(ctx, p, name)
}

// A lookup that fails says so under the projects, which stay open for another
// choice. esc while it runs goes back to them.
func TestAddProjectsStayOpenWhenTheLookupFails(t *testing.T) {
	bubble(func(t *testing.T) {
		root := addStepsRoot(t, func(f *fakeManager) ecosystem.Adapter { return failsFor{f, "two"} })
		g := resultToAdd(t, root, "", "x", "")
		g.chooseProjects()
		if frame := text.Strip(g.m.ecoChoice.Render()); addStep(g) != "projects one two" || !strings.Contains(frame, "503 Service Unavailable") {
			t.Fatalf("after a failed lookup, %s:\n%s", addStep(g), frame)
		}
		g.chooseProjects("one")
		if addStep(g) != "version 2.0.0" {
			t.Fatalf("after another choice: %s", addStep(g))
		}

		g = resultToAdd(t, root, "", "x", "")
		g.m.ecoChoice.items[0].selected = true
		fetch := press(g.m, ui.KeyEnter)
		if frame := text.Strip(g.m.ecoChoice.Render()); fetch == nil || !strings.Contains(frame, "Fetching package info...") {
			t.Fatalf("while it looks up:\n%s", frame)
		}
		g.press("esc")
		g.m.HandleEvent(fetch())
		if addStep(g) != "projects one" || g.m.ecoChoice.fetching {
			t.Errorf("esc while it looks up shows %s", addStep(g))
		}
	})(t)
}
