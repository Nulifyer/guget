package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	ui "github.com/nulifyer/guget/internal/ui"
)

// writeResult runs an action's effect and returns its write result.
func writeResult(t *testing.T, cmd ui.Effect) writeResultMsg {
	t.Helper()
	if cmd == nil {
		t.Fatal("action scheduled nothing")
	}
	msg, ok := cmd().(writeResultMsg)
	if !ok {
		t.Fatalf("action returned %T, want writeResultMsg", msg)
	}
	return msg
}

func TestMutationUsesLifecycleCancellationBeforeWriting(t *testing.T) {
	m, _, path := newActionTestApp(t, "")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lifecycle, cancel := context.WithCancel(context.Background())
	m.lifecycle = lifecycle
	cmd := afterSettle(m, m.handleKey(ui.KeyPress(ui.Key{Code: 'u'})))
	cancel()
	result := writeResult(t, cmd)
	if result.err == nil && result.problem == "" || result.written != 0 {
		t.Fatalf("canceled mutation result=%+v", result)
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(before) {
		t.Fatal("canceled mutation changed files")
	}
}

func TestOwnWatcherRevisionIsSkippedButOverlappingExternalRevisionReloads(t *testing.T) {
	m, messages, path := newActionTestApp(t, "")
	executeActionCmd(t, m, afterSettle(m, m.handleKey(ui.KeyPress(ui.Key{Code: 'u'}))))
	finishActionReload(t, m, messages)
	state, exists, err := readWatchedFileState(path)
	if err != nil || !exists {
		t.Fatal(err)
	}
	m.handleWatchedWorkspaceChange(watchedWorkspaceChangeMsg{paths: []string{path}, states: map[string]watchedFileState{path: state}})
	if m.ctx.Reloading {
		t.Fatal("own committed revision caused a duplicate reload")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, path, strings.Replace(string(data), `Include="A" Version="2.0.0"`, `Include="A" Version="9.0.0"`, 1))
	external, _, err := readWatchedFileState(path)
	if err != nil {
		t.Fatal(err)
	}
	m.handleWatchedWorkspaceChange(watchedWorkspaceChangeMsg{paths: []string{path}, states: map[string]watchedFileState{path: external}})
	if !m.ctx.Reloading {
		t.Fatal("external write sharing the same owner was suppressed")
	}
}

func TestIncompleteFullReloadRetainsViewAndBlocksMutationUntilRepaired(t *testing.T) {
	m, messages, path := newActionTestApp(t, "")
	projects := len(m.eco.projects)
	broken := filepath.Join(filepath.Dir(path), "New.csproj")
	mustWriteFile(t, broken, `<Project`)
	m.requestReload(reloadRequestedMsg{reason: "manual reload"})
	finishActionReload(t, m, messages)
	if !m.workspaceStale || m.canMutate() || len(m.eco.projects) != projects || selectedActionPackage(m) == "" {
		t.Fatal("incomplete discovery did not preserve a read-only prior view")
	}
	if cmd := afterSettle(m, m.handleKey(ui.KeyPress(ui.Key{Code: 'u'}))); cmd != nil {
		t.Fatal("mutation used incomplete discovery")
	}
	executeActionCmd(t, m, m.handleKey(ui.KeyPress(ui.Key{Code: '?'})))
	if !m.help.active {
		t.Fatal("help was blocked with stale workspace")
	}
	m.help.closeOverlay()
	mustWriteFile(t, broken, `<Project/>`)
	m.requestReload(reloadRequestedMsg{reason: "manual reload"})
	finishActionReload(t, m, messages)
	if m.workspaceStale || !m.canMutate() || len(m.eco.projects) != projects+1 {
		t.Fatal("successful full reload did not restore mutations")
	}
}

func TestUnrelatedFullReloadPreservesSelectedDetailScroll(t *testing.T) {
	packages := actionTestPackages()
	packages[0].description = strings.Repeat("package description ", 500)
	m, messages, path := newActionTestAppFeed(t, "", packages)
	m.HandleEvent(ui.ResizeEvent{Width: 140, Height: 12})
	m.selectPackageByName("A")
	m.refreshDetail()
	deadline := time.After(5 * time.Second)
	for m.ecoPackageInfo(selectedRow(m)) == nil {
		select {
		case msg := <-messages:
			executeActionCmd(t, m, m.HandleEvent(msg))
		case <-deadline:
			t.Fatal("A's package data never arrived")
		}
	}
	m.refreshDetail()
	m.detail.vp.SetYOffset(3)
	if m.detail.vp.YOffset() != 3 {
		t.Fatal("fixture has insufficient detail content")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, path, strings.Replace(string(data), `Include="B" Version="1.0.0"`, `Include="B" Version="2.0.0"`, 1))
	m.requestReload(reloadRequestedMsg{automatic: true, paths: []string{path}})
	finishActionReload(t, m, messages)
	if selectedActionPackage(m) != "A" || m.detail.vp.YOffset() != 3 {
		t.Fatalf("selection=%s offset=%d", selectedActionPackage(m), m.detail.vp.YOffset())
	}
}

func TestMutationRejectsExternalEditBeforePlanningAndReloads(t *testing.T) {
	for _, change := range []string{"version", "framework"} {
		t.Run(change, func(t *testing.T) {
			m, messages, path := newActionTestApp(t, "")
			m.selectPackageByName("A")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			external := strings.Replace(string(data), `Version="1.0.0"`, `Version="9.0.0"`, 1)
			if change == "framework" {
				external = strings.Replace(string(data), "net8.0", "net9.0", 1)
			}
			mustWriteFile(t, path, external)
			result := writeResult(t, afterSettle(m, m.handleKey(ui.KeyPress(ui.Key{Code: 'u'}))))
			if result.err == nil && result.problem == "" || result.written != 0 {
				t.Fatalf("result=%+v", result)
			}
			after, _ := os.ReadFile(path)
			if string(after) != external {
				t.Fatal("stale recommendation overwrote external edit")
			}
			executeActionCmd(t, m, m.HandleEvent(result))
			// The watcher reports the edit; the reload reads it.
			m.requestReload(reloadRequestedMsg{automatic: true, paths: []string{path}})
			finishActionReload(t, m, messages)
			if m.ctx.Saving || m.ctx.Reloading || m.workspaceStale || !m.canMutate() {
				t.Fatal("valid disk revision did not reconcile after refusal")
			}
		})
	}
}

func TestConsecutiveSharedBuildPropsUpdatesKeepSourceRevisionsCurrent(t *testing.T) {
	files := map[string]string{
		"App.csproj":            `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`,
		"Directory.Build.props": `<Project><ItemGroup><PackageReference Include="A" Version="1.0.0"/><PackageReference Include="B" Version="1.0.0"/></ItemGroup></Project>`,
	}
	m, messages, root := newActionTestAppFiles(t, files, actionTestPackages())
	selectProjectFile(t, m, filepath.Join(root, "App.csproj"))
	for _, name := range []string{"A", "B"} {
		m.selectPackageByName(name)
		if selectedActionPackage(m) != name {
			t.Fatalf("%s is not listed", name)
		}
		cmd := afterSettle(m, m.handleKey(ui.KeyPress(ui.Key{Code: 'u'})))
		if cmd == nil {
			t.Fatalf("%s update was unavailable: %s", name, m.ctx.StatusLine)
		}
		executeActionCmd(t, m, cmd)
		finishActionReload(t, m, messages)
		if m.ctx.Saving || m.ctx.Reloading || !m.canMutate() {
			t.Fatalf("%s left update blocked", name)
		}
	}
	data, err := os.ReadFile(filepath.Join(root, "Directory.Build.props"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"A", "B"} {
		if !strings.Contains(string(data), `Include="`+name+`" Version="2.0.0"`) {
			t.Fatalf("%s was not updated:\n%s", name, data)
		}
	}
}

func TestMutationRejectsSourceConfigurationChangedAfterRecommendation(t *testing.T) {
	m, _, path := newActionTestApp(t, "")
	m.selectPackageByName("A")
	config := filepath.Join(filepath.Dir(path), "NuGet.Config")
	mustWriteFile(t, config, `<configuration><packageSources><clear/><add key="changed" value="./other-packages"/></packageSources></configuration>`)
	result := writeResult(t, afterSettle(m, m.handleKey(ui.KeyPress(ui.Key{Code: 'u'}))))
	if result.err == nil && result.problem == "" || result.written != 0 {
		t.Fatalf("stale source result=%+v", result)
	}
	data, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(data), `Version="2.0.0"`) {
		t.Fatalf("stale source recommendation changed package: %s", data)
	}
}

// A file put back as it was loaded repairs a workspace whose reload failed,
// and the reload clears what the status row said of it.
func TestAFilePutBackEndsTheStaleWorkspace(t *testing.T) {
	m, messages, path := newActionTestApp(t, "")
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	change := func(content string) {
		mustWriteFile(t, path, content)
		state, _, err := readWatchedFileState(path)
		if err != nil {
			t.Fatal(err)
		}
		m.handleWatchedWorkspaceChange(watchedWorkspaceChangeMsg{paths: []string{path}, states: map[string]watchedFileState{path: state}})
		if !m.ctx.Reloading {
			t.Fatal("the change did not reload")
		}
		finishActionReload(t, m, messages)
	}
	for _, press := range []bool{false, true} {
		change(`<Project`)
		if !m.workspaceStale || !m.ctx.StatusIsErr {
			t.Fatalf("a broken file: stale %v, status %q", m.workspaceStale, m.ctx.StatusLine)
		}
		if press {
			afterSettle(m, m.handleKey(ui.KeyPress(ui.Key{Code: 'u'})))
			if m.ctx.StatusLine != staleStatus {
				t.Fatalf("u: status %q", m.ctx.StatusLine)
			}
		}
		change(string(good))
		if m.workspaceStale || m.ctx.StatusIsErr {
			t.Errorf("put back: stale %v, status %q", m.workspaceStale, m.ctx.StatusLine)
		}
	}
}
