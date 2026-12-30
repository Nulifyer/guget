//go:build integration

package pypi

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// oracleImage is the Python image with the lockfile tools, built from
// testdata/lockwrite/Containerfile: uv 0.14.0, Poetry 2.5.3, PDM 2.29.8,
// pip-tools 7.7.0 on python:3.12-slim.
const oracleImage = "localhost/guget-pyoracle:1"

// oracleTool builds the oracle image when it is missing, or skips.
func oracleTool(t *testing.T) {
	t.Helper()
	if os.Getenv("GUGET_ORACLE_RECORD") == "" {
		t.Skip("set GUGET_ORACLE_RECORD=1 to record the tools' lockfiles")
	}
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skip("podman is not installed")
	}
	if exec.Command("podman", "image", "exists", oracleImage).Run() == nil {
		return
	}
	out, err := exec.Command("podman", "build", "-t", oracleImage, filepath.Join("testdata", "lockwrite")).CombinedOutput()
	if err != nil {
		t.Fatalf("podman build: %v\n%s", err, out)
	}
}

// inOracle runs argv in the oracle image with dir as its working
// directory, on the host network, so that it reaches the index on the
// loopback interface.
func inOracle(dir string, env []string, argv ...string) (string, error) {
	args := []string{"run", "--rm", "--network=host", "-v", dir + ":/w:Z", "-w", "/w"}
	for _, e := range env {
		args = append(args, "-e", e)
	}
	args = append(append(args, oracleImage), argv...)
	out, err := exec.Command("podman", args...).CombinedOutput()
	return string(out), err
}

// TestRecordUVLock runs uv lock on each scenario and records the lockfiles.
func TestRecordUVLock(t *testing.T) {
	oracleTool(t)
	only := os.Getenv("GUGET_ORACLE_ONLY")
	for _, sc := range uvScenarios() {
		if only != "" && !strings.Contains(sc.name, only) {
			continue
		}
		t.Run(sc.name, func(t *testing.T) {
			x := &lockIndex{stages: sc.stages}
			base := serveLockIndex(t, x)
			env := []string{"UV_INDEX_URL=" + base + "simple/", "UV_NO_PROGRESS=1", "UV_PYTHON_DOWNLOADS=never", "UV_NO_CACHE=1"}
			dir := t.TempDir()
			putFile(t, filepath.Join(dir, "pyproject.toml"), sc.manifest)
			if out, err := inOracle(dir, env, "uv", "lock"); err != nil {
				t.Fatalf("uv lock: %v\n%s", err, out)
			}
			golden := lockGolden("uv", sc.name)
			os.RemoveAll(golden)
			keep := func(to string) {
				data, err := os.ReadFile(filepath.Join(dir, "uv.lock"))
				if err != nil {
					t.Fatal(err)
				}
				putFile(t, filepath.Join(golden, to), strings.ReplaceAll(string(data), base, indexPlaceholder))
			}
			keep("lock0")
			x.setStage(1)
			if sc.after != "" {
				putFile(t, filepath.Join(dir, "pyproject.toml"), sc.after)
			}
			argv := []string{"uv", "lock"}
			for _, m := range sc.moves {
				if m.Refresh || m.Picked != "" {
					argv = append(argv, "--upgrade-package", m.Name+"=="+m.Version)
				}
			}
			out, err := inOracle(dir, env, argv...)
			if err != nil {
				putFile(t, filepath.Join(golden, "error.txt"), strings.ReplaceAll(out, base, indexPlaceholder))
				return
			}
			keep("lock1")
		})
	}
}

// TestRecordPoetryLock runs Poetry on each scenario: poetry lock, then
// poetry update NAME... --lock for Refresh moves, or poetry lock after the
// manifest edit (Poetry 2 keeps the locked versions it can).
func TestRecordPoetryLock(t *testing.T) {
	oracleTool(t)
	only := os.Getenv("GUGET_ORACLE_ONLY")
	for _, sc := range poetryScenarios() {
		if only != "" && !strings.Contains(sc.name, only) {
			continue
		}
		t.Run(sc.name, func(t *testing.T) {
			x := &lockIndex{stages: sc.stages}
			serveFixedIndex(t, x)
			env := []string{"POETRY_NO_INTERACTION=1", "POETRY_CACHE_DIR=/tmp/poetry-cache", "POETRY_KEYRING_ENABLED=false"}
			dir := t.TempDir()
			putFile(t, filepath.Join(dir, "pyproject.toml"), sc.manifest)
			if out, err := inOracle(dir, env, poetryCommand(sc.manifest, "poetry", "lock")...); err != nil {
				t.Fatalf("poetry lock: %v\n%s", err, out)
			}
			golden := lockGolden("poetry", sc.name)
			os.RemoveAll(golden)
			keep := func(to string) {
				data, err := os.ReadFile(filepath.Join(dir, "poetry.lock"))
				if err != nil {
					t.Fatal(err)
				}
				putFile(t, filepath.Join(golden, to), string(data))
			}
			keep("lock0")
			x.setStage(1)
			argv := []string{"poetry", "lock"}
			if picks := pickedArgs(sc); len(picks) > 0 {
				argv = append(append([]string{"poetry", "add"}, picks...), "--lock")
			} else if sc.after != "" {
				putFile(t, filepath.Join(dir, "pyproject.toml"), sc.after)
			} else {
				argv = []string{"poetry", "update"}
				for _, m := range sc.moves {
					argv = append(argv, m.Name)
				}
				argv = append(argv, "--lock")
			}
			out, err := inOracle(dir, env, poetryCommand(sc.manifest, argv...)...)
			t.Logf("%v: %s", argv, out)
			if err != nil {
				putFile(t, filepath.Join(golden, "error.txt"), out)
				return
			}
			keep("lock1")
		})
	}
}

