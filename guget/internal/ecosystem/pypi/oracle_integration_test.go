//go:build integration

package pypi

// Oracle tests: each runs a real Python tool (uv, pip, Poetry) against a
// package index served from httptest, and checks that guget decides and
// writes what the tool does. Nothing reaches the network: every tool's
// cache, configuration, and home live in the test's temporary directory,
// and uv may not download a Python. A test skips when its tool is missing.
//
// Run with: go test -tags=integration ./internal/ecosystem/pypi/

import (
	"bytes"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// oracleIndex is the package set every oracle test serves.
func oracleIndex(t *testing.T) *wheelIndex {
	return newWheelIndex(t, map[string][]release{
		"requests": {
			{version: "2.30.0"},
			{version: "2.31.0", requires: []string{"idna>=2.5", "urllib3<3,>=1.21.1", `PySocks!=1.5.7,>=1.5.6; extra == "socks"`}},
			{version: "2.32.0", requires: []string{"idna>=2.5", "urllib3<3,>=1.21.1", `PySocks!=1.5.7,>=1.5.6; extra == "socks"`}},
			{version: "2.32.1", yanked: "broken", requires: []string{"idna>=2.5"}},
			{version: "3.0.0b1"},
		},
		"idna":           {{version: "3.6"}, {version: "3.7"}},
		"urllib3":        {{version: "1.26.0"}, {version: "2.2.1"}},
		"PySocks":        {{version: "1.7.1"}},
		"Flask":          {{version: "2.3.0", requires: []string{"Werkzeug>=2.3"}}, {version: "3.0.0", requires: []string{"Werkzeug>=3.0"}}},
		"Werkzeug":       {{version: "2.3.0"}, {version: "3.0.1"}},
		"rich":           {{version: "13.0.0"}, {version: "13.7.1"}},
		"zope.interface": {{version: "6.0"}},
		"pytest":         {{version: "8.0.0"}, {version: "8.1.1"}},
		"ruff":           {{version: "0.4.0"}, {version: "0.4.10"}},
		"black":          {{version: "24.1.0"}},
		"anyio":          {{version: "4.3.0"}},
		"zero":           {{version: "0.0.3"}},
		"onlypre":        {{version: "1.0b1"}, {version: "1.0b2"}},
		"mixedpre":       {{version: "0.9"}, {version: "2.0b1"}},
	})
}

// tool finds a program or skips the test.
func tool(t *testing.T, name string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		t.Skipf("%s is not installed", name)
	}
	return path
}

// toolEnv is an environment that keeps uv, pip, and Poetry inside home and
// pointed at index alone.
func toolEnv(t *testing.T, home, index string) []string {
	python := tool(t, "python3")
	// virtualenv (under Poetry) leaves read-only files in its app data,
	// which TempDir's cleanup could not remove. This runs before it.
	t.Cleanup(func() {
		filepath.WalkDir(home, func(path string, d os.DirEntry, err error) error {
			if err == nil {
				os.Chmod(path, 0o755)
			}
			return nil
		})
	})
	// The user-level uv.toml, so that project settings still apply (a
	// --config-file would replace them).
	uvConfig := filepath.Join(home, ".config", "uv", "uv.toml")
	writeFile(t, uvConfig, "[[index]]\nurl = \""+index+"\"\ndefault = true\n")
	env := []string{
		"HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, ".config"), "XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
		"XDG_DATA_HOME=" + filepath.Join(home, ".local", "share"),
		"PATH=" + os.Getenv("PATH"),
		"UV_CACHE_DIR=" + filepath.Join(home, "uv-cache"), "UV_PYTHON=" + python, "UV_PYTHON_DOWNLOADS=never",
		"UV_NO_PROGRESS=1",
		"PIP_CONFIG_FILE=" + os.DevNull, "PIP_CACHE_DIR=" + filepath.Join(home, "pip-cache"), "PIP_DISABLE_PIP_VERSION_CHECK=1",
		"POETRY_CACHE_DIR=" + filepath.Join(home, "poetry-cache"), "POETRY_CONFIG_DIR=" + filepath.Join(home, "poetry-config"),
		"POETRY_DATA_DIR=" + filepath.Join(home, "poetry-data"), "POETRY_VIRTUALENVS_IN_PROJECT=true",
		"POETRY_NO_INTERACTION=1", "POETRY_KEYRING_ENABLED=false", "PYTHON_KEYRING_BACKEND=keyring.backends.null.Keyring",
	}
	return env
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// run runs argv in dir and fails the test when it fails.
func run(t *testing.T, env []string, dir string, argv ...string) string {
	t.Helper()
	out, err := runErr(env, dir, argv...)
	if err != nil {
		t.Fatalf("%s: %v\n%s", strings.Join(argv, " "), err, out)
	}
	return out
}

func runErr(env []string, dir string, argv ...string) (string, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = dir, env
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	err := cmd.Run()
	return buf.String(), err
}

// loadOne loads the project whose manifest is path.
func loadOne(t *testing.T, a *Adapter, path string) ecosystem.Project {
	t.Helper()
	projects, warnings := a.Load(filepath.Dir(path), []string{path})
	if len(warnings) > 0 {
		t.Fatalf("warnings: %v", warnings)
	}
	for _, p := range projects {
		if p.Manifest == path {
			return p
		}
	}
	t.Fatalf("no project at %s among %d", path, len(projects))
	return ecosystem.Project{}
}

// oracleAdapter reads no real configuration and uses index as its default.
func oracleAdapter(srv *httptest.Server, home string, env map[string]string) *Adapter {
	return New(Options{
		HTTP: srv.Client(), Index: srv.URL + "/simple/", Env: func(k string) string { return env[k] },
		Home: home, SystemConfigDir: filepath.Join(home, "etc"), GOOS: "linux",
	})
}

// refresh runs the project's refreshCommands.
func refresh(t *testing.T, a *Adapter, env []string, project ecosystem.Project) {
	t.Helper()
	cmds, ok := a.refreshCommands(project, nil)
	if !ok {
		t.Fatalf("no refresh command for %s", project.Manifest)
	}
	for _, c := range cmds {
		run(t, env, c.Dir, c.Argv...)
	}
}
