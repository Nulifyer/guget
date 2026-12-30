package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	ui "github.com/nulifyer/guget/internal/ui"
	style "github.com/nulifyer/guget/internal/ui/style"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// Only Ctrl+R says "reloaded from disk". Opening the workspace says
// nothing, and a reload guget asks for after its own action leaves that
// action's result on the status row.
func TestOnlyCtrlRSaysReloadedFromDisk(t *testing.T) {
	m, messages, _ := newActionTestApp(t, "")
	if m.ctx.StatusLine != "" {
		t.Fatalf("opening the workspace set the status %q", m.ctx.StatusLine)
	}
	for _, reason := range []string{"lockfiles updated", "package files changed"} {
		m.setStatus("✓ Updated A to 2.0.0", false)
		m.requestReload(reloadRequestedMsg{reason: reason})
		finishActionReload(t, m, messages)
		if m.ctx.StatusLine != "✓ Updated A to 2.0.0" {
			t.Fatalf("a reload after %q replaced the result with %q", reason, m.ctx.StatusLine)
		}
	}
	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'r', Mod: ui.ModCtrl}))
	finishActionReload(t, m, messages)
	if m.ctx.StatusLine != "✓ reloaded from disk" {
		t.Fatalf("ctrl+r status %q", m.ctx.StatusLine)
	}
}

// startRestoreAllJobs starts what R starts in a .NET and npm workspace: a
// restore of two projects and three lockfile updates.
func startRestoreAllJobs(m *App) {
	m.beginJobBatch()
	m.restoreJob, _, _ = m.startToolJob("restore", 2, "dotnet restore", "Api.csproj")
	m.ctx.Restoring = true
	m.beginJobBatch()
	m.refreshJob, _, _ = m.startToolJob("restore", 3, "npm install --package-lock-only --ignore-scripts --no-audit --no-fund", "src/client/package-lock.json")
	m.eco.refreshing = 3
}

// R ends with one summary that names every failure, whichever job ends
// last; a job that ends first says so on the running line; and a project
// whose restore failed is marked in the Projects panel until a restore of
// it succeeds.
func TestRestoreAllEndsWithOneSummary(t *testing.T) {
	newAppWidth := func(t *testing.T, width int) (*App, *fakeClock) {
		m, _, _ := newActionTestApp(t, "")
		m.HandleEvent(ui.ResizeEvent{Width: width, Height: 40})
		clock := &fakeClock{}
		m.clock = clock.now
		m.send = nil // the reloads the results ask for are not under test
		return m, clock
	}
	newApp := func(t *testing.T) (*App, *fakeClock) { return newAppWidth(t, 180) }

	t.Run("failures", func(t *testing.T) {
		m, _ := newApp(t)
		app := m.nugetProjects()[0].project.Manifest
		startRestoreAllJobs(m)
		m.HandleEvent(restoreResultMsg{projects: 2, done: 1, failed: 1, err: errors.New("exit status 1"),
			failedNames: []string{"Api.Tests.csproj"}, failedManifests: []string{app}})
		if m.ctx.StatusLine != "" {
			t.Fatalf("the restore's result replaced the status while npm ran: %q", m.ctx.StatusLine)
		}
		if row := statusRow(m); !strings.Contains(row, "npm install") || !strings.Contains(row, "✗ dotnet restore failed (1 of 2)") {
			t.Fatalf("the running line does not say the restore failed: %q", row)
		}
		m.HandleEvent(lockfilesRefreshedMsg{runs: 3, planned: 3, done: 1, failed: 2, err: errors.New("exit status 1"),
			failedNames: []string{"package-lock.json", "Cargo.lock"}})
		want := "✗ Restore failed: Api.Tests.csproj · 2 of 3 lockfiles failed (package-lock.json, Cargo.lock) · restored 1 project · l for logs"
		if m.ctx.StatusLine != want || !m.ctx.StatusIsErr {
			t.Fatalf("status %q, want %q", m.ctx.StatusLine, want)
		}
		m.focus = focusProjects
		if frame := text.Strip(m.Render().Content); !strings.Contains(frame, "✗ restore failed") {
			t.Fatalf("the Projects panel does not mark the failed project:\n%s", frame)
		}
		m.HandleEvent(restoreResultMsg{projects: 1, done: 1, only: "App.csproj", doneManifests: []string{app}})
		if frame := text.Strip(m.Render().Content); strings.Contains(frame, "✗ restore failed") {
			t.Fatalf("the mark outlived a successful restore:\n%s", frame)
		}
	})

	t.Run("success", func(t *testing.T) {
		m, clock := newApp(t)
		startRestoreAllJobs(m)
		clock.advance(5 * time.Second)
		m.HandleEvent(lockfilesRefreshedMsg{runs: 3, planned: 3, done: 3})
		if row := statusRow(m); !strings.Contains(row, "✓ updated 3 lockfiles") {
			t.Fatalf("the running line lacks the lockfiles' result: %q", row)
		}
		clock.advance(9 * time.Second)
		m.HandleEvent(restoreResultMsg{projects: 2, done: 2})
		if want := "✓ Restored 2 projects · updated 3 lockfiles in 14s"; m.ctx.StatusLine != want {
			t.Fatalf("status %q, want %q", m.ctx.StatusLine, want)
		}
	})

	// A narrow row drops a success's asides before it cuts R's second half.
	t.Run("narrow", func(t *testing.T) {
		m, _ := newAppWidth(t, 70)
		startRestoreAllJobs(m)
		m.HandleEvent(restoreResultMsg{projects: 1, done: 1, only: "Api.csproj", affected: 1})
		m.HandleEvent(lockfilesRefreshedMsg{runs: 2, planned: 2, done: 2})
		if want := "✓ Restored Api.csproj · updated 2 lockfiles"; m.ctx.StatusLine != want {
			t.Fatalf("status %q, want %q", m.ctx.StatusLine, want)
		}
	})

	// A failure leads the summary and names the setting that timed it out;
	// what worked follows.
	t.Run("timed out", func(t *testing.T) {
		m, _ := newAppWidth(t, 180)
		startRestoreAllJobs(m)
		m.HandleEvent(restoreResultMsg{projects: 2, done: 2})
		m.HandleEvent(lockfilesRefreshedMsg{planned: 1, runs: 1, failed: 1, err: errors.New("timed out"), timedOut: "package-lock.json", timeout: 20 * time.Second,
			only: "package-lock.json", failedNames: []string{"package-lock.json " + timedOutText(20*time.Second)}})
		if want := "✗ package-lock.json timed out after 20s (tool-timeout setting) · restored 2 projects · l for logs"; m.ctx.StatusLine != want {
			t.Fatalf("status %q, want %q", m.ctx.StatusLine, want)
		}
	})

	// Every stopped command is named; a narrow row drops their targets
	// but keeps the failures and the hint.
	for _, test := range []struct {
		width int
		stops string
	}{
		{240, "■ Stopped npm install (src/client/package-lock.json) after 12s and dotnet restore (Api.Tests.csproj) after 1s"},
		{180, "■ Stopped npm install after 12s and dotnet restore after 1s"},
	} {
		t.Run(fmt.Sprintf("stopped and timed out at %d", test.width), func(t *testing.T) {
			m, _ := newAppWidth(t, test.width)
			startRestoreAllJobs(m)
			m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEscape}))
			m.HandleEvent(restoreResultMsg{planned: 2, projects: 1, stopped: true, stoppedCommand: "dotnet restore", stoppedTarget: "Api.Tests.csproj", stoppedAfter: time.Second, done: 1})
			m.HandleEvent(lockfilesRefreshedMsg{planned: 3, runs: 1, failed: 1, err: errors.New("timed out"), timedOut: "Cargo.lock", timeout: 8 * time.Second,
				failedNames: []string{"Cargo.lock timed out after 8s"}, stopped: true, stoppedCommand: "npm install --package-lock-only", stoppedTarget: "src/client/package-lock.json", stoppedAfter: 12 * time.Second})
			status := m.ctx.StatusLine
			for _, want := range []string{test.stops, "1 of 2 projects restored", "Cargo.lock timed out after 8s", "l for logs"} {
				if !strings.Contains(status, want) {
					t.Errorf("status %q lacks %q", status, want)
				}
			}
		})
	}
}

