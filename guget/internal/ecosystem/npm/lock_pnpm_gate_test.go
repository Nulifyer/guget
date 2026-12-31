package npm

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// pnpm-lock.yaml gets the versions pnpm's release-age gate lets through at
// the time of writing. In a document changed since, pnpm holds back a
// version with no publish time too.
func TestPnpmLockFollowsTheReleaseAge(t *testing.T) {
	now := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	original := timeNow
	t.Cleanup(func() { timeNow = original })
	registry := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		manifest := func(v string) string {
			return fmt.Sprintf(`{"name":"left-pad","version":%q,"dist":{"integrity":"sha512-%s","tarball":"%sleft-pad/-/left-pad-%s.tgz"}}`, v, v, fakeRegistryURL, v)
		}
		w.Header().Set("Content-Type", "application/json")
		if _, version, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/"); ok {
			fmt.Fprint(w, manifest(version))
			return
		}
		published := now.Add(-time.Hour).Format(time.RFC3339)
		fmt.Fprintf(w, `{"name":"left-pad","dist-tags":{"latest":"1.2.0"},"versions":{"1.0.0":%s,"1.1.0":%s,"1.2.0":%s},"time":{"modified":%q,"1.0.0":"2020-01-01T00:00:00Z","1.2.0":%q}}`,
			manifest("1.0.0"), manifest("1.1.0"), manifest("1.2.0"), published, published)
	})
	for _, tc := range []struct {
		name, pnpm, workspace string
		at                    time.Time
		want                  string
	}{
		{"default", "11.29.1", "", now, "1.0.0"},
		{"a day later", "11.29.1", "", now.Add(23 * time.Hour), "1.2.0"},
		{"off", "11.29.1", "minimumReleaseAge: 0\n", now, "1.2.0"},
		{"excluded version", "11.29.1", "minimumReleaseAgeExclude:\n  - left-pad@1.2.0\n", now, "1.2.0"},
		{"pnpm 10", "10.34.10", "", now, "1.2.0"},
		{"set on pnpm 10", "10.34.10", "minimumReleaseAge: 1440\n", now, "1.0.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			timeNow = func() time.Time { return tc.at }
			dir := t.TempDir()
			files := map[string]string{
				"package.json":   `{"name":"app","packageManager":"pnpm@` + tc.pnpm + `","dependencies":{"left-pad":"^1.0.0"}}`,
				".npmrc":         "registry=" + fakeRegistryURL + "\n",
				"pnpm-lock.yaml": "lockfileVersion: '9.0'\n\nsettings:\n  autoInstallPeers: true\n  excludeLinksFromLockfile: false\n\nimporters:\n\n  .: {}\n",
			}
			if tc.workspace != "" {
				files["pnpm-workspace.yaml"] = tc.workspace
			}
			for name, content := range files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			a := New(Options{HTTP: handlerDoer{registry}, Home: t.TempDir(), Env: envMap(nil)})
			change, _, ok, why, err := a.WriteLock(context.Background(), filepath.Join(dir, "pnpm-lock.yaml"), nil, nil)
			if err != nil || !ok {
				t.Fatalf("not written: %s, %v", why, err)
			}
			if got := string(change.After); !strings.Contains(got, "\n        version: "+tc.want+"\n") {
				t.Errorf("want left-pad %s:\n%s", tc.want, got)
			}
		})
	}
}
