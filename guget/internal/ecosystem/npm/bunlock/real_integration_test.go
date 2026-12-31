//go:build integration

package bunlock

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// realProject is a project of public packages with peers, and edits of it,
// each laid over its dependencies. An empty range removes one.
type realProject struct {
	name  string
	deps  map[string]string
	edits map[string]map[string]string
}

var realProjects = []realProject{
	{"mui", map[string]string{"react": "^17.0.2", "react-dom": "^17.0.2", "@mui/material": "5.10.0", "@emotion/react": "11.10.0", "@emotion/styled": "11.10.0"}, map[string]map[string]string{
		"one":  {"@mui/material": "^5.15.0"},
		"bulk": {"react": "^18.3.1", "react-dom": "^18.3.1", "@mui/material": "^6.1.0", "@emotion/react": "^11.13.0", "@emotion/styled": "^11.13.0"},
		"down": {"@emotion/react": "11.8.0"},
		"add":  {"@mui/x-date-pickers": "^6.0.0"},
	}},
	{"eslint", map[string]string{"eslint": "^8.30.0", "@typescript-eslint/parser": "5.50.0", "@typescript-eslint/eslint-plugin": "5.50.0", "typescript": "4.9.5"}, map[string]map[string]string{
		"one":  {"@typescript-eslint/parser": "^5.62.0"},
		"bulk": {"eslint": "^9.10.0", "@typescript-eslint/parser": "^8.10.0", "@typescript-eslint/eslint-plugin": "^8.10.0", "typescript": "^5.5.0"},
		"down": {"@typescript-eslint/eslint-plugin": "5.40.0"},
		"add":  {"eslint-plugin-vue": "^9.0.0"},
	}},
	{"mui-pinned", map[string]string{"@mui/material": "5.0.0", "@emotion/react": "11.4.1", "@emotion/styled": "11.3.0", "react": "17.0.2", "react-dom": "17.0.2"}, map[string]map[string]string{
		"bulk": {"@mui/material": "9.6.0", "@emotion/react": "11.14.0", "@emotion/styled": "11.14.1", "react": "19.3.1", "react-dom": "19.3.1"},
		"next": {"@mui/material": "^6.0.0-beta.1", "react": "^19.0.0-rc.1", "react-dom": "^19.0.0-rc.1"},
	}},
	{"eslint-pinned", map[string]string{"eslint": "8.40.0", "typescript": "5.0.2", "@typescript-eslint/parser": "6.0.0", "@typescript-eslint/eslint-plugin": "6.0.0"}, map[string]map[string]string{
		"bulk": {"eslint": "10.17.0", "typescript": "6.0.3", "@typescript-eslint/parser": "8.79.0", "@typescript-eslint/eslint-plugin": "8.79.0"},
		"next": {"eslint": "^9.0.0-rc.0", "@typescript-eslint/parser": "^8.0.0-alpha.1", "@typescript-eslint/eslint-plugin": "^8.0.0-alpha.1"},
	}},
	{"vue", map[string]string{"vue": "3.3.0", "vue-router": "4.2.0", "pinia": "2.1.0"}, map[string]map[string]string{
		"one":  {"vue": "^3.4.0"},
		"bulk": {"vue": "^3.5.0", "vue-router": "^4.4.0", "pinia": "^2.2.0"},
		"down": {"vue-router": "4.1.0"},
		"add":  {"vuetify": "^3.5.0", "@vitejs/plugin-vue": "^5.0.0"},
	}},
	{"webpack", map[string]string{"webpack": "5.88.0", "ts-loader": "9.4.0", "typescript": "5.0.4", "webpack-cli": "5.1.0"}, map[string]map[string]string{
		"one":  {"ts-loader": "^9.5.0"},
		"bulk": {"webpack": "^5.94.0", "ts-loader": "^9.5.1", "typescript": "^5.6.0", "webpack-cli": "^5.1.4"},
		"down": {"webpack": "5.80.0"},
		"add":  {"css-loader": "^6.0.0", "sass-loader": "^13.0.0"},
	}},
	{"empty-react", map[string]string{"clsx": "2.0.0"}, map[string]map[string]string{
		"one":  {"react-redux": "^8.1.0"},
		"bulk": {"react-redux": "^9.0.0", "react-router-dom": "^6.20.0"},
		"down": {"clsx": "1.2.0", "react-select": "^5.8.0"},
		"add":  {"@mui/material": "^5.15.0"},
	}},
	{"empty-tools", map[string]string{"ms": "2.1.2"}, map[string]map[string]string{
		"one":  {"ts-loader": "^9.5.0"},
		"bulk": {"eslint-plugin-react": "^7.33.0", "eslint-config-prettier": "^9.0.0"},
		"down": {"ms": "2.0.0", "ts-node": "^10.9.0"},
		"add":  {"@typescript-eslint/eslint-plugin": "^6.0.0"},
	}},
	{"radix", map[string]string{"react": "18.2.0", "react-dom": "18.2.0", "@radix-ui/react-dialog": "1.0.4", "@radix-ui/react-tooltip": "1.0.6"}, map[string]map[string]string{
		"one":  {"@radix-ui/react-dialog": "^1.1.0"},
		"bulk": {"react": "^18.3.1", "react-dom": "^18.3.1", "@radix-ui/react-dialog": "^1.1.1", "@radix-ui/react-tooltip": "^1.1.2"},
		"down": {"@radix-ui/react-tooltip": "1.0.3"},
		"add":  {"@radix-ui/react-select": "^2.0.0"},
	}},
	{"svelte", map[string]string{"svelte": "4.0.0", "@sveltejs/kit": "1.20.0", "vite": "4.3.0"}, map[string]map[string]string{
		"one":  {"svelte": "^4.2.0"},
		"bulk": {"svelte": "^4.2.19", "@sveltejs/kit": "^2.5.0", "vite": "^5.4.0"},
		"down": {"vite": "4.2.0"},
		"add":  {"svelte-check": "^3.6.0"},
	}},
	{"babel", map[string]string{"@babel/core": "7.22.0", "@babel/preset-env": "7.22.0", "babel-loader": "9.1.0", "webpack": "5.88.0"}, map[string]map[string]string{
		"one":  {"@babel/preset-env": "^7.24.0"},
		"bulk": {"@babel/core": "^7.25.0", "@babel/preset-env": "^7.25.0", "babel-loader": "^9.2.1", "webpack": "^5.94.0"},
		"down": {"@babel/core": "7.20.2"},
		"add":  {"@babel/preset-react": "^7.22.0"},
	}},
	{"jest", map[string]string{"jest": "29.5.0", "ts-jest": "29.1.0", "typescript": "5.0.4", "@types/jest": "29.5.0"}, map[string]map[string]string{
		"one":  {"ts-jest": "^29.2.0"},
		"bulk": {"jest": "^29.7.0", "ts-jest": "^29.2.5", "typescript": "^5.6.0", "@types/jest": "^29.5.12"},
		"down": {"typescript": "4.9.5"},
		"add":  {"jest-environment-jsdom": "^29.5.0"},
	}},
	{"apollo", map[string]string{"@apollo/client": "3.7.0", "graphql": "16.6.0", "react": "18.2.0"}, map[string]map[string]string{
		"one":  {"@apollo/client": "^3.9.0"},
		"bulk": {"@apollo/client": "^3.11.0", "graphql": "^16.9.0", "react": "^18.3.1"},
		"down": {"graphql": "15.8.0"},
		"add":  {"graphql-ws": "^5.14.0", "@graphql-tools/schema": "^10.0.0"},
	}},
	{"storybook", map[string]string{"react": "18.2.0", "react-dom": "18.2.0", "antd": "5.8.0", "@ant-design/icons": "5.2.0", "react-router-dom": "6.14.0"}, map[string]map[string]string{
		"one":  {"antd": "^5.12.0"},
		"bulk": {"react": "^18.3.1", "react-dom": "^18.3.1", "antd": "^5.20.0", "@ant-design/icons": "^5.4.0", "react-router-dom": "^6.26.0"},
		"down": {"react": "17.0.2", "react-dom": "17.0.2"},
		"add":  {"react-beautiful-dnd": "^13.1.1"},
	}},
}