// A second R while R runs, or any refusal while a command's running line
// covers the status row, shows on the running line for a while.
func TestRefusalsShowOnTheRunningLine(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	m.HandleEvent(ui.ResizeEvent{Width: 180, Height: 40})
	clock := &fakeClock{}
	m.clock = clock.now
	m.beginJobBatch()
	m.restoreJob, _, _ = m.startToolJob("restore", 1, "dotnet restore", "App.csproj")
	m.ctx.Restoring = true
	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'R', Text: "R"}))
	if row := statusRow(m); !strings.Contains(row, "dotnet restore") || !strings.Contains(row, "R: the restore is already running; esc stops it") {
		t.Fatalf("the second R is not on the running line: %q", row)
	}
	clock.advance(flashFor + time.Second)
	if row := statusRow(m); strings.Contains(row, "already running") {
		t.Fatalf("the notice stayed: %q", row)
	}
	// The restore half ended; the lockfile half runs: a second R starts
	// no restore again.
	endToolJob(&m.restoreJob)
	m.ctx.Restoring = false
	m.refreshJob, _, _ = m.startToolJob("update", 1, "npm install --package-lock-only", "package-lock.json")
	m.eco.refreshing = 1
	if effect := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'R', Text: "R"})); effect != nil || m.ctx.Restoring || m.restoreJob != nil {
		t.Fatalf("a second R while the lockfiles update restarted the restore: restoring %v", m.ctx.Restoring)
	}
	if row := statusRow(m); !strings.Contains(row, "R: the lockfile update is already running; esc stops it") {
		t.Fatalf("the second R does not say what runs: %q", row)
	}
	endToolJob(&m.refreshJob)
	m.eco.refreshing = 0
	m.restoreJob, _, _ = m.startToolJob("restore", 1, "dotnet restore", "App.csproj")
	m.ctx.Restoring = true
	clock.advance(flashFor + time.Second)
	// r on the restoring project says the same.
	m.focus = focusPackages
	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'r', Text: "r"}))
	if row := statusRow(m); !strings.Contains(row, "r: the restore is already running; esc stops it") {
		t.Fatalf("r while restoring is not on the running line: %q", row)
	}
	// r on All Projects does what R does, and answers as r.
	clock.advance(flashFor + time.Second)
	m.selectProjectByKey("")
	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'r', Text: "r"}))
	if row := statusRow(m); !strings.Contains(row, "r: the restore is already running; esc stops it") {
		t.Fatalf("r on All Projects while restoring: %q", row)
	}
}

