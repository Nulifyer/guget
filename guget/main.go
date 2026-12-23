package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/timing"
	"github.com/nulifyer/guget/internal/toolrun"
	ui "github.com/nulifyer/guget/internal/ui"
)

var version = "dev"

func versionString() string {
	return "guget " + version
}

type logBuffer struct {
	// mirror receives the entries written before the TUI starts, so a
	// fatal error is visible; nil is stderr.
	mirror     io.Writer
	mu         sync.Mutex
	lines      []string
	send       func(ui.Event)
	pending    []string
	forwarding bool
}

func (b *logBuffer) Write(p []byte) (int, error) {
	line := strings.TrimRight(string(p), "\n\r")
	if line == "" {
		return len(p), nil
	}
	b.mu.Lock()
	b.lines = appendLogLine(b.lines, line)
	send := b.send
	if send != nil {
		b.pending = appendLogLine(b.pending, line)
		if !b.forwarding {
			b.forwarding = true
			go b.forward()
		}
	}
	b.mu.Unlock()
	if send == nil {
		// Before the TUI starts, mirror to stderr so fatal errors are visible.
		mirror := b.mirror
		if mirror == nil {
			mirror = os.Stderr
		}
		fmt.Fprintln(mirror, line)
	}
	return len(p), nil
}

// One forwarder drains ordered batches. Logging on the event loop never waits
// for Program.Send, and a slow UI cannot create one blocked goroutine per line.
func (b *logBuffer) forward() {
	for {
		b.mu.Lock()
		if len(b.pending) == 0 {
			b.forwarding = false
			b.mu.Unlock()
			return
		}
		lines, send := b.pending, b.send
		b.pending = nil
		b.mu.Unlock()
		send(logBatchMsg{lines: lines})
	}
}

// startupMirrorLevel is what reaches the terminal before the TUI starts:
// warnings and errors, unless the verbosity asks for fewer. Anything
// printed then stays in the terminal after guget quits, below the TUI's
// screen; the log panel has the rest.
func startupMirrorLevel(verbosity logging.Level) logging.Level {
	return min(verbosity, logging.LevelWarn)
}

// setTUILogOutput sends the logger's entries to the log panel's buffer
// and, when file is not nil, to the log file, both at info level or the
// verbosity when it is more verbose. It returns the writer the TUI writes
// ended actions to the file with, or nil without a file.
func setTUILogOutput(verbosity logging.Level, buf *logBuffer, file io.Writer) io.Writer {
	level := max(verbosity, logging.LevelInfo)
	logging.SetLevel(level)
	if file == nil {
		logging.SetOutput(buf)
		return nil
	}
	locked := &lockedWriter{w: file}
	logging.SetOutput(io.MultiWriter(buf, logging.LevelFilter(locked, level)))
	return locked
}

// lockedWriter serializes writes to w: the logger writes from any
// goroutine and the TUI writes ended actions from its event loop.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func (b *logBuffer) Lines() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	cp := make([]string, len(b.lines))
	copy(cp, b.lines)
	return cp
}

const (
	Flag_NoColor        = "no-color"
	Flag_Verbosity      = "verbosity"
	Flag_ProjectDir     = "project"
	Flag_Version        = "version"
	Flag_LogFile        = "log-file"
	Flag_Theme          = "theme"
	Flag_SortBy         = "sort-by"
	Flag_NoMouse        = "no-mouse"
	Flag_NoUpdateCheck  = "no-update-check"
	Flag_IncludeIgnored = includeIgnoredFlag
	Flag_Select         = "select"
)

type BuiltFlags struct {
	NoColor       bool
	Verbosity     string
	ProjectDir    string
	Version       bool
	LogFile       string
	Theme         string
	SortBy        string
	NoMouse       bool
	NoUpdateCheck bool
	// IncludeIgnored searches paths excluded by .gitignore rules.
	IncludeIgnored bool
	// Select is the manifest of the project to select once the workspace
	// loads, so an editor can open a workspace member at its workspace root.
	Select string
	// UpdateTarget is the update-target setting; it has no TUI flag.
	UpdateTarget string
	// ToolTimeout is the tool-timeout setting: the time limit of each
	// restore or lockfile command. Zero is toolrun.DefaultTimeout and a
	// negative value means no limit.
	ToolTimeout time.Duration
}

