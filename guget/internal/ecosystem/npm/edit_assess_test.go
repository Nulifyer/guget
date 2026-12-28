package npm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// copyScenario copies a fixture so a test can edit it.
func copyScenario(t *testing.T, name string) string {
	t.Helper()
	src, _ := filepath.Abs(filepath.Join(scenarios, name))
	dst := filepath.Join(t.TempDir(), name)
	err := filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

func loadDir(t *testing.T, a *Adapter, root string) map[string]ecosystem.Project {
	t.Helper()
	var files []string
	filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if d.IsDir() && (d.Name() == "packages" || d.Name() == "node_modules") {
			return filepath.SkipDir
		}
		if !d.IsDir() && a.Wants(d.Name()) {
			files = append(files, path)
		}
		return nil
	})
	projects, warnings := a.Load(root, files)
	if len(warnings) > 0 {
		t.Fatal(warnings)
	}
	out := map[string]ecosystem.Project{}
	for _, p := range projects {
		rel, _ := filepath.Rel(root, p.Manifest)
		out[filepath.ToSlash(rel)] = p
	}
	return out
}

// depIndex is the index of the first declaration of name in p.
func depIndex(t *testing.T, p ecosystem.Project, name string) int {
	t.Helper()
	for i, d := range p.Dependencies {
		if d.Name == name {
			return i
		}
	}
	t.Fatalf("%s does not declare %s", p.Manifest, name)
	return -1
}

// applyChange plans changing the first declaration of name and returns the
// before/after diff as the lines that differ.
func applyChange(t *testing.T, a *Adapter, p ecosystem.Project, name, version string) (string, []string) {
	t.Helper()
	return applyChangeAt(t, a, p, depIndex(t, p, name), version)
}

func applyChangeAt(t *testing.T, a *Adapter, p ecosystem.Project, index int, version string) (string, []string) {
	t.Helper()
	change, err := manifestChange(a.UpdateVersion(context.Background(), nil, p, index, version))
	if err != nil {
		t.Fatalf("UpdateVersion(%d, %s): %v", index, version, err)
	}
	before := strings.Split(string(change.Before), "\n")
	after := strings.Split(string(change.After), "\n")
	if len(before) != len(after) {
		t.Fatalf("line count changed: %d -> %d", len(before), len(after))
	}
	var changed []string
	for i := range before {
		if before[i] != after[i] {
			changed = append(changed, strings.TrimSpace(before[i])+" => "+strings.TrimSpace(after[i]))
		}
	}
	return change.Path, changed
}

func TestUpdateVersionKeepsRangeStyleAndBytes(t *testing.T) {
	root := copyScenario(t, "aspnet-react")
	a := New(Options{Home: t.TempDir(), Env: func(string) string { return "" }})
	projects := loadDir(t, a, root)
	client := projects["ClientApp/package.json"]
	for _, tc := range []struct{ name, version, want string }{
		{"react", "18.3.1", `"react": "^18.2.0", => "react": "^18.3.1",`},
		{"react-router-dom", "6.28.0", `"react-router-dom": "~6.20.0" => "react-router-dom": "~6.28.0"`},
		{"axios", "1.7.9", `"axios": "0.21.1", => "axios": "1.7.9",`},
	} {
		path, changed := applyChange(t, a, client, tc.name, tc.version)
		if filepath.Base(path) != "package.json" || len(changed) != 1 || changed[0] != tc.want {
			t.Errorf("%s: %s changed %q, want [%q]", tc.name, path, changed, tc.want)
		}
	}
	if _, err := manifestChange(a.UpdateVersion(context.Background(), nil, client, depIndex(t, client, "typescript"), "5.7.0")); err == nil {
		t.Error("a compound range must not be rewritten")
	}
	for _, index := range []int{-1, len(client.Dependencies)} {
		if _, err := manifestChange(a.UpdateVersion(context.Background(), nil, client, index, "1.0.0")); err == nil {
			t.Errorf("index %d is out of range but was accepted", index)
		}
	}
}

func TestUpdateVersionPicksTheDeclarationByIndex(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"package.json": "{\n  \"name\": \"twice\",\n  \"dependencies\": {\n    \"react\": \"^18.2.0\"\n  },\n  \"devDependencies\": {\n    \"react\": \"~18.2.0\"\n  }\n}\n",
	})
	a := New(Options{Home: t.TempDir(), Env: envMap(nil)})
	p := loadDir(t, a, root)["package.json"]
	if len(p.Dependencies) != 2 || p.Dependencies[1].Kind != "devDependencies" {
		t.Fatalf("dependencies = %+v", p.Dependencies)
	}
	_, changed := applyChangeAt(t, a, p, 1, "18.3.1")
	if len(changed) != 1 || changed[0] != `"react": "~18.2.0" => "react": "~18.3.1"` {
		t.Errorf("devDependencies react: changed %q", changed)
	}
	_, changed = applyChangeAt(t, a, p, 0, "18.3.1")
	if len(changed) != 1 || changed[0] != `"react": "^18.2.0" => "react": "^18.3.1"` {
		t.Errorf("dependencies react: changed %q", changed)
	}
}