// Package actions pressed while a reload, a save, or a lockfile command
// runs wait in a queue the running line shows, and run in order once the
// work ends. A held key does not queue its repeats; esc clears the queue.
func TestPackageActionsQueueWhileWorkRuns(t *testing.T) {
	m, messages, path := newActionTestApp(t, `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0"/><PackageReference Include="B" Version="1.0.0"/><PackageReference Include="C" Version="1.0.0"/></ItemGroup></Project>`)
	m.HandleEvent(ui.ResizeEvent{Width: 180, Height: 40})
	m.ctx.Reloading = true
	for _, name := range []string{"A", "B", "B"} {
		m.selectPackageByName(name)
		if effect := afterQuestion(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"}))); effect != nil {
			t.Fatalf("u on %s started work during a reload", name)
		}
	}
	m.selectPackageByName("C")
	afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u", IsRepeat: true})))
	if got := m.queuedNames(); strings.Join(got, ",") != "A,B" {
		t.Fatalf("queue %v, want A then B once each, without the held key's repeat", got)
	}
	if row := statusRow(m); !strings.Contains(row, "reloading...") || !strings.Contains(row, "queued: A, B") {
		t.Fatalf("the status row does not show the queue: %q", row)
	}

	// The reload ends: A's update starts, B waits for it.
	// Any event after the work ends starts the queue; the spinner's tick
	// is not used, as executeActionCmd would follow its ticks forever.
	m.ctx.Reloading = false
	effect := afterSettle(m, m.HandleEvent(ui.ResizeEvent{Width: 180, Height: 40}))
	if !m.ctx.Saving || len(m.actionQueue) != 1 {
		t.Fatalf("the first queued action did not start: saving %v queue %v", m.ctx.Saving, m.queuedNames())
	}
	executeActionCmd(t, m, effect)
	finishActionReload(t, m, messages)
	for m.ctx.Saving || m.ctx.Reloading || len(m.actionQueue) > 0 {
		select {
		case msg := <-messages:
			executeActionCmd(t, m, m.HandleEvent(msg))
		case <-time.After(10 * time.Second):
			t.Fatalf("the queue did not drain: %v; status %q", m.queuedNames(), m.ctx.StatusLine)
		}
	}
	finishActionReload(t, m, messages)
	content := readFile(t, path)
	for _, want := range []string{`Include="A" Version="2.0.0"`, `Include="B" Version="2.0.0"`, `Include="C" Version="1.0.0"`} {
		if !strings.Contains(content, want) {
			t.Fatalf("App.csproj lacks %s:\n%s", want, content)
		}
	}

	// Esc clears a queue rather than quit.
	m.ctx.Reloading = true
	m.selectPackageByName("C")
	afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"})))
	if effect := m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEscape})); effect != nil || len(m.actionQueue) != 0 {
		t.Fatalf("esc did not clear the queue (queue %v)", m.queuedNames())
	}
	if m.ctx.StatusLine != "■ Cleared 1 queued action" {
		t.Fatalf("status %q", m.ctx.StatusLine)
	}
}

// After a restore guget ran, the status keeps its result through the
// reload, and the file watcher takes the lockfile the tool wrote as
// guget's own, so it does not reload a second time.
func TestLockfileResultSurvivesTheReloadAndTheWatcher(t *testing.T) {
	root := filepath.Join(t.TempDir(), "golden-npm")
	writeGoldenNPMWorkspace(t, root)
	installFakeTool(t, "npm", "touch-lockfile")
	g := newGoldenApp(t, root, 140, 40)
	g.selectProject("@golden/web")
	g.handleKey("R")
	g.pumpUntil("the lockfile update", 15*time.Second, func() bool { return g.m.refreshJob == nil })
	g.settle()
	if untimed(g.m.ctx.StatusLine) != "✓ Restored golden-npm" {
		t.Fatalf("status %q after the reload", g.m.ctx.StatusLine)
	}
	lockfile := filepath.Join(root, "package-lock.json")
	states, err := readWatchedFileStates(nil, []string{lockfile})
	if err != nil {
		t.Fatal(err)
	}
	// More reloads of guget's own, as a Ctrl+U run makes one per package,
	// before the watcher's poll reports the lockfile.
	for range 3 {
		g.m.requestReload(reloadRequestedMsg{reason: "package files changed"})
		g.settle()
	}
	g.handle(watchedWorkspaceChangeMsg{paths: []string{lockfile}, states: states})
	if g.m.ctx.Reloading || g.m.hasPendingReload {
		t.Fatal("the watcher reloaded the lockfile guget's own command wrote")
	}
}

// The watcher's reload after someone else's change does not replace what
// a key just answered, such as a refusal; a while later it does.
func TestWatcherReloadKeepsAStatusJustShown(t *testing.T) {
	m, messages, path := newActionTestApp(t, "")
	clock := &fakeClock{}
	m.clock = clock.now
	external := reloadRequestedMsg{reason: "disk changes detected", automatic: true, paths: []string{path}}
	refusal := "Press Enter to focus packages, then u"
	m.setStatus(refusal, false)
	m.requestReload(external)
	finishActionReload(t, m, messages)
	if m.ctx.StatusLine != refusal {
		t.Fatalf("the watcher's reload replaced the refusal: %q", m.ctx.StatusLine)
	}
	clock.advance(statusJustShownFor)
	m.requestReload(external)
	finishActionReload(t, m, messages)
	if m.ctx.StatusLine != "✓ reloaded after 1 disk change" {
		t.Fatalf("a later reload after someone else's change: %q", m.ctx.StatusLine)
	}
}

