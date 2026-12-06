package history

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/logging"
)

// fakeClock is a clock the test moves by hand.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time            { return c.t }
func (c *fakeClock) advance(d time.Duration)   { c.t = c.t.Add(d) }
func newClock() *fakeClock                     { return &fakeClock{t: time.Date(2026, 12, 4, 22, 38, 24, 0, time.Local)} }
func rootDir() string                          { return filepath.Join(string(filepath.Separator)+"work", "shop") }
func inRoot(parts ...string) string            { return filepath.Join(append([]string{rootDir()}, parts...)...) }
func plain(v View, f Format, width int) string { return v.Text(f, width) }

// restoreAll is the example from the review: a restore and a lockfile
// update under one R, with one success and two failures.
func restoreAll(clock *fakeClock) *Action {
	a := New("R", "restore all", clock.now)
	a.Hold()
	a.Hold()
	ok := a.StartStep("dotnet restore "+inRoot("src", "Shop.Api", "Shop.Api.csproj"), inRoot("src", "Shop.Api"))
	clock.advance(5 * time.Second)
	ok.End(Succeeded, "", nil)
	failed := a.StartStep("dotnet restore "+inRoot("tests", "Shop.Api.Tests", "Shop.Api.Tests.csproj"), "")
	clock.advance(2 * time.Second)
	failed.End(Failed, "exit 1", []string{inRoot("tests", "Shop.Api.Tests", "Shop.Api.Tests.csproj") + " : error NU1605: Detected package downgrade: Newtonsoft.Json 13.0.1 to 12.0.1"})
	npm := a.StartStep("npm install --package-lock-only", inRoot("src", "client"))
	clock.advance(3 * time.Second)
	npm.End(Failed, "exit 1", []string{"npm error EPERM: operation not permitted, open package-lock.json"})
	clock.advance(4 * time.Second)
	a.Note(logging.LevelError, "Restore failed for 1 of 2 projects")
	if a.Release() {
		panic("the action ended while a job held it")
	}
	a.Release()
	return a
}

func TestActionTextIsAHistoryEntry(t *testing.T) {
	clock := newClock()
	a := restoreAll(clock)
	if a.Running() {
		t.Fatal("the action did not end when its last job released it")
	}
	view := a.View()
	if view.Outcome != Failed {
		t.Fatalf("outcome %v, want failed", view.Outcome)
	}
	got := plain(view, Format{Root: rootDir()}, 80)
	want := strings.Join([]string{
		"22:38:24  R      restore all                                        14s  ✗",
		"   ✓ dotnet restore src/Shop.Api/Shop.Api.csproj                     5s",
		"   ✗ dotnet restore tests/Shop.Api.Tests/Shop.Api.Tests.csproj       2s  exit 1",
		"       tests/Shop.Api.Tests/Shop.Api.Tests.csproj : error NU1605: Detected package downgrade: Newtonsoft.Json 13.0.1 to 12.0.1",
		"   ✗ npm install --package-lock-only   src/client                    3s  exit 1",
		"       npm error EPERM: operation not permitted, open package-lock.json",
		"   ✗ Restore failed for 1 of 2 projects",
	}, "\n")
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	// Without a width the right columns follow the text.
	if first := strings.Split(plain(view, Format{Root: rootDir()}, 0), "\n")[0]; first != "22:38:24  R      restore all  14s  ✗" {
		t.Fatalf("unaligned header %q", first)
	}
}

func TestActionOutcomeAddsUpItsSteps(t *testing.T) {
	for _, tc := range []struct {
		name  string
		steps []Outcome
		want  Outcome
	}{
		{"all succeeded", []Outcome{Succeeded, Succeeded}, Succeeded},
		{"none", nil, Succeeded},
		{"a failure wins over a stop", []Outcome{Stopped, Failed}, Failed},
		{"a timeout wins over a stop", []Outcome{Stopped, TimedOut}, TimedOut},
		{"stopped", []Outcome{Succeeded, Stopped}, Stopped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := New("r", "restore", newClock().now)
			for _, o := range tc.steps {
				a.StartStep("x", "").End(o, "", nil)
			}
			a.Finish(Running)
			if got := a.View().Outcome; got != tc.want {
				t.Fatalf("outcome %v, want %v", got, tc.want)
			}
		})
	}
	a := New("", "update", newClock().now)
	a.Finish(Stopped)
	a.Finish(Succeeded)
	if a.View().Outcome != Stopped {
		t.Fatal("a second Finish changed the outcome")
	}
	if a.View().Rows(Format{})[0].Lead[2].Text != "·" {
		t.Fatal("an action without a key has no placeholder")
	}
}

