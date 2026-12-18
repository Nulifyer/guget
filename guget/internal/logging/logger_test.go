package logging

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestLoggingRedactsCredentialsAndSensitiveQueryValues(t *testing.T) {
	var output bytes.Buffer
	oldLog := Current()
	t.Cleanup(func() { Restore(oldLog) })
	SetOutput(&output)
	SetLevel(LevelTrace)
	SetColor(false)
	RegisterSecret("super-secret-value")

	Error("request https://user:pass@example.test/index.json?token=abc123 failed: %s", "super-secret-value")
	got := output.String()
	for _, secret := range []string{"user:pass", "abc123", "super-secret-value"} {
		if strings.Contains(got, secret) {
			t.Fatalf("log leaked %q: %s", secret, got)
		}
	}
	if !strings.Contains(got, "user:***@") || !strings.Contains(got, "token=*** failed: ***") {
		t.Fatalf("log did not show redaction marker: %s", got)
	}
}

func TestLevelFilterPassesEntriesAtOrAboveItsLevel(t *testing.T) {
	saved := Current()
	defer Restore(saved)
	var all, filtered strings.Builder
	SetOutput(io.MultiWriter(&all, LevelFilter(&filtered, LevelWarn)))
	SetLevel(LevelDebug)
	Debug("d")
	Info("i")
	Warn("w")
	Error("e")
	if got := all.String(); !strings.Contains(got, "[DEBUG]") || !strings.Contains(got, "[INFO]") {
		t.Fatalf("unfiltered output %q", got)
	}
	got := filtered.String()
	if strings.Contains(got, "[DEBUG]") || strings.Contains(got, "[INFO]") || !strings.Contains(got, "[WARN]") || !strings.Contains(got, "[ERROR]") {
		t.Fatalf("filtered output %q", got)
	}
	var none strings.Builder
	LevelFilter(&none, LevelNone).Write([]byte("[ERROR] x\n"))
	LevelFilter(&none, LevelNone).Write([]byte("[FATAL] y\n"))
	LevelFilter(&none, LevelNone).Write([]byte("plain text\n"))
	if none.String() != "[FATAL] y\nplain text\n" {
		t.Fatalf("LevelNone passed %q", none.String())
	}
}