// realRegistry is registry.npmjs.org.
type realRegistry struct {
	mu   sync.Mutex
	docs map[string]*Packument
}

func (r *realRegistry) Packument(ctx context.Context, name string) (*Packument, error) {
	r.mu.Lock()
	doc := r.docs[name]
	r.mu.Unlock()
	if doc != nil {
		return doc, nil
	}
	req, err := http.NewRequestWithContext(ctx, "GET", "https://registry.npmjs.org/"+url.PathEscape(name), nil)
	if err != nil {
		return nil, err
	}
	if !FullDocument(name) {
		req.Header.Set("Accept", "application/vnd.npm.install-v1+json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s %v", name, resp.Status, err)
	}
	if doc, err = ParsePackument(data); err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.docs[name] = doc
	r.mu.Unlock()
	return doc, nil
}

func realManifest(deps map[string]string) string {
	kept := maps.Clone(deps)
	maps.DeleteFunc(kept, func(_, r string) bool { return r == "" })
	data, _ := json.MarshalIndent(map[string]any{"name": "app", "dependencies": kept}, "", "  ")
	return string(data) + "\n"
}

// realScript installs each project, then each edit of it over the first
// lockfile. With guget's lockfiles in place it checks them instead.
const realScript = `
export NO_COLOR=1 BUN_INSTALL_CACHE_DIR=/tmp/cache
one() {
  cd /w/$1
  [ -f bun.lock ] || timeout 60 bun install --lockfile-only --no-progress > log 2>&1 || return
  for e in */; do
    cd /w/$1/$e
    if [ -f guget.lock ]; then
      mkdir -p f && cp package.json f/ && cp guget.lock f/bun.lock && cd f
      timeout 60 bun install --lockfile-only --frozen-lockfile --no-progress > ../frozen.log 2>&1 && touch ../frozen
    else
      cp ../bun.lock . && timeout 60 bun install --lockfile-only --no-progress > log 2>&1 && cp bun.lock bun.after
    fi
  done
}
if [ -n "$1" ]; then one $1; else cd /w; ls -d */ | tr -d /  | xargs -r -n1 -P2 sh /w/run.sh; fi
`