func TestRunningRowsSayWhatRunsAndHowLongItIsSilent(t *testing.T) {
	clock := newClock()
	a := New("R", "restore all", clock.now)
	done := a.StartStep("dotnet restore Shop.Api.csproj", "")
	clock.advance(time.Second)
	done.End(Succeeded, "", nil)
	npm := a.StartStep("npm install --package-lock-only --ignore-scripts --no-audit --no-fund", inRoot("src", "client"))
	clock.advance(3 * time.Second)
	f := Format{Root: rootDir(), Now: clock.t}
	rows := PlainRows(a.View().RunningRows(f), 0)
	if len(rows) != 1 || rows[0] != "RUNNING  3s  npm install --package-lock-only --ignore-scripts --no-audit --no-fund   (src/client)" {
		t.Fatalf("rows %q", rows)
	}
	clock.advance(19 * time.Second)
	f.Now = clock.t
	rows = PlainRows(a.View().RunningRows(f), 0)
	if rows[0] != "RUNNING  22s  npm install --package-lock-only --ignore-scripts --no-audit --no-fund   (src/client)  no output for 22s" {
		t.Fatalf("silent row %q", rows[0])
	}
	npm.Output()
	clock.advance(2 * time.Second)
	f.Now = clock.t
	if rows = PlainRows(a.View().RunningRows(f), 0); strings.Contains(rows[0], "no output") {
		t.Fatalf("a command that just wrote is called silent: %q", rows[0])
	}
	// The running entry's header shows the time so far.
	if header := PlainRows(a.View().Rows(f), 0)[0]; header != "22:38:24  R      restore all  25s  …" {
		t.Fatalf("running header %q", header)
	}
	npm.End(Succeeded, "", nil)
	// Between commands the block names the action.
	if rows = PlainRows(a.View().RunningRows(f), 0); len(rows) != 1 || rows[0] != "RUNNING  25s  R  restore all" {
		t.Fatalf("between commands %q", rows)
	}
	a.Finish(Running)
	if rows := a.View().RunningRows(f); rows != nil {
		t.Fatalf("an ended action is still running: %v", rows)
	}
}

