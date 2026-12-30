package npm

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// Where strictPeerDependencies is set for the pnpm that runs, an edit its
// install fails over leaves pnpm-lock.yaml. pnpm add, which a picked version
// is written as, fails from pnpm 12 on.
func TestWritePnpmLockStrictPeers(t *testing.T) {
	reg := newFakeNpm("", fpkg("q", rel("1.0.0", 0), rel("2.0.0", 0)), fpkg("pq", rel("1.0.0", 0).peers("q", "^1.0.0")))
	srv := httptest.NewServer(reg)
	defer srv.Close()
	reg.base = srv.URL + "/"
	const lock = `lockfileVersion: '9.0'

settings:
  autoInstallPeers: true
  excludeLinksFromLockfile: false

importers:

  .:
    dependencies:
      pq:
        specifier: ^1.0.0
        version: 1.0.0(q@1.0.0)
      q:
        specifier: ^1.0.0
        version: 1.0.0

packages:

  pq@1.0.0:
    resolution: {integrity: sha512-pq}
    peerDependencies:
      q: ^1.0.0

  q@1.0.0:
    resolution: {integrity: sha512-q}

snapshots:

  pq@1.0.0(q@1.0.0):
    dependencies:
      q: 1.0.0

  q@1.0.0: {}
`
	const npmrc, workspace = "strict-peer-dependencies=true\n", "strictPeerDependencies: true\n"
	const why = "strictPeerDependencies is set, and pq@1.0.0 takes the peer q ^1.0.0, which is at 2.0.0"
	for _, c := range []struct {
		pnpm, file, content string
		picked              bool
		why                 string
	}{
		{"10.34.10", "pnpm-workspace.yaml", "strictPeerDependencies: false\n", false, ""},
		{"10.34.10", "pnpm-workspace.yaml", workspace, false, why},
		{"10.34.10", "pnpm-workspace.yaml", workspace, true, ""},
		{"10.34.10", ".npmrc", npmrc, false, why},
		{"11.29.1", "pnpm-workspace.yaml", workspace, false, why},
		{"11.29.1", "pnpm-workspace.yaml", workspace, true, ""},
		{"11.29.1", ".npmrc", npmrc, false, ""},
		{"12.30.1", "pnpm-workspace.yaml", workspace, false, why},
		{"12.30.1", "pnpm-workspace.yaml", workspace, true, why},
		{"12.30.1", ".npmrc", npmrc, false, ""},
		// Any of them may run.
		{"", ".npmrc", npmrc, false, why},
		{"", "pnpm-workspace.yaml", workspace, true, why},
	} {
		dir := t.TempDir()
		pin := ""
		if c.pnpm != "" {
			pin = `"packageManager":"pnpm@` + c.pnpm + `",`
		}
		for name, content := range map[string]string{
			"package.json":   `{"name":"app",` + pin + `"dependencies":{"pq":"^1.0.0","q":"^2.0.0"}}`,
			"pnpm-lock.yaml": lock,
			c.file:           c.content,
		} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		move := ecosystem.LockMove{Name: "q", Version: "2.0.0"}
		if c.picked {
			move.Picked = filepath.Join(dir, "package.json")
		}
		a := New(Options{Home: t.TempDir(), Env: envMap(map[string]string{"npm_config_registry": srv.URL, "pnpm_config_registry": srv.URL})})
		change, _, ok, got, err := a.WriteLock(context.Background(), filepath.Join(dir, "pnpm-lock.yaml"), nil, []ecosystem.LockMove{move})
		if err != nil || ok != (c.why == "") || got != c.why {
			t.Errorf("pnpm %q, %s %q, picked %v: ok %v, why %q, err %v; want %q", c.pnpm, c.file, c.content, c.picked, ok, got, err, c.why)
		} else if ok && !strings.Contains(string(change.After), "pq@1.0.0(q@2.0.0)") {
			t.Errorf("pnpm %q, %s: wrote\n%s", c.pnpm, c.file, change.After)
		}
	}
}
