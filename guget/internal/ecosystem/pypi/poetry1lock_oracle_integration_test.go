//go:build integration

package pypi

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// poetry1Image is the image with Poetry version poetry and pins on
// python, built when missing.
func poetry1Image(t *testing.T, poetry, python, pins string) string {
	t.Helper()
	image := "localhost/guget-poetry:" + poetry
	if exec.Command("podman", "image", "exists", image).Run() == nil {
		return image
	}
	dir := t.TempDir()
	putFile(t, filepath.Join(dir, "Containerfile"), "FROM docker.io/library/python:"+python+"-slim\nRUN pip install --no-cache-dir --disable-pip-version-check poetry=="+poetry+" "+pins+"\n")
	if out, err := exec.Command("podman", "build", "-t", image, dir).CombinedOutput(); err != nil {
		t.Fatalf("podman build: %v\n%s", err, out)
	}
	return image
}

// TestRecordPoetry1Lock runs each Poetry 1 release on each scenario:
// poetry lock, then poetry update NAME... --lock for Refresh moves, or
// poetry lock --no-update after the manifest edit.
func TestRecordPoetry1Lock(t *testing.T) {
	oracleTool(t)
	only := os.Getenv("GUGET_ORACLE_ONLY")
	for _, v := range poetry1Versions {
		image := poetry1Image(t, v.poetry, v.python, v.pins)
		for _, sc := range poetry1Scenarios(v.poetry) {
			if only != "" && !strings.Contains(v.poetry+"/"+sc.name, only) {
				continue
			}
			t.Run(v.poetry+"/"+sc.name, func(t *testing.T) {
				x := &lockIndex{stages: sc.stages}
				serveFixedIndex(t, x)
				env := []string{"POETRY_NO_INTERACTION=1", "POETRY_CACHE_DIR=/tmp/poetry-cache", "POETRY_KEYRING_ENABLED=false", "PYTHON_KEYRING_BACKEND=keyring.backends.null.Keyring"}
				run := func(dir string, argv ...string) (string, error) {
					args := []string{"run", "--rm", "--network=host", "-v", dir + ":/w:Z", "-w", "/w"}
					for _, e := range env {
						args = append(args, "-e", e)
					}
					out, err := exec.Command("podman", append(append(args, image), argv...)...).CombinedOutput()
					return string(out), err
				}
				dir := t.TempDir()
				putFile(t, filepath.Join(dir, "pyproject.toml"), sc.manifest)
				if out, err := run(dir, poetryCommand(sc.manifest, "poetry", "lock")...); err != nil {
					t.Fatalf("poetry lock: %v\n%s", err, out)
				}
				golden := lockGolden("poetry-"+v.poetry, sc.name)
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
				argv := []string{"poetry", "lock", "--no-update"}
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
				out, err := run(dir, poetryCommand(sc.manifest, argv...)...)
				t.Logf("%v: %s", argv, out)
				if err != nil {
					putFile(t, filepath.Join(golden, "error.txt"), out)
					return
				}
				keep("lock1")
			})
		}
	}
}
