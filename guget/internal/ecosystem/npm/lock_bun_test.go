package npm

import (
	"context"
	"crypto/sha512"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

func bunIntegrity(v string) string {
	sum := sha512.Sum512([]byte(v))
	return "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
}

// bunRegistryServer serves left-pad 1.0.0 and 1.1.0, published a year
// ago and an hour ago, and records the Accept header of each request.
func bunRegistryServer(t *testing.T, accept *atomic.Value) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimPrefix(r.URL.Path, "/") != "left-pad" {
			http.NotFound(w, r)
			return
		}
		accept.Store(r.Header.Get("Accept"))
		version := func(v string) string {
			return fmt.Sprintf(`{"name":"left-pad","version":%q,"dist":{"tarball":"https://registry.npmjs.org/left-pad/-/left-pad-%s.tgz","integrity":%q}}`, v, v, bunIntegrity(v))
		}
		now := time.Now().UTC()
		fmt.Fprintf(w, `{"name":"left-pad","dist-tags":{"latest":"1.1.0"},"versions":{"1.0.0":%s,"1.1.0":%s},"time":{"1.0.0":%q,"1.1.0":%q}}`,
			version("1.0.0"), version("1.1.0"), now.AddDate(-1, 0, 0).Format(time.RFC3339), now.Add(-time.Hour).Format(time.RFC3339))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func bunLockText(spec, version string) string {
	return fmt.Sprintf(`{
  "lockfileVersion": 1,
  "configVersion": 1,
  "workspaces": {
    "": {
      "name": "web",
      "dependencies": {
        "left-pad": %q,
      },
    },
  },
  "packages": {
    "left-pad": ["left-pad@%s", "", {}, %q],
  }
}
`, spec, version, bunIntegrity(version))
}

// bunProject writes package.json declaring left-pad at ^1.0.0 and a
// bun.lock locking it at 1.0.0.
func bunProject(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{
  "name": "web",
  "dependencies": {
    "left-pad": "^1.0.0"
  }
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	lockfile := filepath.Join(dir, "bun.lock")
	if err := os.WriteFile(lockfile, []byte(bunLockText("^1.0.0", "1.0.0")), 0o644); err != nil {
		t.Fatal(err)
	}
	return lockfile
}

func bunAdapter(t *testing.T, registry string) *Adapter {
	return New(Options{Home: t.TempDir(), Env: envMap(map[string]string{"BUN_CONFIG_REGISTRY": registry})})
}

func bunEdit(t *testing.T, lockfile, spec string) edit.Change {
	t.Helper()
	manifest := filepath.Join(filepath.Dir(lockfile), "package.json")
	before, _ := os.ReadFile(manifest)
	change, err := edit.NewChange(manifest, before, []byte(strings.Replace(string(before), "^1.0.0", spec, 1)))
	if err != nil {
		t.Fatal(err)
	}
	return change
}

// A manifest edit is written into bun.lock as bun install writes it, from
// the abbreviated document bun asks for.
func TestWriteBunLockFollowsManifestEdits(t *testing.T) {
	var accept atomic.Value
	srv := bunRegistryServer(t, &accept)
	lockfile := bunProject(t)
	a := bunAdapter(t, srv.URL)

	change, held, ok, why, err := a.WriteLock(context.Background(), lockfile, []edit.Change{bunEdit(t, lockfile, "^1.1.0")}, []ecosystem.LockMove{{Name: "left-pad", Version: "1.1.0"}})
	if err != nil || !ok || len(held) > 0 {
		t.Fatalf("ok %v, why %q, held %v, err %v", ok, why, held, err)
	}
	if got, want := string(change.After), bunLockText("^1.1.0", "1.1.0"); got != want {
		t.Errorf("wrote:\n%s\nwant:\n%s", got, want)
	}
	if got, _ := accept.Load().(string); !strings.HasPrefix(got, "application/vnd.npm.install-v1+json") {
		t.Errorf("asked with Accept %q", got)
	}
	if !a.WritesLock(lockfile) || !a.WritesLock(filepath.Join(t.TempDir(), "bun.lockb")) {
		t.Error("WritesLock: bun.lock and bun.lockb have writers")
	}
}

// A workspace that package.json declares and bun.lock does not list yet is
// written into it.
func TestWriteBunLockAddsWorkspaces(t *testing.T) {
	var accept atomic.Value
	srv := bunRegistryServer(t, &accept)
	lockfile := bunProject(t)
	dir := filepath.Dir(lockfile)
	for path, text := range map[string]string{
		"package.json":        `{"name":"web","workspaces":["apps/*"],"dependencies":{"left-pad":"^1.0.0"}}`,
		"apps/a/package.json": `{"name":"a","version":"1.0.0","dependencies":{"left-pad":"^1.0.0"}}`,
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, path)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, path), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	change, _, ok, why, err := bunAdapter(t, srv.URL).WriteLock(context.Background(), lockfile, []edit.Change{bunEdit(t, lockfile, "^1.1.0")}, []ecosystem.LockMove{{Name: "left-pad", Version: "1.1.0"}})
	if err != nil || !ok {
		t.Fatalf("ok %v, why %q, err %v", ok, why, err)
	}
	for _, want := range []string{`"apps/a": {`, `"a": ["a@workspace:apps/a"]`, `"left-pad": ["left-pad@1.1.0"`} {
		if !strings.Contains(string(change.After), want) {
			t.Errorf("no %s in:\n%s", want, change.After)
		}
	}
}

// What guget does not write as bun does is left to bun with its reason:
// a missing lockfile (no reason: guget never creates one), bun.lockb,
// a bunfig.toml setting guget does not follow, a release-age gate that
// holds a version back, and a move bun makes only with an override.
func TestWriteBunLockLeavesWhatItCannotWrite(t *testing.T) {
	var accept atomic.Value
	srv := bunRegistryServer(t, &accept)
	ctx := context.Background()

	a := bunAdapter(t, srv.URL)
	missing := filepath.Join(t.TempDir(), "bun.lock")
	if _, _, ok, why, err := a.WriteLock(ctx, missing, nil, nil); ok || why != "" || err != nil {
		t.Errorf("missing: ok %v, why %q, err %v", ok, why, err)
	}
	lockb := filepath.Join(t.TempDir(), "bun.lockb")
	if err := os.WriteFile(lockb, []byte("#!/usr/bin/env bun\nbun-lockfile-format-v0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, why, err := a.WriteLock(ctx, lockb, nil, nil); ok || why != bunLockbWhy || err != nil {
		t.Errorf("bun.lockb: ok %v, why %q, err %v", ok, why, err)
	}

	lockfile := bunProject(t)
	if _, _, ok, why, err := a.WriteLock(ctx, lockfile, nil, []ecosystem.LockMove{{Name: "left-pad", Version: "1.1.0", Refresh: true}}); ok || why == "" || err != nil {
		t.Errorf("refresh: ok %v, why %q, err %v", ok, why, err)
	}

	bunfig := filepath.Join(filepath.Dir(lockfile), "bunfig.toml")
	if err := os.WriteFile(bunfig, []byte("[install]\npeer = false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	edited := []edit.Change{bunEdit(t, lockfile, "^1.1.0")}
	if _, _, ok, why, err := bunAdapter(t, srv.URL).WriteLock(ctx, lockfile, edited, nil); ok || why != "bunfig.toml sets install.peer" || err != nil {
		t.Errorf("bunfig: ok %v, why %q, err %v", ok, why, err)
	}

	if err := os.WriteFile(bunfig, []byte("[install]\nminimumReleaseAge = 86400\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, why, err := bunAdapter(t, srv.URL).WriteLock(ctx, lockfile, edited, nil); ok || !strings.Contains(why, "release-age gate") || err != nil {
		t.Errorf("gate: ok %v, why %q, err %v", ok, why, err)
	}
	if got, _ := accept.Load().(string); got != "application/json" {
		t.Errorf("gate asked with Accept %q, want the full document", got)
	}
}
