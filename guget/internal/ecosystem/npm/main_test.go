package npm

import (
	"os"
	"testing"
)

// TestMain plans npm for package-lock.json whatever the host has on PATH;
// tests of the Bun fallback replace LookPath themselves.
func TestMain(m *testing.M) {
	LookPath = func(name string) (string, error) { return name, nil }
	os.Exit(m.Run())
}