func TestUpdateVersionEditsCatalogOwner(t *testing.T) {
	a := New(Options{Home: t.TempDir(), Env: func(string) string { return "" }})

	bun := loadDir(t, a, copyScenario(t, "bun-workspaces"))
	path, changed := applyChange(t, a, bun["apps/web/package.json"], "react", "18.3.1")
	if filepath.Base(filepath.Dir(path)) != "bun-workspaces" || len(changed) != 1 || changed[0] != `"react": "^18.2.0" => "react": "^18.3.1"` {
		t.Errorf("bun catalog: %s changed %q", path, changed)
	}

	pnpm := loadDir(t, a, copyScenario(t, "pnpm-workspace"))
	path, changed = applyChange(t, a, pnpm["packages/app/package.json"], "zod", "3.25.76")
	if filepath.Base(path) != "pnpm-workspace.yaml" || len(changed) != 1 || changed[0] != `zod: ^3.22.0 => zod: ^3.25.76` {
		t.Errorf("pnpm catalog: %s changed %q", path, changed)
	}
	path, changed = applyChange(t, a, pnpm["packages/app/package.json"], "@types/node", "20.19.43")
	if len(changed) != 1 || changed[0] != `'@types/node': ^20.10.0 => '@types/node': ^20.19.43` {
		t.Errorf("pnpm quoted key: %s changed %q", path, changed)
	}
	app := pnpm["packages/app/package.json"]
	if _, err := manifestChange(a.UpdateVersion(context.Background(), nil, app, depIndex(t, app, "@demo/shared"), "2.0.0")); err == nil {
		t.Error("a workspace link must not be rewritten")
	}
}

// fakeRegistry serves abbreviated packuments and the bulk advisory endpoint.
func fakeRegistry(t *testing.T, packuments map[string]string, advisories string) (*httptest.Server, *int32) {
	t.Helper()
	var requests int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		if r.Method == http.MethodPost && r.URL.Path == "/-/npm/v1/security/advisories/bulk" {
			body, _ := io.ReadAll(r.Body)
			var asked map[string][]string
			if err := json.Unmarshal(body, &asked); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			io.WriteString(w, advisories)
			return
		}
		if !strings.HasPrefix(r.Header.Get("Accept"), "application/vnd.npm.install-v1+json") {
			t.Errorf("request for %s without the abbreviated Accept header", r.URL.Path)
		}
		name := strings.TrimPrefix(r.URL.EscapedPath(), "/")
		name = strings.Replace(name, "%2F", "/", 1)
		doc, ok := packuments[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, doc)
	}))
	t.Cleanup(srv.Close)
	return srv, &requests
}

func TestAssessReportsVersionsDeprecatedAndAdvisories(t *testing.T) {
	srv, requests := fakeRegistry(t, map[string]string{
		"request":     `{"dist-tags":{"latest":"2.88.2"},"versions":{"2.88.0":{},"2.88.2":{"deprecated":"request has been deprecated"}}}`,
		"semver":      `{"dist-tags":{"latest":"7.7.3"},"versions":{"7.5.0":{},"7.5.4":{},"7.6.0":{},"7.7.3":{}}}`,
		"debug":       `{"dist-tags":{"latest":"4.4.3"},"versions":{"4.4.3":{}}}`,
		"eslint":      `{"dist-tags":{"latest":"9.39.0"},"versions":{"8.57.1":{"deprecated":"no longer supported"},"9.39.0":{}}}`,
		"rimraf":      `{"dist-tags":{"latest":"6.0.1"},"versions":{"3.0.2":{},"6.0.1":{}}}`,
		"commander":   `{"dist-tags":{"latest":"14.0.0"},"versions":{"9.5.0":{},"14.0.0":{}}}`,
		"minimist":    `{"dist-tags":{"latest":"1.2.8"},"versions":{"1.2.5":{},"1.2.8":{}}}`,
		"@types/node": `{"dist-tags":{"latest":"24.0.0"},"versions":{"18.19.130":{},"24.0.0":{}}}`,
	}, `{"minimist":[{"title":"Prototype Pollution in minimist","url":"https://github.com/advisories/GHSA-xvch-5gv4-984h","severity":"critical","vulnerable_versions":"<1.2.6"}]}`)
	a := New(Options{Home: t.TempDir(), Env: func(k string) string {
		if k == "npm_config_registry" {
			return srv.URL
		}
		return ""
	}})
	projects := loadDir(t, a, copyScenario(t, "npm-workspaces"))
	core, cli := projects["packages/core/package.json"], projects["packages/cli/package.json"]
	results := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{core, cli})

	byName := func(p ecosystem.Project, r []ecosystem.Assessment, name string) ecosystem.Assessment {
		for i, d := range p.Dependencies {
			if d.Name == name {
				return r[i]
			}
		}
		t.Fatalf("no %s", name)
		return ecosystem.Assessment{}
	}
	if got := byName(core, results[0], "semver"); wantedFor("~7.5.0", got) != "7.5.4" || latestFor(got) != "7.7.3" || got.Err != "" {
		t.Errorf("semver = %+v, want wanted 7.5.4 (within ~7.5.0) and latest 7.7.3", got)
	}
	if got := byName(core, results[0], "request"); got.Deprecated != "request has been deprecated" {
		t.Errorf("request deprecated = %q", got.Deprecated)
	}
	minimist := byName(cli, results[1], "minimist")
	if len(minimist.Advisories) != 1 || minimist.Advisories[0].Severity != "critical" || wantedFor("1.2.5", minimist) != "1.2.5" || latestFor(minimist) != "1.2.8" {
		t.Errorf("minimist = %+v", minimist)
	}
	if got := byName(cli, results[1], "@nw/core"); got.Err != "" || len(got.Versions) != 0 {
		t.Errorf("workspace link was looked up: %+v", got)
	}
	// One request per distinct package plus one bulk advisory request.
	if n := atomic.LoadInt32(requests); n != 7 {
		t.Errorf("registry requests = %d, want 7 (6 packuments + 1 advisory batch)", n)
	}
}