// A lookup that fails reads as what happened at which source, with the
// retry first; the tool's output names the error a failed command reports.
func TestFailureTextLeadsWithWhatHappened(t *testing.T) {
	for _, test := range []struct{ problem, want string }{
		{`fetching service index: Get "https://api.nuget.org/v3/index.json": proxyconnect tcp: dial tcp 127.0.0.1:9: connect: connection refused`, "the proxy refused the connection to api.nuget.org"},
		{"registry.npmjs.org: no answer within 30s", "api.nuget.org did not answer"},
		{"dial tcp: lookup api.nuget.org: no such host", "api.nuget.org could not be found (DNS)"},
		{"tls: failed to verify certificate: x509: certificate signed by unknown authority", "api.nuget.org's certificate is not trusted"},
		// A rate limit reads as one, whatever status carries it.
		{"pypi.org: 429 Too Many Requests", "api.nuget.org is limiting requests (rate limited); try again in a few minutes"},
		{"corp.test: 403 Forbidden (rate limited); the index is limiting requests, try again in a few minutes", "api.nuget.org is limiting requests (rate limited); try again in a few minutes"},
		// A refusal says whether credentials went out.
		{"pypi.org: 403 Forbidden (access refused; no credentials were sent)", "api.nuget.org refused access; no credentials were sent"},
		{"corp.test: 401 Unauthorized (the index wants credentials, and none are set up for it)", "api.nuget.org wants credentials, and none were found for it"},
		{"corp.test: 401 Unauthorized (credentials refused)", "api.nuget.org refused the credentials"},
		{"registry.npmjs.org: 401 Unauthorized", "api.nuget.org refused the request as unauthorized (credentials missing or refused)"},
		{"registry.npmjs.org: 403 Forbidden", "api.nuget.org refused access (403 Forbidden)"},
		// A status code inside a version or address is not one.
		{"no version of foo satisfies >=1.4013,<2.403.1", "no version of foo satisfies >=1.4013,<2.403.1"},
	} {
		if got := sourceProblem("api.nuget.org", test.problem); got != test.want {
			t.Errorf("sourceProblem(%q) = %q, want %q", test.problem, got, test.want)
		}
	}
	for _, test := range []struct {
		tail []string
		want string
	}{
		{[]string{"npm error code EPERM", "npm error syscall open", "npm error Error: EPERM: operation not permitted, open 'package-lock.json'"}, "EPERM: operation not permitted, open 'package-lock.json'"},
		{[]string{"npm error code EBUSY", "npm error syscall rename", `npm error path C:\w\node_modules\react`, `npm error dest C:\w\node_modules\.react-iwx`, "npm error errno -4082", "npm error EBUSY: resource busy or locked, rename"}, "EBUSY: resource busy or locked, rename"},
		{[]string{"    Updating crates.io index", "error: failed to get `regex` as a dependency of package `indexer v0.1.0`"}, "failed to get `regex` as a dependency of package `indexer v0.1.0`"},
		{[]string{"go: github.com/spf13/cobra@v1.10.2: no such host"}, "go: github.com/spf13/cobra@v1.10.2: no such host"},
		{nil, "exit status 1"},
		// An ERESOLVE names the package npm's next lines blame (report P6).
		{[]string{"npm error code ERESOLVE", "npm error ERESOLVE could not resolve", "npm error", "npm error While resolving: @tanstack/react-query@5.24.1", "npm error Found: react@19.3.1", "npm error", "npm error Could not resolve dependency:", `npm error peer react@"^18.0.0" from @tanstack/react-query@5.24.1`, "npm error node_modules/@tanstack/react-query"}, "@tanstack/react-query@5.24.1 needs peer react@^18.0.0"},
		{[]string{"npm ERR! code ERESOLVE", "npm ERR! ERESOLVE unable to resolve dependency tree", "npm ERR! Could not resolve dependency:", `npm ERR! dev eslint@"^8.0.0" from the root project`}, `could not resolve dev eslint@"^8.0.0" from the root project`},
		{[]string{"npm error code ERESOLVE", "npm error ERESOLVE could not resolve"}, "ERESOLVE could not resolve"},
	} {
		if got := toolErrorLine(test.tail, errors.New("exit status 1")); got != test.want {
			t.Errorf("toolErrorLine(%q) = %q, want %q", test.tail, got, test.want)
		}
	}
}

// A NuGet update says that r restores it, and the status row keeps a
// reminder of unrestored edits until a restore covers them.
func TestNuGetEditsShowUntilRestored(t *testing.T) {
	m, messages, _ := newActionTestApp(t, "")
	m.HandleEvent(ui.ResizeEvent{Width: 180, Height: 40})
	m.selectPackageByName("A")
	executeActionCmd(t, m, m.updatePackage(scopeSelected))
	finishActionReload(t, m, messages)
	if !strings.HasSuffix(m.ctx.StatusLine, "; r restores") {
		t.Fatalf("status %q lacks the restore hint", m.ctx.StatusLine)
	}
	if row := statusRow(m); !strings.Contains(row, "1 edited file not restored · r") {
		t.Fatalf("no reminder of the unrestored edit: %q", row)
	}
	m.HandleEvent(restoreResultMsg{covered: m.pendingRestoreChanges, projects: 1, done: 1, only: "App.csproj"})
	if row := statusRow(m); strings.Contains(row, "not restored") {
		t.Fatalf("the reminder outlived the restore: %q", row)
	}
}

// An add and a remove in a NuGet project leave the same reminder as an
// update: the files they wrote wait for a restore.
func TestNuGetAddAndRemoveShowUntilRestored(t *testing.T) {
	m, messages, project := newActionTestApp(t, "")
	m.HandleEvent(ui.ResizeEvent{Width: 180, Height: 40})
	for _, step := range []struct {
		name string
		run  func() ui.Effect
	}{
		{"add", func() ui.Effect { return addToSelected(m, "C", "1.0.0") }},
		{"remove", func() ui.Effect { return removeNamed(t, m, "B") }},
	} {
		executeActionCmd(t, m, step.run())
		finishActionReload(t, m, messages)
		if !slices.Contains(m.pendingRestoreChanges, project) {
			t.Fatalf("%s: pending restore changes = %q, want %s", step.name, m.pendingRestoreChanges, project)
		}
		if row := statusRow(m); !strings.Contains(row, "1 edited file not restored · r") {
			t.Fatalf("%s: no reminder of the unrestored edit: %q", step.name, row)
		}
		m.HandleEvent(restoreResultMsg{covered: m.pendingRestoreChanges, projects: 1, done: 1, only: "App.csproj"})
	}
}

