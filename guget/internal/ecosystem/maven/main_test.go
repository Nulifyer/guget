package maven

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// afterTests run once every test has finished.
var afterTests []func()

// TestMain runs the tests with no user configuration in reach: a fake home,
// GRADLE_USER_HOME, and MAVEN_HOME, and no MAVEN_ARGS or ORG_GRADLE_PROJECT_
// variables, so an adapter made with New(Options{}) reads no real
// settings.xml or gradle.properties.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "guget-maven-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	home := filepath.Join(dir, "home")
	for name, value := range map[string]string{
		"HOME": home, "USERPROFILE": home,
		"GRADLE_USER_HOME": filepath.Join(dir, "gradle"),
		"MAVEN_HOME":       filepath.Join(dir, "maven"),
	} {
		os.Setenv(name, value)
	}
	os.Unsetenv("MAVEN_ARGS")
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "ORG_GRADLE_PROJECT_") {
			os.Unsetenv(name)
		}
	}
	code := m.Run()
	for _, f := range afterTests {
		f()
	}
	os.RemoveAll(dir)
	os.Exit(code)
}