// poetryCommand is argv, run by a Poetry whose PyPI is the fixed index when
// the manifest takes packages from there. Only that address changes.
func poetryCommand(manifest string, argv ...string) []string {
	if !fromPyPI(manifest) {
		return argv
	}
	return append([]string{"python3", "-c", `import sys
from poetry.repositories.pypi_repository import PyPiRepository as P
P.__init__.__defaults__ = ("` + fixedIndexURL + `",) + P.__init__.__defaults__[1:]
from poetry.console.application import main
sys.argv[0] = "poetry"
sys.exit(main())`}, argv[1:]...)
}

// TestRecordPDMLock runs PDM on each scenario: pdm lock, then pdm update
// NAME... --no-sync for Refresh moves, or pdm lock --update-reuse after the
// manifest edit, as pdm install relocks.
func TestRecordPDMLock(t *testing.T) {
	oracleTool(t)
	only := os.Getenv("GUGET_ORACLE_ONLY")
	for _, sc := range pdmScenarios() {
		if only != "" && !strings.Contains(sc.name, only) {
			continue
		}
		t.Run(sc.name, func(t *testing.T) {
			x := &lockIndex{stages: sc.stages}
			serveFixedIndex(t, x)
			env := []string{"PDM_CHECK_UPDATE=false", "PDM_CACHE_DIR=/tmp/pdm-cache", "PDM_IGNORE_SAVED_PYTHON=1"}
			dir := t.TempDir()
			putFile(t, filepath.Join(dir, "pyproject.toml"), sc.manifest)
			if out, err := inOracle(dir, env, "pdm", "lock"); err != nil {
				t.Fatalf("pdm lock: %v\n%s", err, out)
			}
			golden := lockGolden("pdm", sc.name)
			os.RemoveAll(golden)
			keep := func(to string) {
				data, err := os.ReadFile(filepath.Join(dir, "pdm.lock"))
				if err != nil {
					t.Fatal(err)
				}
				putFile(t, filepath.Join(golden, to), string(data))
			}
			keep("lock0")
			x.setStage(1)
			argv := []string{"pdm", "lock", "--update-reuse"}
			if picks := pickedArgs(sc); len(picks) > 0 {
				argv = append(append([]string{"pdm", "add"}, picks...), "--no-sync")
			} else if sc.after != "" {
				putFile(t, filepath.Join(dir, "pyproject.toml"), sc.after)
			} else {
				argv = []string{"pdm", "update"}
				for _, m := range sc.moves {
					argv = append(argv, m.Name)
				}
				argv = append(argv, "--no-sync")
			}
			out, err := inOracle(dir, env, argv...)
			t.Logf("%v: %s", argv, out)
			if err != nil {
				putFile(t, filepath.Join(golden, "error.txt"), out)
				return
			}
			keep("lock1")
		})
	}
}

// TestRecordPipCompile runs pip-compile on each scenario's requirements.in,
// then again after the edit, which keeps the pins the edit still allows.
func TestRecordPipCompile(t *testing.T) {
	oracleTool(t)
	only := os.Getenv("GUGET_ORACLE_ONLY")
	for _, sc := range append(pipScenarios(), pyprojectScenarios()...) {
		if only != "" && !strings.Contains(sc.name, only) {
			continue
		}
		t.Run(sc.name, func(t *testing.T) {
			x := &lockIndex{stages: sc.stages}
			serveFixedIndex(t, x)
			env := []string{"PIP_NO_CACHE_DIR=1", "PIP_DISABLE_PIP_VERSION_CHECK=1"}
			if sc.input == "pyproject.toml" {
				env = append(env, "PIP_INDEX_URL="+fixedIndexURL+"simple/")
			}
			dir := t.TempDir()
			putFile(t, filepath.Join(dir, sc.input), sc.manifest)
			argv := append([]string{"pip-compile"}, sc.compile...)
			if !sc.noInput {
				argv = append(argv, sc.input)
			}
			if out, err := inOracle(dir, env, argv...); err != nil {
				t.Fatalf("pip-compile: %v\n%s", err, out)
			}
			golden := lockGolden("pip-tools", sc.name)
			os.RemoveAll(golden)
			output := sc.output
			if output == "" {
				output = "requirements.txt"
			}
			keep := func(to string) {
				data, err := os.ReadFile(filepath.Join(dir, output))
				if err != nil {
					t.Fatal(err)
				}
				putFile(t, filepath.Join(golden, to), string(data))
			}
			keep("lock0")
			x.setStage(1)
			if sc.after != "" {
				putFile(t, filepath.Join(dir, sc.input), sc.after)
			}
			for _, p := range pickedArgs(sc) {
				argv = append(argv, "--upgrade-package", p)
			}
			out, err := inOracle(dir, env, argv...)
			t.Logf("%v: %s", argv, out)
			if err != nil {
				putFile(t, filepath.Join(golden, "error.txt"), out)
				return
			}
			keep("lock1")
		})
	}
}