// While package data loads, the status row leads with the spinner and
// says what it waits for; a source that stays silent is given up on after
// the shared limit, the status says the packages could not be checked,
// and the log has a line for the source.
func TestSilentSourceIsGivenUpAndReported(t *testing.T) {
	saved := metadataStallLimit
	metadataStallLimit = 400 * time.Millisecond
	t.Cleanup(func() { metadataStallLimit = saved })
	isolateNuGetUser(t)
	packages := actionTestPackages()
	packages[2].fail = "hang"
	feed := newGoldenFeed(t, packages, true)
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "App.csproj"), `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0"/><PackageReference Include="B" Version="1.0.0"/><PackageReference Include="C" Version="1.0.0"/></ItemGroup></Project>`)
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+feed.indexURL()+`"/></packageSources></configuration>`)
	var waiting string
	g := newGoldenAppWith(t, root, 160, 40, func(m *App) bool {
		if row := statusRow(m); strings.Contains(row, "loading package data 2/3") {
			waiting = row
		}
		return loaded(m)
	}, BuiltFlags{SortBy: "name:asc", NoUpdateCheck: true})
	captureAppLog(t, g)
	if !strings.Contains(waiting, "⠋ loading package data 2/3 · waiting for 127.0.0.1:") {
		t.Errorf("the loading line did not say what it waits for: %q", waiting)
	}
	if !g.m.ctx.StatusIsErr || !strings.HasPrefix(g.m.ctx.StatusLine, "✗ 1 of 3 packages could not be checked: no answer (local)") ||
		!strings.HasSuffix(g.m.ctx.StatusLine, "; ctrl+r retries · l for logs") {
		t.Fatalf("status %q", g.m.ctx.StatusLine)
	}
	g.m.focus = focusPackages
	g.m.selectPackageByName("C")
	row := selectedRow(g.m)
	if row.err == nil || !strings.Contains(row.err.Error(), "no answer within 400ms") {
		t.Fatalf("C's error %v", row.err)
	}
	g.handleKey("u")
	if status := g.m.ctx.StatusLine; !strings.HasPrefix(status, "✗ Cannot update C: ") || !strings.Contains(status, "did not answer; ctrl+r retries") {
		t.Fatalf("u on C: %q", status)
	}

	// The retry the status offers fails the same way: its result is the
	// same error, not a tick.
	g.handleKey("ctrl+r")
	var retrying []string
	g.pumpUntil("the retry", 15*time.Second, func() bool {
		if g.m.ctx.PendingPackages.Len() > 0 && retrying == nil {
			retrying = g.m.waitingSources()
		}
		return !g.m.ctx.Reloading && g.m.ctx.PendingPackages.Len() == 0 && strings.HasPrefix(g.m.ctx.StatusLine, "✗ 1 of 3")
	})
	if !g.m.ctx.StatusIsErr || !strings.HasSuffix(g.m.ctx.StatusLine, "; ctrl+r retries · l for logs") {
		t.Fatalf("after ctrl+r: %q", g.m.ctx.StatusLine)
	}
	// The retry's loading line names the source it asks again, as the
	// first load's did (Windows review).
	if len(retrying) != 1 || !strings.HasPrefix(retrying[0], "127.0.0.1:") {
		t.Errorf("the retry's loading line waits for %q", retrying)
	}

	// A reload that keeps the package data, such as one after a disk
	// change, does not ask the source again and so does not wait for it.
	g.handle(reloadRequestedMsg{reason: "disk changes detected", automatic: true})
	g.pumpUntil("the automatic reload", 5*time.Second, func() bool {
		return !g.m.ctx.Reloading && !g.m.eco.loading
	})
	if n := g.m.ctx.PendingPackages.Len(); n != 0 {
		t.Fatalf("the automatic reload waits for %d packages: %q", n, statusRow(g.m))
	}
}

// A load whose sources failed ends on an error status naming them. The
// log's line per source is logSourceFailures' (TestSourceFailuresAreOneLinePerSource).
func TestLoadFailuresEndOnAnErrorStatus(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	p := m.nugetProjects()[0]
	for i := range p.assessments {
		p.assessments[i] = ecosystem.Assessment{Source: "https://api.nuget.org/v3/index.json", Err: "api.nuget.org: no answer within 30s"}
	}
	m.eco.loadEnded, m.eco.reportLoad = true, true
	m.checkLoadEnd()
	if want := "✗ 2 of 2 packages could not be checked: no answer (api.nuget.org); ctrl+r retries · l for logs"; m.ctx.StatusLine != want {
		t.Fatalf("status %q, want %q", m.ctx.StatusLine, want)
	}
}

// A result that came in while the load ran stays on the status row, and
// the load's failure joins it; a status from before the load is replaced.
func TestLoadFailuresJoinAResultFromDuringTheLoad(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	m.ctx.Width = 220
	clock := &fakeClock{}
	m.clock = clock.now
	p := m.nugetProjects()[0]
	fail := func() {
		for i := range p.assessments {
			p.assessments[i] = ecosystem.Assessment{Source: "https://api.nuget.org/v3/index.json", Err: "api.nuget.org: no answer within 30s"}
		}
		m.eco.loadEnded, m.eco.reportLoad = true, true
		m.checkLoadEnd()
	}

	m.setStatus("✓ Updated A to 2.0.0", false)
	clock.advance(time.Second)
	m.eco.loadStarted = m.timeNow()
	fail()
	if want := "✗ 2 of 2 packages could not be checked: no answer (api.nuget.org); ctrl+r retries · l for logs"; m.ctx.StatusLine != want {
		t.Fatalf("a status from before the load: %q, want %q", m.ctx.StatusLine, want)
	}

	m.eco.loadStarted = m.timeNow()
	clock.advance(20 * time.Second)
	m.setStatus("✗ Updating package-lock.json timed out after 20s (tool-timeout setting); l for logs", true)
	clock.advance(10 * time.Second)
	fail()
	if want := "✗ Updating package-lock.json timed out after 20s (tool-timeout setting) · 2 of 2 packages not checked; ctrl+r retries · l for logs"; m.ctx.StatusLine != want || !m.ctx.StatusIsErr {
		t.Fatalf("a result from during the load: %q, want %q", m.ctx.StatusLine, want)
	}
}

