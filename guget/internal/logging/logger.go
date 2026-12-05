// Package logging is guget's leveled logger. It writes timestamped lines to
// stdout (trace, debug, info) and stderr (warn, error, fatal), or to one
// writer set with SetOutput, and redacts credentials from every message.
// Level colors are given by the caller through SetStyles, so this package
// does not depend on the TUI.
package logging

import (
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Level int

const (
	LevelNone Level = iota
	LevelError
	LevelWarn
	LevelInfo
	LevelDebug
	LevelTrace
)

// Styles renders the level tag and timestamp of a colored log line. A nil
// function leaves the text plain.
type Styles struct {
	Trace, Debug, Info, Warn, Error, Fatal func(string) string
}

// Config is the logger's settings. It is replaced whole and read
// atomically, because background work (metadata and vulnerability fetches)
// logs while the CLI or TUI changes the level or output.
type Config struct {
	level  Level
	color  bool
	out    io.Writer // nil = os.Stdout / os.Stderr per-level
	err    io.Writer // nil = os.Stderr
	styles Styles
}

var logState atomic.Pointer[Config]

func init() { logState.Store(&Config{level: LevelNone, color: true}) }

// Current returns a copy of the settings, for Restore.
func Current() Config { return *logState.Load() }

// logUpdate applies change to a copy of the settings and stores the copy.
func logUpdate(change func(*Config)) {
	for {
		old := logState.Load()
		next := *old
		change(&next)
		if logState.CompareAndSwap(old, &next) {
			return
		}
	}
}

// Restore puts back settings saved with Current.
func Restore(c Config) { logState.Store(&c) }

var (
	logSecretsMu      sync.RWMutex
	logSecrets        = make(map[string]struct{})
	urlUserInfo       = regexp.MustCompile(`(?i)(https?://)[^/@\s]+@`)
	sensitiveKV       = regexp.MustCompile(`(?i)(password|passwd|token|api[_-]?key|sig)=([^&\s]+)`)
	authorizationLine = regexp.MustCompile(`(?i)(authorization\s*[:=]\s*)[^\r\n]+`)
)

// RegisterSecret makes every later log message hide secret. Values shorter
// than four characters are ignored.
func RegisterSecret(secret string) {
	if len(secret) < 4 {
		return
	}
	logSecretsMu.Lock()
	logSecrets[secret] = struct{}{}
	logSecretsMu.Unlock()
}

// RedactMessage hides URL userinfo, sensitive query values, Authorization
// values and registered secrets in message.
func RedactMessage(message string) string {
	message = urlUserInfo.ReplaceAllString(message, `${1}[REDACTED]@`)
	message = sensitiveKV.ReplaceAllString(message, `${1}=[REDACTED]`)
	message = authorizationLine.ReplaceAllString(message, `${1}[REDACTED]`)
	logSecretsMu.RLock()
	for secret := range logSecrets {
		message = strings.ReplaceAll(message, secret, "[REDACTED]")
	}
	logSecretsMu.RUnlock()
	return message
}

func SetOutput(w io.Writer) { logUpdate(func(c *Config) { c.out, c.err = w, w }) }
func SetLevel(l Level)      { logUpdate(func(c *Config) { c.level = l }) }
func SetColor(f bool)       { logUpdate(func(c *Config) { c.color = f }) }
func SetStyles(s Styles)    { logUpdate(func(c *Config) { c.styles = s }) }
func Enabled(l Level) bool  { return logState.Load().level >= l }

func ParseLevel(levelStr string) Level {
	switch strings.ToLower(levelStr) {
	case "none":
		return LevelNone
	case "error", "err":
		return LevelError
	case "warn", "warning":
		return LevelWarn
	case "info":
		return LevelInfo
	case "debug", "dbg":
		return LevelDebug
	case "trace", "trc":
		return LevelTrace
	default:
		return LevelInfo
	}
}

func logStdOut() io.Writer {
	if out := logState.Load().out; out != nil {
		return out
	}
	return os.Stdout
}

func logStdErr() io.Writer {
	if err := logState.Load().err; err != nil {
		return err
	}
	return os.Stderr
}

// logUseColor returns true only when color is enabled AND output has not been
// redirected. A custom writer (e.g. the TUI log buffer) receives plain text
// so the TUI can apply its own styling.
func logUseColor() bool {
	c := logState.Load()
	return c.color && c.out == nil
}

// logTimestamp returns the local wall-clock time to the millisecond, like
// "22:38:24.123", so a log file can be matched against what the user saw
// and did. Durations are written in the entries that have one.
func logTimestamp() string {
	return time.Now().Format(TimestampLayout)
}

// TimestampLayout is the time.Format layout of a log entry's timestamp.
const TimestampLayout = "15:04:05.000"

// render applies a level style, or returns s unchanged when there is none.
func render(style func(string) string, s string) string {
	if style == nil {
		return s
	}
	return style(s)
}

func Trace(format string, v ...interface{}) {
	if Enabled(LevelTrace) {
		ts := logTimestamp()
		msg := RedactMessage(fmt.Sprintf(format, v...))
		if logUseColor() {
			st := logState.Load().styles.Trace
			fmt.Fprintf(logStdOut(), "%s %s %s\n", render(st, "[TRACE]"), render(st, ts), msg)
		} else {
			fmt.Fprintf(logStdOut(), "[TRACE] %s %s\n", ts, msg)
		}
	}
}

func Debug(format string, v ...interface{}) {
	if Enabled(LevelDebug) {
		ts := logTimestamp()
		msg := RedactMessage(fmt.Sprintf(format, v...))
		if logUseColor() {
			st := logState.Load().styles.Debug
			fmt.Fprintf(logStdOut(), "%s %s %s\n", render(st, "[DEBUG]"), render(st, ts), msg)
		} else {
			fmt.Fprintf(logStdOut(), "[DEBUG] %s %s\n", ts, msg)
		}
	}
}

func Info(format string, v ...interface{}) {
	if Enabled(LevelInfo) {
		ts := logTimestamp()
		msg := RedactMessage(fmt.Sprintf(format, v...))
		if logUseColor() {
			st := logState.Load().styles.Info
			fmt.Fprintf(logStdOut(), "%s %s %s\n", render(st, "[INFO]"), render(st, ts), msg)
		} else {
			fmt.Fprintf(logStdOut(), "[INFO] %s %s\n", ts, msg)
		}
	}
}

func Warn(format string, v ...interface{}) {
	if Enabled(LevelWarn) {
		ts := logTimestamp()
		msg := RedactMessage(fmt.Sprintf(format, v...))
		if logUseColor() {
			st := logState.Load().styles.Warn
			fmt.Fprintf(logStdErr(), "%s %s %s\n", render(st, "[WARN]"), render(st, ts), msg)
		} else {
			fmt.Fprintf(logStdErr(), "[WARN] %s %s\n", ts, msg)
		}
	}
}

func Error(format string, v ...interface{}) {
	if Enabled(LevelError) {
		ts := logTimestamp()
		msg := RedactMessage(fmt.Sprintf(format, v...))
		if logUseColor() {
			st := logState.Load().styles.Error
			fmt.Fprintf(logStdErr(), "%s %s %s\n", render(st, "[ERROR]"), render(st, ts), msg)
		} else {
			fmt.Fprintf(logStdErr(), "[ERROR] %s %s\n", ts, msg)
		}
	}
}

// Fatal always prints to stderr and exits, regardless of the current log level.
func Fatal(format string, v ...interface{}) {
	ts := logTimestamp()
	msg := RedactMessage(fmt.Sprintf(format, v...))
	if logUseColor() {
		st := logState.Load().styles.Fatal
		fmt.Fprintf(logStdErr(), "%s %s %s\n", render(st, "[FATAL]"), render(st, ts), msg)
	} else {
		fmt.Fprintf(logStdErr(), "[FATAL] %s %s\n", ts, msg)
	}
	os.Exit(1)
}

// LevelFilter returns a writer that passes on to w only the entries at
// level or more severe. It reads each entry's level from its tag, such as
// [INFO], which works because the logger writes an entry with one Write
// call and without color to any writer set with SetOutput. A fatal entry
// and text without a tag always pass, as Fatal prints whatever the level. The TUI uses it to show its log panel at info level while a
// --log-file keeps the verbosity setting's level.
func LevelFilter(w io.Writer, level Level) io.Writer {
	return levelFilter{w: w, level: level}
}

type levelFilter struct {
	w     io.Writer
	level Level
}

func (f levelFilter) Write(p []byte) (int, error) {
	if entryLevel(p) > f.level {
		return len(p), nil
	}
	return f.w.Write(p)
}

// entryLevel is the level of a log entry from its tag, or LevelNone for a
// fatal entry and text without a tag.
func entryLevel(p []byte) Level {
	tags := []struct {
		tag   string
		level Level
	}{
		{"[TRACE]", LevelTrace}, {"[DEBUG]", LevelDebug}, {"[INFO]", LevelInfo},
		{"[WARN]", LevelWarn}, {"[ERROR]", LevelError},
	}
	for _, t := range tags {
		if len(p) >= len(t.tag) && string(p[:len(t.tag)]) == t.tag {
			return t.level
		}
	}
	return LevelNone
}