// A settled action is an expected state its note explains: the failed
// probe keeps its exit status, not its output, and the entry is not an
// error.
func TestSettledActionDropsTheFailedOutputAndSucceeds(t *testing.T) {
	clock := newClock()
	a := New("T", "dependency tree Shop.Api.csproj", clock.now)
	a.Hold()
	a.StartStep("dotnet --version", "").End(Succeeded, "", nil)
	clock.advance(time.Second)
	a.StartStep("dotnet package list", "").End(Failed, "exit 1", []string{"{", `  "version": 1,`, "}"})
	a.Note(logging.LevelInfo, "Shop.Api.csproj is not restored: obj/project.assets.json does not exist")
	a.Settle()
	if !a.Release() {
		t.Fatal("the settled action did not end with its last job")
	}
	view := a.View()
	if view.Outcome != Succeeded || view.Outcome.Level() != logging.LevelInfo {
		t.Fatalf("outcome %v", view.Outcome)
	}
	got := plain(view, Format{}, 80)
	want := strings.Join([]string{
		"22:38:24  T      dependency tree Shop.Api.csproj                     1s  ✓",
		"   ✓ dotnet --version                                               0ms",
		"   ✗ dotnet package list                                            0ms  exit 1",
		"   · Shop.Api.csproj is not restored: obj/project.assets.json does not exist",
	}, "\n")
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

func TestNilActionAndStepDoNothing(t *testing.T) {
	var a *Action
	step := a.StartStep("x", "")
	step.Output()
	step.End(Failed, "exit 1", nil)
	a.Note(logging.LevelInfo, "x")
	a.Hold()
	a.Release()
	a.Finish(Failed)
	if a.Running() || a.Version() != 0 || FromContext(context.Background()) != nil {
		t.Fatal("nil action is not inert")
	}
}

func TestActionRedactsWhatItRecords(t *testing.T) {
	a := New("r", "restore", newClock().now)
	step := a.StartStep("tool --url https://user:hunter22@feed.example/v3", "")
	step.End(Failed, "exit 1", []string{"token=hunter22"})
	a.Note(logging.LevelWarn, "password=hunter22")
	text := a.View().Text(Format{}, 0)
	if strings.Contains(text, "hunter22") {
		t.Fatalf("secret in the history:\n%s", text)
	}
	if !strings.Contains(text, "▲ password=[REDACTED]") {
		t.Fatalf("warn note:\n%s", text)
	}
}

func TestInfofNotesOnTheContextAction(t *testing.T) {
	a := New("r", "restore", newClock().now)
	Infof(WithAction(context.Background(), a), "restoring %s: %s", "App.csproj", "Directory.Packages.props changed")
	rows := PlainRows(a.View().Rows(Format{}), 0)
	if len(rows) != 2 || rows[1] != "   · restoring App.csproj: Directory.Packages.props changed" {
		t.Fatalf("rows %q", rows)
	}
	version := a.Version()
	a.Note(logging.LevelInfo, "  ")
	if a.Version() != version {
		t.Fatal("an empty note changed the action")
	}
}

// Paths below a Windows workspace are written with "/", as the steps'
// folders are, so one log never mixes the two separators.
func TestRelativePathsUseForwardSlashes(t *testing.T) {
	f := Format{Root: `C:\work\shop`}
	for in, want := range map[string]string{
		`dotnet restore C:\work\shop\src\Api\Api.csproj`:                "dotnet restore src/Api/Api.csproj",
		`C:\work\shop\web\package-lock.json changed`:                    "web/package-lock.json changed",
		`error at "C:\work\shop\web\package.json", line 2`:              `error at "web/package.json", line 2`,
		`npm error path C:\work\shop\web\node_modules\x (C:\other\y\z)`: `npm error path web/node_modules/x (C:\other\y\z)`,
		`/home/u/shop/web/package.json stays when the root is another`:  `/home/u/shop/web/package.json stays when the root is another`,
	} {
		if got := f.rel(in); got != want {
			t.Errorf("rel(%q) = %q, want %q", in, got, want)
		}
	}
}

// A log file written as things happen gets a line when the action starts
// and one when each step starts, then the ended action stamped with its
// end, so its lines are in time order.
func TestStartRowsAndEndRowsAreStampedWhenTheyHappen(t *testing.T) {
	clock := newClock()
	f := Format{Root: rootDir()}
	a := New("R", "restore all", clock.now)
	var started []Step
	a.OnStepStart(func(s Step) { started = append(started, s) })
	clock.advance(1500 * time.Millisecond)
	a.StartStep("npm install --package-lock-only", inRoot("src", "client"))
	if len(started) != 1 || started[0].Command != "npm install --package-lock-only" {
		t.Fatalf("OnStepStart saw %+v", started)
	}
	v := a.View()
	rows := PlainRows([]Row{v.StartRow(f, nil), v.StartRow(f, &started[0])}, 0)
	if want := "22:38:24.000  R      restore all  started"; rows[0] != want {
		t.Errorf("start row %q, want %q", rows[0], want)
	}
	if want := "22:38:25.500  R        npm install --package-lock-only   src/client  started"; rows[1] != want {
		t.Errorf("step start row %q, want %q", rows[1], want)
	}
	clock.advance(time.Minute)
	a.Finish(Stopped)
	end := PlainRows(a.View().EndRows(f), 0)[0]
	if want := "22:39:25.500  R      restore all  1m01s  ■"; end != want {
		t.Errorf("end row %q, want %q", end, want)
	}
}
