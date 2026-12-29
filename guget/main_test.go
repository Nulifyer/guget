//go:build !integration

package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/npm"
)

// TestMain isolates unit tests from the host's NuGet user and machine
// configuration. User-level credentials, disabled sources, and mappings apply
// even beneath a repository <clear/>, so host settings would leak into tests.
// The isolated user config matches the one dotnet creates on first use.
// Guget's own settings file and variables are isolated the same way.
// Integration builds keep the real environment because they restore packages.
// isolatedEnv names the isolated folder to the processes a test starts.
const isolatedEnv = "GUGET_TEST_ISOLATED"

func TestMain(m *testing.M) {
	os.Exit(runIsolated(m))
}

// refusePublicHosts makes a request to any host but this machine fail before
// it leaves: every registry and advisory source of a unit test is a fake on
// localhost. Each HTTP client clones or uses http.DefaultTransport.
func refusePublicHosts() {
	transport := http.DefaultTransport.(*http.Transport)
	dial := transport.DialContext
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, _ := net.SplitHostPort(addr)
		if ip := net.ParseIP(host); host != "localhost" && !ip.IsLoopback() {
			return nil, fmt.Errorf("unit tests reach localhost only, not %s", addr)
		}
		return dial(ctx, network, addr)
	}
}

func runIsolated(m *testing.M) int {
	refusePublicHosts()
	// A test binary a test runs again (a helper process, which may end in
	// os.Exit) inherits the isolated environment: it makes no folder of its
	// own, which nothing would remove.
	if os.Getenv(isolatedEnv) != "" {
		npm.LookPath = func(name string) (string, error) { return name, nil }
		return m.Run()
	}
	dir, err := os.MkdirTemp("", "guget-nuget-env-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(dir)
	if err := os.Setenv(isolatedEnv, dir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	// Under the race detector each process sleeps a second as it ends. The
	// fake tools tests start are this binary; the sleep of this process stays.
	if err := os.Setenv("GORACE", strings.TrimSpace(os.Getenv("GORACE")+" atexit_sleep_ms=0")); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	home := filepath.Join(dir, "home")
	userConfig := filepath.Join(home, ".nuget", "NuGet", "NuGet.Config")
	if err := os.MkdirAll(filepath.Dir(userConfig), 0o755); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defaultConfig := `<?xml version="1.0" encoding="utf-8"?><configuration><packageSources><add key="nuget.org" value="https://api.nuget.org/v3/index.json" protocolVersion="3" /></packageSources></configuration>`
	if err := os.WriteFile(userConfig, []byte(defaultConfig), 0o600); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	for name, value := range map[string]string{
		"DOTNET_CLI_HOME":               home,
		"APPDATA":                       filepath.Join(home, ".nuget"),
		"NUGET_COMMON_APPLICATION_DATA": filepath.Join(dir, "machine"),
		"ProgramFiles(x86)":             filepath.Join(dir, "machine"),
	} {
		if err := os.Setenv(name, value); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	if err := isolateGugetSettings(dir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := isolateDotnet(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	// Plans name npm for package-lock.json whatever the host has on PATH.
	npm.LookPath = func(name string) (string, error) { return name, nil }
	return m.Run()
}