// R pressed again while R runs re-runs the restore: the summary and the
// running line say its result once.
func TestRepeatedJobResultsAreSaidOnce(t *testing.T) {
	failed := restoreOutcome(restoreResultMsg{projects: 2, done: 1, failed: 1, err: errors.New("exit status 1"), failedNames: []string{"Api.Tests.csproj"}})
	b := &jobBatch{outcomes: []jobOutcome{failed, failed, lockfileOutcome(lockfilesRefreshedMsg{runs: 3, planned: 3, done: 3}, "✓ Updated 3 lockfiles", false)}}
	if status, _ := b.summary(time.Time{}, 200); status != "✗ Restore failed: Api.Tests.csproj · restored 1 project · updated 3 lockfiles · l for logs" {
		t.Errorf("summary %q", status)
	}
	m := &App{jobBatch: b}
	if notes := m.jobNotes(); len(notes) != 2 {
		t.Errorf("notes %q", notes)
	}
}

// R over .NET and other ecosystems that all restored says one count.
func TestRestoredPartsAreSummed(t *testing.T) {
	b := &jobBatch{outcomes: []jobOutcome{
		restoreOutcome(restoreResultMsg{projects: 2, done: 2}),
		lockfileOutcome(lockfilesRefreshedMsg{runs: 3, restores: 3, planned: 3, done: 3}, "✓ Restored 3 projects", false),
	}}
	if status, _ := b.summary(time.Time{}, 200); status != "✓ Restored 5 projects" {
		t.Errorf("summary %q", status)
	}
	// A half that names its one project counts as one (Windows review
	// polish 1): "Restored 2 projects · restored acme.portal.client".
	b = &jobBatch{outcomes: []jobOutcome{
		restoreOutcome(restoreResultMsg{projects: 2, done: 2}),
		lockfileOutcome(lockfilesRefreshedMsg{runs: 1, restores: 1, planned: 1, done: 1, only: "acme.portal.client"}, "✓ Restored acme.portal.client", false),
	}}
	if status, _ := b.summary(time.Time{}, 200); status != "✓ Restored 3 projects" {
		t.Errorf("summary %q", status)
	}
	b = &jobBatch{outcomes: []jobOutcome{
		restoreOutcome(restoreResultMsg{projects: 1, done: 1, only: "Api.csproj", affected: 1}),
		lockfileOutcome(lockfilesRefreshedMsg{runs: 2, restores: 2, planned: 2, done: 2}, "✓ Restored 2 projects", false),
	}}
	if status, _ := b.summary(time.Time{}, 200); status != "✓ Restored 3 projects" {
		t.Errorf("summary %q", status)
	}
	// Alone, a named project stays named.
	b = &jobBatch{outcomes: []jobOutcome{restoreOutcome(restoreResultMsg{projects: 1, done: 1, only: "Api.csproj"})}}
	if status, _ := b.summary(time.Time{}, 200); status != "✓ Restored Api.csproj" {
		t.Errorf("summary %q", status)
	}
	got := sumRestored([]string{"restored 1 project", "updated 2 lockfiles", "restored 2 projects"}, nil, 0, 0)
	if strings.Join(got, "|") != "restored 3 projects|updated 2 lockfiles" {
		t.Errorf("sumRestored %q", got)
	}
}

// A lookup the shared limit cancelled reads as unanswered, however the
// registry's client words the cancellation.
func TestCancelledLookupReadsAsNoAnswer(t *testing.T) {
	dep := ecosystem.Dependency{Name: "requests", Source: "https://pypi.org/simple"}
	for _, err := range []string{"canceled", "context canceled", `Get "https://pypi.org/simple/requests/": net/http: request canceled`} {
		a := ecosystem.Assessment{Err: err}
		markUnansweredOne(dep, &a, 30*time.Second)
		if a.Err != "pypi.org: no answer within 30s" {
			t.Errorf("%q became %q", err, a.Err)
		}
	}
}

// A new command's running line does not carry the last action's result.
func TestANewCommandClearsTheLastResult(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	m.ctx.Reloading = true
	m.setStatus("✓ Updated axios to 1.22.0 in package-lock.json", false)
	if text, _ := m.flashText(); text == "" {
		t.Fatal("the result set during the reload is not shown")
	}
	m.ctx.Reloading = false
	m.refreshJob, _, _ = m.startToolJob("restore", 1, "npm update vite", "package-lock.json")
	if text, _ := m.flashText(); text != "" {
		t.Errorf("the new command's line shows %q", text)
	}
}