func BuildFlags(flags map[string]IParsedFlag) BuiltFlags {
	return BuiltFlags{
		NoColor:        GetFlag[bool](flags, Flag_NoColor),
		Verbosity:      GetFlag[string](flags, Flag_Verbosity),
		ProjectDir:     GetFlag[string](flags, Flag_ProjectDir),
		Version:        GetFlag[bool](flags, Flag_Version),
		LogFile:        GetFlag[string](flags, Flag_LogFile),
		Theme:          GetFlag[string](flags, Flag_Theme),
		SortBy:         GetFlag[string](flags, Flag_SortBy),
		NoMouse:        GetFlag[bool](flags, Flag_NoMouse),
		NoUpdateCheck:  GetFlag[bool](flags, Flag_NoUpdateCheck),
		IncludeIgnored: GetFlag[bool](flags, Flag_IncludeIgnored),
		Select:         GetFlag[string](flags, Flag_Select),
	}
}

// registerCLIFlags registers the TUI flags. Settings supply the defaults, so
// an explicit flag overrides the environment and the settings file.
func registerCLIFlags(settings Settings) {
	RegisterFlag(Flag[bool]{
		Name:        Flag_IncludeIgnored,
		Aliases:     []string{"--" + includeIgnoredFlag},
		Default:     Optional(false),
		Description: "Also search directories excluded by .gitignore (bin, obj, and other build output stay excluded)",
	})
	RegisterFlag(Flag[bool]{
		Name:        Flag_NoUpdateCheck,
		Aliases:     []string{"--no-update-check"},
		Default:     Optional(!settings.UpdateCheck),
		Description: "Disable TUI checks for new Guget releases",
	})
	RegisterFlag(Flag[bool]{
		Name:        Flag_Version,
		Aliases:     []string{"-V", "--version"},
		Default:     Optional(false),
		Description: "Print the version and exit",
	})
	RegisterFlag(Flag[bool]{
		Name:        Flag_NoColor,
		Aliases:     []string{"-nc", "--no-color"},
		Default:     Optional(!settings.Color),
		Description: "Disable colored output in the terminal",
	})
	RegisterFlag(Flag[bool]{
		Name:        Flag_NoMouse,
		Aliases:     []string{"-nm", "--no-mouse"},
		Default:     Optional(!settings.Mouse),
		Description: "Disable mouse navigation in the TUI",
	})
	RegisterFlag(Flag[string]{
		Name:           Flag_Verbosity,
		Aliases:        []string{"-v", "--verbose"},
		ValueName:      "LEVEL",
		Default:        Optional(settings.Verbosity),
		Description:    "Set the logging verbosity level",
		ExpectedValues: []string{"", "none", "error", "err", "warn", "warning", "info", "debug", "dbg", "trace", "trc"},
	})
	RegisterFlag(Flag[string]{
		Name:      Flag_ProjectDir,
		Aliases:   []string{"-p", "--project"},
		ValueName: "DIR",
		DefaultFunc: func() string {
			dir, err := os.Getwd()
			if err != nil {
				logging.Fatal("Couldn't get current working directory")
			}
			return dir
		},
		Description: "Set the target project directory (defaults to current working directory)",
	})
	RegisterFlag(Flag[string]{
		Name:        Flag_Select,
		Aliases:     []string{"--select"},
		ValueName:   "MANIFEST",
		Default:     Optional(""),
		Description: "Select the project with this manifest (such as a workspace member's package.json) once the workspace loads",
	})
	RegisterFlag(Flag[string]{
		Name:        Flag_LogFile,
		Aliases:     []string{"-lf", "--log-file"},
		ValueName:   "FILE",
		Default:     Optional(""),
		Description: "Write all log output to this file (in addition to the TUI log panel)",
	})
	RegisterFlag(Flag[string]{
		Name:           Flag_Theme,
		Aliases:        []string{"-t", "--theme"},
		ValueName:      "THEME",
		Default:        Optional(settings.Theme),
		Description:    "Color theme",
		ExpectedValues: validThemeNames,
	})
	RegisterFlag(Flag[string]{
		Name:        Flag_SortBy,
		Aliases:     []string{"-o", "--sort-by"},
		ValueName:   "SORT",
		Default:     Optional(settings.Sort),
		Description: "Initial sort order (status, name, source, requested, available) with optional :asc or :desc",
		Parser:      parseSortBy,
	})
}

// parseSortBy validates a --sort-by value or sort setting.
func parseSortBy(s string) (string, error) {
	name, dir, _ := strings.Cut(s, ":")
	switch strings.ToLower(name) {
	case "", "status", "name", "source", "requested", "current", "available":
		switch dir {
		case "", "asc", "desc":
			return s, nil
		default:
			return "", fmt.Errorf("invalid sort dir: %s", dir)
		}
	default:
		return "", fmt.Errorf("invalid sort mode: %s", name)
	}
}

