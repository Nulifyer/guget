package main

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	ui "github.com/nulifyer/guget/internal/ui"
)

// Logs the longest time one event keeps the event loop from the next, for
// Ctrl+U and u in a workspace of 200 and of 300 projects that reference each
// other, of 41 packages that need each other (go test -v -run TestKeySettleTimes): from the press to the
// question or the save, and for Ctrl+U from its answer to the save. Under the
// race detector it is timedProjects.
func TestKeySettleTimes(t *testing.T) {
	if testing.Short() {
		t.Skip("loads 300 projects")
	}
	packages := actionTestPackages()[:1]
	for i := range 40 {
		// Each but the last of its five needs the next as new as itself.
		var older, newer []string
		if i%5 < 4 {
			next := fmt.Sprintf("P%d", i+1)
			older, newer = []string{next, "1.0.0"}, []string{next, "2.0.0"}
		}
		packages = append(packages, goldenFeedPackage{id: fmt.Sprintf("P%d", i), versions: []goldenFeedVersion{
			feedVersion("1.0.0", []string{"net8.0"}, older...), feedVersion("2.0.0", []string{"net8.0"}, newer...),
		}})
	}
	counts := []int{200, 300}
	if underRace {
		counts = []int{timedProjects()}
	}
	for _, count := range counts {
		files := map[string]string{}
		for i := range count {
			body := `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0"/>`
			for p := range 40 {
				body += fmt.Sprintf(`<PackageReference Include="P%d" Version="1.0.0"/>`, p)
			}
			if i > 0 {
				body += fmt.Sprintf(`<ProjectReference Include="../p%d/p%d.csproj"/>`, (i-1)/3, (i-1)/3)
			}
			files[fmt.Sprintf("p%d/p%d.csproj", i, i)] = body + `</ItemGroup></Project>`
		}
		isolateNuGetUser(t)
		root := t.TempDir()
		files["NuGet.Config"] = `<configuration><packageSources><clear/><add key="local" value="` + newGoldenFeed(t, packages, false).indexURL() + `"/></packageSources></configuration>`
		for name, content := range files {
			mustWriteFile(t, filepath.Join(root, name), content)
		}
		m := newGoldenAppWith(t, root, 140, 40, answered, BuiltFlags{NoUpdateCheck: true}).m
		events := make(chan ui.Event, 4096)
		m.SetSender(func(e ui.Event) { events <- e })
		var run func(ui.Effect)
		run = func(effect ui.Effect) {
			if effect == nil {
				return
			}
			go func() {
				switch e := effect().(type) {
				case nil:
				case ui.Effects:
					for _, effect := range e {
						run(effect)
					}
				default:
					events <- e
				}
			}()
		}
		blocked := func(key ui.KeyEvent, done func() bool) string {
			start := time.Now()
			effect := m.HandleEvent(key)
			first := time.Since(start)
			longest, what := first, "the key"
			for !done() { // a write it starts is not run
				run(effect)
				select {
				case e := <-events:
					at := time.Now()
					effect = m.HandleEvent(e)
					if took := time.Since(at); took > longest {
						longest, what = took, fmt.Sprintf("%T", e)
					}
				case <-time.After(10 * time.Second):
					t.Fatalf("no answer: %q", m.ctx.StatusLine)
				}
			}
			return fmt.Sprintf("%v (%s; the key %v) of %v", longest.Round(100*time.Microsecond), what, first.Round(100*time.Microsecond), time.Since(start).Round(time.Millisecond))
		}
		for _, view := range []string{"one project", "all projects"} {
			if view == "one project" {
				selectProjectFile(t, m, filepath.Join(root, "p3", "p3.csproj"))
			} else {
				m.selectProjectByKey("")
			}
			m.focus = focusPackages
			m.refreshRowsKeepingSelection()
			m.selectPackageByName("P0")
			m.refreshDetail()
			t.Logf("%d projects, %s: ctrl+u %s", count, view, blocked(ctrl('u'), func() bool { return m.confirmShown.active }))
			t.Logf("%d projects, %s: ctrl+u, y %s", count, view, blocked(ui.KeyPress(ui.Key{Code: 'y', Text: "y"}), func() bool { return m.ctx.Saving }))
			m.ctx.Saving, m.shown = false, nil
			m.ctx.StatusLine = ""
			t.Logf("%d projects, %s: u %s", count, view, blocked(ui.KeyPress(ui.Key{Code: 'u', Text: "u"}), func() bool { return m.ctx.Saving || m.confirmUpdate.active || m.ctx.StatusLine != "" }))
			m.confirmUpdate.active = false
			m.ctx.Saving, m.updating = false, nil
			for len(events) > 0 {
				<-events
			}
		}
	}
}