// A press on the package being updated is dropped, not queued to update it
// again; a queued update that meets its package still loading after the
// reload waits for it, and the last status is the update's success.
func TestQueuedUpdateWaitsForItsPackageAndDropsARepeat(t *testing.T) {
	m, messages, path := newActionTestApp(t, `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0"/><PackageReference Include="B" Version="1.0.0"/><PackageReference Include="C" Version="1.0.0"/></ItemGroup></Project>`)
	m.HandleEvent(ui.ResizeEvent{Width: 180, Height: 40})
	press := func(name string) ui.Effect {
		m.selectPackageByName(name)
		return afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"})))
	}
	save := press("A")
	if !m.ctx.Saving {
		t.Fatalf("u on A did not start: %q", m.ctx.StatusLine)
	}
	if press("A") != nil || len(m.actionQueue) != 0 {
		t.Fatalf("a second u on A, which is being updated, was queued: %v", m.queuedNames())
	}
	press("B")
	if got := m.queuedNames(); strings.Join(got, ",") != "B" {
		t.Fatalf("queue %v, want B", got)
	}

	var statuses []string
	effects := []ui.Effect{save}
	deadline := time.After(10 * time.Second)
	for {
		for len(effects) > 0 {
			effect := effects[0]
			effects = effects[1:]
			if effect == nil {
				continue
			}
			msg := effect()
			if batch, ok := msg.(ui.Effects); ok {
				effects = append(effects, batch...)
				continue
			}
			effects = append(effects, m.HandleEvent(msg))
			statuses = append(statuses, m.ctx.StatusLine)
		}
		if !m.actionBusy() && len(m.actionQueue) == 0 && m.ctx.PendingPackages.Len() == 0 && m.updating == nil {
			break
		}
		select {
		case msg := <-messages:
			effects = append(effects, m.HandleEvent(msg))
			statuses = append(statuses, m.ctx.StatusLine)
		case <-deadline:
			t.Fatalf("the queue did not drain: %v; status %q", m.queuedNames(), m.ctx.StatusLine)
		}
	}
	for _, status := range statuses {
		if strings.Contains(status, "still loading") || strings.Contains(status, "up to date") {
			t.Errorf("status %q during the run; all: %q", status, statuses)
		}
	}
	if !strings.Contains(m.ctx.StatusLine, "Updated B to 2.0.0") {
		t.Errorf("final status %q, want B's update", m.ctx.StatusLine)
	}
	content := readFile(t, path)
	for _, want := range []string{`Include="A" Version="2.0.0"`, `Include="B" Version="2.0.0"`, `Include="C" Version="1.0.0"`} {
		if !strings.Contains(content, want) {
			t.Errorf("App.csproj lacks %s:\n%s", want, content)
		}
	}
}

// A queued update whose package is loading again when the work before it
// ends waits for the package's data instead of saying it is still loading.
func TestQueuedUpdateWaitsWhileItsPackageLoads(t *testing.T) {
	m, messages, path := newActionTestApp(t, `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0"/><PackageReference Include="B" Version="1.0.0"/></ItemGroup></Project>`)
	m.HandleEvent(ui.ResizeEvent{Width: 180, Height: 40})
	m.ctx.StatusLine = "✓ Updated A to 2.0.0 (1 file)"
	m.ctx.Reloading = true
	m.selectPackageByName("B")
	afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"})))
	if got := m.queuedNames(); strings.Join(got, ",") != "B" {
		t.Fatalf("queue %v, want B", got)
	}
	// The reload ends with B's versions being read again.
	p := m.selectedEco()
	b := slices.IndexFunc(p.project.Dependencies, func(d ecosystem.Dependency) bool { return d.Name == "B" })
	p.stale = make([]bool, len(p.project.Dependencies))
	p.stale[b] = true
	m.ctx.Reloading = false
	m.rebuildPackageRows()
	if effect := m.HandleEvent(ui.ResizeEvent{Width: 180, Height: 40}); m.ctx.Saving || len(m.actionQueue) != 1 {
		t.Fatalf("the queued update ran while B loads: saving %v queue %v effect %v", m.ctx.Saving, m.queuedNames(), effect != nil)
	}
	if m.ctx.StatusLine != "✓ Updated A to 2.0.0 (1 file)" {
		t.Fatalf("status %q, want the update before", m.ctx.StatusLine)
	}
	// B's data arrives: the update runs.
	p.stale[b] = false
	m.rebuildPackageRows()
	effect := afterSettle(m, m.HandleEvent(ui.ResizeEvent{Width: 180, Height: 40}))
	if !m.ctx.Saving || len(m.actionQueue) != 0 {
		t.Fatalf("the queued update did not start once B loaded: queue %v status %q", m.queuedNames(), m.ctx.StatusLine)
	}
	executeActionCmd(t, m, effect)
	finishActionReload(t, m, messages)
	if !strings.Contains(m.ctx.StatusLine, "Updated B to 2.0.0") || !strings.Contains(readFile(t, path), `Include="B" Version="2.0.0"`) {
		t.Fatalf("status %q", m.ctx.StatusLine)
	}
}

// A status line cut to fit keeps its way forward, the "; r restores" hint
// and the log pointer, and marks the cut with "…".
func TestFitStatusKeepsTheWayForward(t *testing.T) {
	cases := []struct {
		text  string
		width int
		want  string
	}{
		{"✓ Updated A to 2.0.0 (1 file)", 74, "✓ Updated A to 2.0.0 (1 file)"},
		{"✗ Restore failed for 1 of 2 projects · 2 of 3 lockfiles failed · l for logs", 74,
			"✗ Restore failed for 1 of 2 projects · 2 of 3 lockfiles fail… · l for logs"},
		{"✓ Updated 24 packages; r restores and updates the lockfiles", 56,
			"✓ Updated 24 pack…; r restores and updates the lockfiles"},
		{`▲ Not updated: read-only; edit src/client/package.json to change it`, 64,
			"▲ Not updated: read-…; edit src/client/package.json to change it"},
		{"✓ Updated 24 packages and nothing else to say about them", 30, "✓ Updated 24 packages and not…"},
		// A cut at a separator drops the separator.
		{"■ Stopped npm install · 1 queued change dropped · restore failed · l for logs", 64,
			"■ Stopped npm install · 1 queued change dropped… · l for logs"},
	}
	for _, tc := range cases {
		got := fitStatus(tc.text, tc.width)
		if got != tc.want {
			t.Errorf("fitStatus(%q, %d) = %q, want %q", tc.text, tc.width, got, tc.want)
		}
		if w := text.StringWidth(got); w > tc.width {
			t.Errorf("fitStatus(%q, %d) is %d cells", tc.text, tc.width, w)
		}
	}
}