// initCLI registers CLI flags, parses os.Args, and returns the resolved flag values.
// Named initCLI (not Init) to avoid confusion with App.Init() in the same package.
func initCLI(settings Settings) BuiltFlags {
	rebuildStyles()
	// The configured verbosity applies while flags parse; --verbose replaces it.
	logging.SetLevel(logging.ParseLevel(settings.Verbosity))

	registerCLIFlags(settings)
	usageEpilogue = tuiUsageEpilogue
	usageSettings = settings
	parsedFlags, _ := ParseFlags()
	builtFlags := BuildFlags(parsedFlags)
	builtFlags.UpdateTarget = settings.UpdateTarget
	builtFlags.ToolTimeout = settings.ToolTimeout

	logging.SetLevel(logging.ParseLevel(builtFlags.Verbosity))
	logging.SetColor(!builtFlags.NoColor)

	return builtFlags
}

func main() {
	stopProfiling := startProfiling()
	if len(os.Args) > 1 {
		first := os.Args[1]
		if first == "--version" || first == "-V" {
			os.Exit(int(dispatchCLI(context.Background(), []string{"version"}, os.Stdin, os.Stdout, os.Stderr)))
		}
		// A verb, possibly after global flags such as --project, runs the CLI.
		if routed, ok := routeCLIArgs(os.Args[1:]); ok {
			ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
			code := dispatchCLI(ctx, routed, os.Stdin, os.Stdout, os.Stderr)
			cancel()
			stopProfiling()
			os.Exit(int(code))
		}
		if !strings.HasPrefix(first, "-") {
			if info, err := os.Stat(first); err == nil && info.IsDir() {
				os.Args = append([]string{os.Args[0], "--project", first}, os.Args[2:]...)
			} else {
				os.Exit(int(dispatchCLI(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr)))
			}
		}
	}
	tuiCtx, stopTUI := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stopTUI()
	tuiSpan := timing.Begin(timing.Command, "tui", "")

	settings := effectiveSettings()
	setEnabledEcosystems(settings.Ecosystems)
	builtFlags := initCLI(settings)
	initTheme(builtFlags.Theme, builtFlags.NoColor)

	if builtFlags.Version {
		fmt.Println(versionString())
		os.Exit(0)
	}

	// Capture all startup logs for the TUI log panel. The panel is the
	// session's history of actions, so it records info entries whatever the
	// verbosity; a more verbose setting adds debug and trace entries.
	// --log-file gets the same history, so a log someone asks for holds what
	// the panel showed.
	verbosity := logging.ParseLevel(builtFlags.Verbosity)
	buf := &logBuffer{mirror: logging.LevelFilter(os.Stderr, startupMirrorLevel(verbosity))}
	var logFile io.Writer
	if builtFlags.LogFile != "" {
		f, err := os.Create(builtFlags.LogFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to open log file %q: %v\n", builtFlags.LogFile, err)
			os.Exit(1)
		}
		defer f.Close()
		logFile = f
	}
	logFile = setTUILogOutput(verbosity, buf, logFile)
	for _, warning := range settings.Values.Warnings {
		logging.Warn("settings: %s", warning)
	}

	fullProjectPath, err := filepath.Abs(builtFlags.ProjectDir)
	if err != nil {
		logging.Fatal("Couldn't get absolute path for project directory: %v", err)
	}
	logging.Info("Starting guget with project directory: %s", fullProjectPath)

	m := NewApp(fullProjectPath, &workspaceSnapshot{}, buf.Lines(), builtFlags)
	m.logFile = logFile
	var root ui.Component = m
	if builtFlags.Select != "" {
		manifest, err := filepath.Abs(builtFlags.Select)
		if err != nil {
			logging.Fatal("Couldn't get absolute path for --select: %v", err)
		}
		root = withStartupSelection(m, manifest)
	}
	p := ui.NewRuntime(tuiCtx, root)
	if strings.EqualFold(builtFlags.Theme, "auto") && !builtFlags.NoColor {
		p.AskBackground()
	}
	// The runtime's context ends when the user quits: every tool guget
	// started is stopped then, quickly, and keeps the tool-timeout limit
	// until then.
	m.lifecycle = toolrun.WithQuit(toolrun.WithLimit(p.Context(), builtFlags.ToolTimeout), p.Context())

	// Wire up live log forwarding to the TUI now that the program exists.
	buf.mu.Lock()
	buf.send = p.Send
	buf.mu.Unlock()
	m.SetSender(p.Send)
	m.watchInputs = &workspaceWatchInputs{}
	m.requestReload(reloadRequestedMsg{reason: "initial load"})
	stopWatcher := watchWorkspaceFiles(fullProjectPath, m.scanOptions, p.Send, m.watchInputs)
	defer stopWatcher()

	err = p.Run()
	tuiSpan.End()
	stopProfiling()
	m.FlushHistory()
	if err != nil {
		fmt.Fprintf(os.Stderr, "TUI error: %v\n", err)
		os.Exit(1)
	}
}
