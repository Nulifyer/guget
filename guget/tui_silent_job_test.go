package main

import (
	"strings"
	"testing"
	"time"

	spinner "github.com/nulifyer/guget/internal/ui/spinner"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// A command that writes nothing says so on the running line after 30
// seconds, with the time limit and the sources guget's own lookups found
// unreachable, and the log says it still runs after 60.
func TestSilentCommandSaysWhyItMayHang(t *testing.T) {
	m, _, manifest := newActionTestApp(t, "")
	clock := &fakeClock{}
	m.clock = clock.now
	m.toolTimeout = 0 // the default limit, 10m
	job, ctx, _ := m.startToolJob("restore", 1, "dotnet restore", "App.csproj")
	job.manifests = map[string][]string{"App.csproj": {manifest}}
	m.restoreJob, m.ctx.Restoring = job, true
	_ = ctx

	clock.advance(20 * time.Second)
	job.lastOutput.Store(clock.now().UnixNano()) // the tool wrote a line at 20s
	clock.advance(25 * time.Second)
	if row := statusRow(m); strings.Contains(row, "no output") || !strings.Contains(row, "45s of 10m") {
		t.Fatalf("25s after its last line, the row says %q; want the limit, no silence", row)
	}

	clock.advance(10 * time.Second)
	if row := statusRow(m); !strings.Contains(row, "55s of 10m") || !strings.Contains(row, "no output for 35s") || strings.Contains(row, "either") {
		t.Fatalf("row %q; want the limit and the silence, no source", row)
	}

	// guget's own lookups to the project's source got no answer.
	p := m.eco.projects[0]
	p.assessments[0].Err = "127.0.0.1: no answer within 30s"
	row := statusRow(m)
	if !strings.Contains(row, "has not answered guget either") {
		t.Fatalf("row %q does not connect the silence to the unreachable source", row)
	}
	m.HandleEvent(spinner.TickMsg{})
	if log := m.logPlainText(); !strings.Contains(log, "dotnet restore (App.csproj) has written nothing for 35s;") || !strings.Contains(log, "has not answered guget either") {
		t.Fatalf("the log does not name the source:\n%s", log)
	}
	if log := m.logPlainText(); strings.Contains(log, "still running") {
		t.Fatalf("still running logged before 60s:\n%s", log)
	}

	clock.advance(30 * time.Second)
	m.HandleEvent(spinner.TickMsg{})
	m.HandleEvent(spinner.TickMsg{})
	log := m.logPlainText()
	if n := strings.Count(log, "is still running and has written nothing for 1m05s; it is stopped at 10m (tool-timeout setting), or esc stops it now"); n != 1 {
		t.Fatalf("%d still-running lines, want 1:\n%s", n, log)
	}
	if n := strings.Count(log, "has not answered guget either"); n != 1 {
		t.Fatalf("%d source lines, want 1:\n%s", n, log)
	}

	// The next command starts its own count.
	m.handleToolStep(toolStepMsg{job: job.id, step: 2, command: "dotnet restore", target: "App.csproj"})
	if row := statusRow(m); strings.Contains(row, "no output") {
		t.Fatalf("a new command is silent at once: %q", row)
	}
}

// Narrow rows drop the limit, then the lockfile's folder and path, before
// the command and the silence.
func TestSilentCommandLineFitsNarrowRows(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	clock := &fakeClock{}
	m.clock = clock.now
	job, _, _ := m.startToolJob("update", 1, "npm install --package-lock-only --ignore-scripts", "web/package-lock.json")
	m.refreshJob, m.eco.refreshing = job, 1
	clock.advance(2 * time.Minute)
	for _, width := range []int{70, 80, 100, 140} {
		line := m.toolJobStatus(width - 4)
		if w := text.StringWidth(text.Strip(line)); w > width-4 {
			t.Errorf("%d columns: %d cells: %q", width, w, text.Strip(line))
		}
		if !strings.Contains(text.Strip(line), "no output for 2m") {
			t.Errorf("%d columns: no silence in %q", width, text.Strip(line))
		}
		// The command says more than the lockfile's path; the path goes
		// first.
		if !strings.Contains(text.Strip(line), "npm install") {
			t.Errorf("%d columns: no command in %q", width, text.Strip(line))
		}
	}
	if line := text.Strip(m.toolJobStatus(136)); !strings.Contains(line, "2m of 10m") || !strings.Contains(line, "npm install") {
		t.Errorf("wide row %q lacks the limit or the command", line)
	}
	// Another job's long result gives way before the stop key does: a
	// silent command is when esc matters.
	m.setStatus("✗ dotnet restore failed for 2 of 2 projects: Shop.Api.csproj, Shop.Api.Tests.csproj", true)
	for _, width := range []int{70, 80, 100, 140} {
		line := text.Strip(m.toolJobStatus(width - 4))
		if w := text.StringWidth(line); w > width-4 {
			t.Errorf("%d columns with a result: %d cells: %q", width, w, line)
		}
		if !strings.Contains(line, "esc stop") && !strings.Contains(line, "esc to stop") {
			t.Errorf("%d columns with a result: no stop key in %q", width, line)
		}
		if !strings.Contains(line, "no output for 2m") {
			t.Errorf("%d columns with a result: no silence in %q", width, line)
		}
	}
}
