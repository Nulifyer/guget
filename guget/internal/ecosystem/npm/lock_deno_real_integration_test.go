//go:build integration

package npm

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nulifyer/guget/internal/edit"
)

// denoReal is a project of public packages. Its edits change one version,
// several, or put one down. A key is a dependency, or folder:dependency in
// a workspace.
type denoReal struct {
	name  string
	files map[string]string // besides package.json files made of deps
	deps  map[string]string
	edits map[string]map[string]string
}

var denoReals = []denoReal{
	{name: "react", deps: map[string]string{"react": "^18.2.0", "react-dom": "^18.2.0", "react-redux": "^8.1.0", "@reduxjs/toolkit": "^1.9.5", "redux": "^4.2.1"},
		edits: map[string]map[string]string{
			"one":  {"react-redux": "^9.1.0"},
			"bulk": {"react": "^19.0.0", "react-dom": "^19.0.0", "react-redux": "^9.2.0", "@reduxjs/toolkit": "^2.5.0", "redux": "^5.0.1"},
			"down": {"react-redux": "8.0.5"}}},
	{name: "eslint", deps: map[string]string{"eslint": "^8.57.0", "@typescript-eslint/parser": "^7.18.0", "@typescript-eslint/eslint-plugin": "^7.18.0", "typescript": "~5.5.4", "eslint-plugin-react-hooks": "^4.6.0"},
		edits: map[string]map[string]string{
			"one":  {"eslint-plugin-react-hooks": "^5.1.0"},
			"bulk": {"eslint": "^9.17.0", "@typescript-eslint/parser": "^8.18.0", "@typescript-eslint/eslint-plugin": "^8.18.0", "typescript": "~5.7.2"},
			"down": {"typescript": "5.4.5"}}},
	{name: "vue", deps: map[string]string{"vue": "^3.4.0", "vue-router": "^4.3.0", "pinia": "^2.1.7", "typescript": "^5.4.0"},
		edits: map[string]map[string]string{
			"one":  {"pinia": "^2.3.0"},
			"bulk": {"vue": "^3.5.13", "vue-router": "^4.5.0", "pinia": "^3.0.0", "typescript": "~5.7.2"},
			"down": {"vue": "3.4.21"}}},
	{name: "mui", deps: map[string]string{"@mui/material": "^5.15.0", "@emotion/react": "^11.11.0", "@emotion/styled": "^11.11.0", "react": "^18.2.0", "react-dom": "^18.2.0", "@types/react": "^18.2.0"},
		edits: map[string]map[string]string{
			"one":  {"@mui/material": "^6.3.0"},
			"bulk": {"@mui/material": "^6.3.0", "react": "^19.0.0", "react-dom": "^19.0.0", "@types/react": "^19.0.0"},
			"down": {"@mui/material": "5.14.0"}}},
	{name: "vite", deps: map[string]string{"vite": "^5.4.0", "@vitejs/plugin-react": "^4.2.0", "vitest": "^2.1.0", "@vitest/coverage-v8": "^2.1.0", "sass": "^1.70.0"},
		edits: map[string]map[string]string{
			"one":  {"sass": "^1.83.0"},
			"bulk": {"vite": "^6.0.0", "vitest": "^3.0.0", "@vitest/coverage-v8": "^3.0.0"},
			"down": {"vite": "5.2.0"}}},
	{name: "svelte", deps: map[string]string{"svelte": "^4.2.0", "@sveltejs/vite-plugin-svelte": "^3.1.0", "vite": "^5.2.0", "svelte-check": "^3.6.0", "typescript": "^5.3.0"},
		edits: map[string]map[string]string{
			"one":  {"svelte-check": "^4.1.0"},
			"bulk": {"svelte": "^5.16.0", "@sveltejs/vite-plugin-svelte": "^5.0.0", "vite": "^6.0.0", "svelte-check": "^4.1.0"},
			"down": {"svelte": "4.2.0"}}},
	{name: "next", deps: map[string]string{"next": "^14.2.0", "react": "^18.3.0", "react-dom": "^18.3.0", "next-auth": "^4.24.0"},
		edits: map[string]map[string]string{
			"one":  {"next": "^15.1.0"},
			"bulk": {"next": "^15.1.0", "react": "^19.0.0", "react-dom": "^19.0.0"},
			"down": {"react": "18.2.0", "react-dom": "18.2.0"}}},
	{name: "babel", deps: map[string]string{"@babel/core": "^7.23.0", "@babel/preset-env": "^7.23.0", "babel-loader": "^9.1.0", "webpack": "^5.89.0", "webpack-cli": "^5.1.0"},
		edits: map[string]map[string]string{
			"one":  {"webpack-cli": "^6.0.0"},
			"bulk": {"@babel/core": "^7.26.0", "@babel/preset-env": "^7.26.0", "babel-loader": "^10.0.0", "webpack": "^5.97.0", "webpack-cli": "^6.0.0"},
			"down": {"@babel/core": "7.22.0"}}},
	{name: "storybook", deps: map[string]string{"@tanstack/react-query": "^5.17.0", "@tanstack/react-query-devtools": "^5.17.0", "react": "^18.2.0", "react-dom": "^18.2.0", "react-router-dom": "^6.21.0", "@testing-library/react": "^14.1.0"},
		edits: map[string]map[string]string{
			"one":  {"react-router-dom": "^7.1.0"},
			"bulk": {"react": "^19.0.0", "react-dom": "^19.0.0", "react-router-dom": "^7.1.0", "@testing-library/react": "^16.1.0"},
			"down": {"@tanstack/react-query": "5.17.0"}}},
	{name: "tailwind", deps: map[string]string{"tailwindcss": "^3.4.0", "postcss": "^8.4.0", "autoprefixer": "^10.4.0", "@tailwindcss/forms": "^0.5.7", "prettier": "^3.1.0", "prettier-plugin-tailwindcss": "^0.5.0"},
		edits: map[string]map[string]string{
			"one":  {"prettier-plugin-tailwindcss": "^0.6.0"},
			"bulk": {"postcss": "^8.5.0", "autoprefixer": "^10.4.20", "@tailwindcss/forms": "^0.5.9", "prettier": "^3.4.0", "prettier-plugin-tailwindcss": "^0.6.0"},
			"down": {"postcss": "8.4.31"}}},
	{name: "ws-npm", // package.json's workspaces, with a root package
		files: map[string]string{
			"package.json":              `{"name":"root","private":true,"workspaces":["packages/*"]}`,
			"packages/ui/package.json":  `{"name":"@w/ui","version":"1.0.0","peerDependencies":{"react":"*"}}`,
			"packages/app/package.json": `{"name":"@w/app","version":"1.0.0","devDependencies":{"@w/ui":"workspace:*"}}`,
		},
		deps: map[string]string{"typescript": "~5.5.4", "eslint": "^8.57.0", "packages/ui:react": "^18.2.0", "packages/ui:@mui/material": "^5.15.0", "packages/ui:@emotion/react": "^11.11.0", "packages/ui:@emotion/styled": "^11.11.0",
			"packages/app:react": "^18.2.0", "packages/app:react-dom": "^18.2.0", "packages/app:react-redux": "^8.1.0"},
		edits: map[string]map[string]string{
			"one":  {"packages/app:react-redux": "^9.1.0"},
			"bulk": {"eslint": "^9.17.0", "packages/ui:react": "^19.0.0", "packages/ui:@mui/material": "^6.3.0", "packages/app:react": "^19.0.0", "packages/app:react-dom": "^19.0.0", "packages/app:react-redux": "^9.2.0"},
			"down": {"packages/ui:@mui/material": "5.14.0"}}},
	{name: "ws-deno", // deno.json's workspace alone, members with their own deno.json
		files: map[string]string{
			"deno.json":        `{"workspace":["./api","./web"]}`,
			"api/package.json": `{"name":"api","version":"1.0.0"}`,
			"web/package.json": `{"name":"web","version":"1.0.0"}`,
			"web/deno.json":    `{"imports":{"zod":"npm:zod@^3.22.0","react":"npm:react@18"}}`,
		},
		deps: map[string]string{"api:express": "^4.18.0", "api:drizzle-orm": "^0.36.0", "api:postgres": "^3.4.0", "web:vite": "^5.4.0", "web:@vitejs/plugin-react": "^4.2.0", "web:react-dom": "^18.2.0"},
		edits: map[string]map[string]string{
			"one":  {"api:express": "^5.0.0"},
			"bulk": {"api:express": "^5.0.0", "api:drizzle-orm": "^0.38.0", "web:vite": "^6.0.0"},
			"down": {"web:vite": "5.2.0"}}},
	{name: "ws-both", // a root with packages of its own, members by glob in deno.json
		files: map[string]string{
			"deno.json":              `{"workspace":{"members":["libs/*"]},"imports":{"lodash":"npm:lodash@^4.17.20"}}`,
			"package.json":           `{"name":"root","private":true}`,
			"libs/lint/package.json": `{"name":"lint","version":"1.0.0"}`,
			"libs/view/package.json": `{"name":"view","version":"1.0.0"}`,
			"libs/empty/deno.json":   `{}`,
		},
		deps: map[string]string{"vue": "^3.4.0", "typescript": "~5.5.4", "libs/lint:eslint": "^8.57.0", "libs/lint:@typescript-eslint/parser": "^7.18.0", "libs/lint:@typescript-eslint/eslint-plugin": "^7.18.0",
			"libs/view:pinia": "^2.1.7", "libs/view:vue-router": "^4.3.0"},
		edits: map[string]map[string]string{
			"one":  {"typescript": "~5.7.2"},
			"bulk": {"vue": "^3.5.13", "typescript": "~5.7.2", "libs/lint:eslint": "^9.17.0", "libs/lint:@typescript-eslint/parser": "^8.18.0", "libs/lint:@typescript-eslint/eslint-plugin": "^8.18.0", "libs/view:pinia": "^3.0.0"},
			"down": {"libs/view:pinia": "2.1.0"}}},
	{name: "ws-catalog", // versions from the root's catalog, and two majors side by side
		files: map[string]string{
			"package.json":          `{"name":"root","private":true,"workspaces":["apps/*"],"catalog":{"@tanstack/react-query":"^5.17.0"}}`,
			"apps/old/package.json": `{"name":"old","version":"1.0.0"}`,
			"apps/new/package.json": `{"name":"new","version":"1.0.0"}`,
		},
		deps: map[string]string{"apps/old:react": "^17.0.0", "apps/old:react-dom": "^17.0.0", "apps/old:@tanstack/react-query": "^4.36.0", "apps/new:react": "^18.2.0", "apps/new:react-dom": "^18.2.0", "apps/new:@tanstack/react-query": "catalog:"},
		edits: map[string]map[string]string{
			"one":  {"apps/old:@tanstack/react-query": "^5.17.0"},
			"bulk": {"apps/old:react": "^18.3.0", "apps/old:react-dom": "^18.3.0", "apps/new:react": "^19.0.0", "apps/new:react-dom": "^19.0.0"},
			"down": {"apps/new:react": "18.2.0", "apps/new:react-dom": "18.2.0"}}},
}