// A load failure joined to an action's result fits by dropping detail
// whole, never by cutting a word of the failure (Windows review polish 5).
func TestJoinedLoadFailureIsNotCutMidWord(t *testing.T) {
	prior := "✓ Updated 9 packages (NuGet 4 · Go 5) · skipped 1 pinned, 6 still loading; r restores"
	const recovery = "; ctrl+r retries · l for logs"
	whole := []string{
		prior + " · 6 of 17 packages not checked" + recovery,
		"✓ Updated 9 packages · skipped 1 pinned, 6 still loading; r restores · 6 of 17 packages not checked" + recovery,
		"✓ Updated 9 packages · skipped 1 pinned, 6 still loading; r restores · 6 not checked" + recovery,
	}
	type want struct {
		width int
		want  string
	}
	var cases []want
	for _, w := range whole {
		cases = append(cases, want{text.StringWidth(w), w})
	}
	cases = append(cases, want{text.StringWidth(whole[2]) - 4, "✓ Updated 9 packages · skipped 1 pinned, 6 still…; r restores · 6 not checked" + recovery})
	for _, tc := range cases {
		got := joinLoadFailure(prior, 6, 17, recovery, tc.width)
		if got != tc.want || text.StringWidth(got) > tc.width {
			t.Errorf("%d: got\n%q\nwant\n%q", tc.width, got, tc.want)
		}
	}
}

// A stop is drawn in yellow, neither a success's green nor a failure's red
// (Windows review polish 8).
func TestStoppedStatusIsNotGreen(t *testing.T) {
	initTheme("auto-dark", true)
	for text, want := range map[string]style.Style{
		"■ Stopped npm install (web/package.json) after 5s": styleYellow,
		"✓ Restored 2 projects":                             styleGreen,
	} {
		if got := statusStyle(text, false).Render("x"); got != want.Render("x") {
			t.Errorf("%q drawn as %q", text, got)
		}
	}
	if got := statusStyle("■ Stopped · 1 failed", true).Render("x"); got != styleRed.Render("x") {
		t.Errorf("a failure is not red: %q", got)
	}
}

// R's summary keeps an install's notice after the time, with the project
// it is about, and on a narrow row says it in fewer words rather than
// lose it.
func TestRestoreSummaryKeepsTheSkippedScriptsNotice(t *testing.T) {
	now := time.Now()
	npm := lockfileOutcome(lockfilesRefreshedMsg{runs: 1, planned: 1, done: 1, allRestore: true, only: "web"}, "✓ Restored web", false)
	npm.notice = "web: npm skipped esbuild's install script (allowScripts)"
	b := &jobBatch{since: now.Add(-12 * time.Second), outcomes: []jobOutcome{restoreOutcome(restoreResultMsg{projects: 2, done: 2}), npm}}
	want := "✓ Restored 3 projects in 12s · web: npm skipped esbuild's install script (allowScripts); l for logs"
	if got, isErr := b.summary(now, 200); got != want || isErr {
		t.Errorf("summary %q, want %q", got, want)
	}
	if got, _ := b.summary(now, 70); got != "✓ Restored 3 projects in 12s · install scripts skipped; l for logs" {
		t.Errorf("narrow summary %q", got)
	}
	if got, _ := b.summary(now, 60); !strings.HasSuffix(got, "… in 12s · install scripts skipped; l for logs") || style.Width(got) > 60 {
		t.Errorf("narrower summary %q", got)
	}
}

// The status row keeps a project's name as written, names files within the
// workspace by their relative path, and gives platforms of one ecosystem
// only.
func TestStatusTextNamesProjectsAndPlatforms(t *testing.T) {
	msg := lockfilesRefreshedMsg{runs: 1, restores: 1, failed: 1, failedNames: []string{"mix-web " + timedOutText(20*time.Second)}}
	if got := upperFirst(lockfileFailurePart(msg, true)); !strings.HasSuffix(got, ": mix-web") || !strings.Contains(got, "20s") {
		t.Errorf("timed out restore: %q", got)
	}

	root := t.TempDir()
	m := &App{projectDir: root}
	project := filepath.Join(root, "src", "App.csproj")
	err := &projectReadError{Path: project, Err: fmt.Errorf("%s: missing import %s", project, filepath.Join(root, "missing", "Common.props"))}
	if got, want := m.reloadProblem(err), filepath.Join("src", "App.csproj")+": missing import "+filepath.Join("missing", "Common.props"); got != want {
		t.Errorf("reload problem: %q, want %q", got, want)
	}
	if got := m.loadFailedStatus(err, true); !strings.HasPrefix(got, "▲ Cannot read "+filepath.Join("src", "App.csproj")+": missing import") || strings.Contains(got, "Reload") {
		t.Errorf("first load: %q", got)
	}
	if got := m.loadFailedStatus(err, false); !strings.HasPrefix(got, "▲ Reload failed: "+filepath.Join("src", "App.csproj")+": missing import") {
		t.Errorf("reload: %q", got)
	}

	plan := shownUpdatePlan{unusable: 3, platforms: []string{"go 1.21", ">=3.9"}, mixed: true}
	if got := plan.riskText(); strings.Contains(got, "1.21") {
		t.Errorf("mixed platforms: %q", got)
	}
}