// TestRealProjectsMatchBun compares the builder with real bun on projects of
// public packages. Set GUGET_ORACLE_REAL=1, or to words of the names to run.
func TestRealProjectsMatchBun(t *testing.T) {
	only := os.Getenv("GUGET_ORACLE_REAL")
	if only == "" {
		t.Skip("set GUGET_ORACLE_REAL=1 to compare real projects with bun")
	}
	reg := &realRegistry{docs: map[string]*Packument{}}
	for _, image := range bunImages {
		tag := image[strings.LastIndex(image, ":")+1:]
		t.Run(tag, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			write := func(path, data string) {
				path = filepath.Join(dir, path)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			run := func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
				defer cancel()
				out, err := exec.CommandContext(ctx, "podman", "run", "--rm", "--pull=never", "--tmpfs", "/tmp", "-v", dir+":/w:Z", image, "sh", "/w/run.sh").CombinedOutput()
				if err != nil {
					t.Fatalf("%v\n%s", err, out)
				}
			}
			write("run.sh", realScript)
			for _, p := range realProjects {
				if only != "1" && !strings.Contains(only, p.name) {
					continue
				}
				write(p.name+"/package.json", realManifest(p.deps))
				for edit, over := range p.edits {
					deps := maps.Clone(p.deps)
					maps.Copy(deps, over)
					write(p.name+"/"+edit+"/package.json", realManifest(deps))
				}
			}
			run()
			counts := map[string]int{}
			wrote := []string{}
			for _, p := range realProjects {
				for _, edit := range slices.Sorted(maps.Keys(p.edits)) {
					at := filepath.Join(dir, p.name, edit)
					lock, err := os.ReadFile(filepath.Join(dir, p.name, "bun.lock"))
					if err != nil {
						continue
					}
					want, err := os.ReadFile(filepath.Join(at, "bun.after"))
					if err != nil {
						out, _ := os.ReadFile(filepath.Join(at, "log"))
						counts["bun failed"]++
						t.Logf("%s %s: bun failed: %s", p.name, edit, out)
						continue
					}
					root, _ := os.ReadFile(filepath.Join(at, "package.json"))
					res, err := Build(context.Background(), reg, Input{Lock: lock, Root: root, Release: tag[:3]})
					switch {
					case errors.Is(err, ErrUnsupported):
						counts["left"]++
						t.Logf("%s %s: left: %v", p.name, edit, err)
					case err != nil:
						counts["failed"]++
						t.Errorf("%s %s: %v", p.name, edit, err)
					case string(res.Lockfile) != string(want):
						counts["different"]++
						t.Errorf("%s %s:\n%s", p.name, edit, lineDiff(string(want), string(res.Lockfile)))
					default:
						counts["same"]++
						write(filepath.Join(p.name, edit, "guget.lock"), string(res.Lockfile))
						wrote = append(wrote, filepath.Join(p.name, edit))
					}
				}
			}
			run()
			for _, w := range wrote {
				if _, err := os.Stat(filepath.Join(dir, w, "frozen")); err != nil {
					out, _ := os.ReadFile(filepath.Join(dir, w, "frozen.log"))
					t.Errorf("%s: bun install --frozen-lockfile: %s", w, out)
				} else {
					counts["frozen accepted"]++
				}
			}
			t.Logf("%s: %v", tag, counts)
		})
	}
}
