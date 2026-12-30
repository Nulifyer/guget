package main

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	ui "github.com/nulifyer/guget/internal/ui"
)

// actionTestPackages are A, B, and C on newActionTestApp's feed: 3.0.0 for
// net9.0, 2.0.0 for net8.0, and 1.0.0 for any framework.
func actionTestPackages() []goldenFeedPackage {
	var packages []goldenFeedPackage
	for _, id := range []string{"A", "B", "C"} {
		packages = append(packages, goldenFeedPackage{id: id, versions: []goldenFeedVersion{
			{version: "1.0.0"},
			{version: "2.0.0", frameworks: []string{"net8.0"}},
			{version: "3.0.0", frameworks: []string{"net9.0"}},
		}})
	}
	return packages
}

// newActionTestApp loads a workspace of one project, App.csproj with
// content (by default net8.0 referencing A and B 1.0.0), whose only source
// is a local feed with actionTestPackages. The app loads it through its own
// reload and assessment, as at start, and has App selected with the
// package list focused. The returned channel receives what the app sends
// from then on.
func newActionTestApp(t *testing.T, content string) (*App, chan ui.Event, string) {
	t.Helper()
	return newActionTestAppFeed(t, content, actionTestPackages())
}

// newActionTestAppFeed is newActionTestApp with packages on the feed.
func newActionTestAppFeed(t *testing.T, content string, packages []goldenFeedPackage) (*App, chan ui.Event, string) {
	t.Helper()
	if content == "" {
		content = `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0"/><PackageReference Include="B" Version="1.0.0"/></ItemGroup></Project>`
	}
	m, messages, root := newActionTestAppFiles(t, map[string]string{"App.csproj": content}, packages)
	return m, messages, filepath.Join(root, "App.csproj")
}

// newActionTestAppFiles is newActionTestApp for a workspace of files, by
// path relative to its root, beside a NuGet.Config naming only the feed of
// packages. The first project is selected.
func newActionTestAppFiles(t *testing.T, files map[string]string, packages []goldenFeedPackage) (*App, chan ui.Event, string) {
	t.Helper()
	isolateNuGetUser(t)
	feed := newGoldenFeed(t, packages, false)
	root := t.TempDir()
	for name, content := range files {
		mustWriteFile(t, filepath.Join(root, filepath.FromSlash(name)), content)
	}
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+feed.indexURL()+`"/></packageSources></configuration>`)
	m := loadTestApp(t, root, BuiltFlags{SortBy: "status:asc", NoUpdateCheck: true})
	m.focus = focusPackages
	m.projects.cursor = 1
	m.rebuildPackageRows()
	m.refreshDetail()
	messages := make(chan ui.Event, 30)
	m.SetSender(func(msg ui.Event) { messages <- msg })
	return m, messages, root
}

// loadTestApp starts an app on root with flags and returns once the
// workspace and every package's assessment have arrived.
func loadTestApp(t *testing.T, root string, flags BuiltFlags) *App {
	t.Helper()
	return newGoldenAppWith(t, root, 140, 40, nil, flags).m
}

func executeActionCmd(t *testing.T, m *App, cmd ui.Effect) {
	t.Helper()
	if cmd == nil {
		return
	}
	msg := cmd()
	if batch, ok := msg.(ui.Effects); ok {
		for _, cmd := range batch {
			executeActionCmd(t, m, cmd)
		}
		return
	}
	next := m.HandleEvent(msg)
	executeActionCmd(t, m, next)
}

func finishActionReload(t *testing.T, m *App, messages <-chan ui.Event) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for m.ctx.Reloading || m.eco.loading || m.ctx.PendingPackages.Len() > 0 {
		select {
		case msg := <-messages:
			cmd := m.HandleEvent(msg)
			executeActionCmd(t, m, cmd)
		case <-deadline.C:
			t.Fatal("reload did not finish")
		}
	}
}

func selectedActionPackage(m *App) string { return m.packageSelection().name }

// isolateNuGetUser keeps user and machine NuGet configuration out of a test.
func isolateNuGetUser(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData"))
	t.Setenv("DOTNET_CLI_HOME", home)
	t.Setenv("NUGET_COMMON_APPLICATION_DATA", t.TempDir())
	t.Setenv("GUGET_CONFIG", filepath.Join(home, "guget.toml"))
}

// reloadActionApp reloads newActionTestApp's workspace from disk, as a
// change the watcher saw would, and returns once its packages are assessed.
func reloadActionApp(t *testing.T, m *App, messages <-chan ui.Event) {
	t.Helper()
	m.requestReload(reloadRequestedMsg{reason: "test reload"})
	finishActionReload(t, m, messages)
}

func selectedRow(m *App) packageRow { return m.packages.rows[m.packages.cursor] }

// planShownUpdate is what Ctrl+U would update of the rows the list shows.
func (m *App) planShownUpdate() shownUpdatePlan {
	return *m.settleShownPlan(m.packages.rows)().plan
}

// afterSettle ends the settle that effect, of a key press or of a version
// picked, runs while the action waits for it, and returns the effect of what
// the action then does.
func afterSettle(m *App, effect ui.Effect) ui.Effect {
	effects := ui.Effects{effect}
	for m.settles.waiting && len(effects) > 0 {
		first := effects[0]
		effects = effects[1:]
		if first == nil {
			continue
		}
		event := first()
		if batch, ok := event.(ui.Effects); ok {
			effects = append(slices.Clone(batch), effects...)
			continue
		}
		effects = append(ui.Effects{m.HandleEvent(event)}, effects...)
	}
	return ui.Batch(effects...)
}

// afterQuestion ends the settle that effect, of an update key pressed while
// another change runs, runs for the question about its pins.
func afterQuestion(m *App, effect ui.Effect) ui.Effect {
	if effect == nil {
		return nil
	}
	return m.HandleEvent(effect())
}