func (p denoReal) at(edited map[string]string) map[string]string {
	deps := maps.Clone(p.deps)
	maps.Copy(deps, edited)
	folders := map[string]map[string]string{}
	for key, rng := range deps {
		folder, name, ok := strings.Cut(key, ":")
		if !ok {
			folder, name = "", key
		}
		if folders[folder] == nil {
			folders[folder] = map[string]string{}
		}
		folders[folder][name] = rng
	}
	files := maps.Clone(p.files)
	if files == nil {
		files = map[string]string{}
	}
	for folder, deps := range folders {
		path := filepath.Join(folder, "package.json")
		pkg := map[string]any{}
		if have := files[path]; have != "" {
			json.Unmarshal([]byte(have), &pkg)
		}
		pkg["dependencies"] = deps
		data, _ := json.Marshal(pkg)
		files[path] = string(data) + "\n"
	}
	return files
}

// TestDenoRealProjects writes deno.lock for projects of public packages
// after an edit, and compares it with what deno install writes.
func TestDenoRealProjects(t *testing.T) {
	if os.Getenv("GUGET_ORACLE_REAL") == "" {
		t.Skip("set GUGET_ORACLE_REAL=1 to compare real projects with deno")
	}
	only := os.Getenv("GUGET_ORACLE_ONLY")
	for _, p := range denoReals {
		if !strings.Contains(p.name, only) {
			continue
		}
		t.Run(p.name, func(t *testing.T) {
			t.Parallel()
			start := t.TempDir()
			writeScenarioFiles(t, filepath.Join(start, "x"), p.at(nil))
			denoBatch(t, start, "", "")
			lock0, err := os.ReadFile(filepath.Join(start, "x", "deno.lock"))
			if err != nil {
				log, _ := os.ReadFile(filepath.Join(start, "x", "log"))
				t.Fatalf("%v\n%s", err, log)
			}
			// deno and guget at the same time, so both read the registry
			// as it is now.
			theirs, ours := t.TempDir(), t.TempDir()
			for name, edited := range p.edits {
				writeScenarioFiles(t, filepath.Join(theirs, name), p.at(edited))
				writeScenarioFiles(t, filepath.Join(theirs, name), map[string]string{"deno.lock": string(lock0)})
			}
			type result struct{ text, why string }
			got := map[string]result{}
			var wg sync.WaitGroup
			wg.Go(func() {
				for name, edited := range p.edits {
					dir := filepath.Join(ours, name)
					writeScenarioFiles(t, dir, p.at(nil))
					writeScenarioFiles(t, dir, map[string]string{"deno.lock": string(lock0)})
					var changes []edit.Change
					for file, text := range p.at(edited) {
						if before := p.at(nil)[file]; before != text {
							changes = append(changes, edit.Change{Path: filepath.Join(dir, file), Before: []byte(before), After: []byte(text)})
						}
					}
					a := New(Options{HTTP: http.DefaultClient, Home: t.TempDir(), Env: envMap(nil)})
					change, _, ok, why, err := a.WriteLock(context.Background(), filepath.Join(dir, "deno.lock"), changes, nil)
					if err != nil {
						why = "error: " + err.Error()
					} else if ok {
						why = ""
					}
					text := string(lock0)
					if change.Path != "" {
						text = string(change.After)
					}
					got[name] = result{text, why}
				}
			})
			denoBatch(t, theirs, "", "")
			wg.Wait()
			for name, edited := range p.edits {
				if got[name].why != "" {
					t.Logf("RESULT %s/%s left: %s", p.name, name, got[name].why)
					os.RemoveAll(filepath.Join(ours, name))
					continue
				}
				if status, _ := os.ReadFile(filepath.Join(theirs, name, "status")); strings.TrimSpace(string(status)) != "ok" {
					log, _ := os.ReadFile(filepath.Join(theirs, name, "log"))
					t.Errorf("RESULT %s/%s deno failed:\n%s", p.name, name, log)
					continue
				}
				want, _ := os.ReadFile(filepath.Join(theirs, name, "deno.lock"))
				if got[name].text != string(want) {
					t.Errorf("RESULT %s/%s differs from deno:\n%s", p.name, name, lockDiff(string(want), got[name].text))
				} else {
					t.Logf("RESULT %s/%s same, %d packages", p.name, name, strings.Count(got[name].text, `"integrity"`))
				}
				writeScenarioFiles(t, filepath.Join(ours, name), p.at(edited))
				writeScenarioFiles(t, filepath.Join(ours, name), map[string]string{"deno.lock": got[name].text})
			}
			denoBatch(t, ours, "", "--frozen")
			for name := range p.edits {
				status, err := os.ReadFile(filepath.Join(ours, name, "status"))
				if err == nil && strings.TrimSpace(string(status)) != "ok" {
					log, _ := os.ReadFile(filepath.Join(ours, name, "log"))
					t.Errorf("%s/%s: deno install --frozen:\n%s", p.name, name, log)
				}
			}
		})
	}
}
