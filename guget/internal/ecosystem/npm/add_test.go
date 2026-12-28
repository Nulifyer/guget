package npm

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// toolFiles are the files that make Load pick each tool for a project in
// the directory.
var toolFiles = map[string]map[string]string{
	"npm":   {"package-lock.json": `{"lockfileVersion":3,"packages":{}}`},
	"pnpm":  {"pnpm-lock.yaml": "lockfileVersion: '9.0'\n"},
	"yarn":  {"yarn.lock": "# yarn lockfile v1\n"},
	"berry": {"yarn.lock": "__metadata:\n  version: 8\n", ".yarnrc.yml": "nodeLinker: node-modules\n"},
	"bun":   {"bun.lock": `{"lockfileVersion":1,"workspaces":{"":{}},"packages":{}}`},
}

// toolProject writes files and a tool's marker files to a new directory
// and loads the project whose manifest is manifest (default package.json).
func toolProject(t *testing.T, tool string, files map[string]string, manifest ...string) (*Adapter, ecosystem.Project) {
	t.Helper()
	dir := t.TempDir()
	all := map[string]string{}
	for k, v := range toolFiles[tool] {
		all[k] = v
	}
	for k, v := range files {
		all[k] = v
	}
	writeFiles(t, dir, all)
	a := New(Options{Home: t.TempDir(), Env: func(string) string { return "" }})
	projects := loadDir(t, a, dir)
	want := "package.json"
	if len(manifest) > 0 {
		want = manifest[0]
	}
	p, ok := projects[want]
	if !ok {
		t.Fatalf("no project %s in %v", want, projects)
	}
	return a, p
}

// applied returns each changed file's new content, by base name.
func applied(t *testing.T, changes []edit.Change) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, c := range changes {
		out[filepath.Base(c.Path)] = string(c.After)
	}
	return out
}

const sortedDeps = `{
  "name": "p",
  "version": "1.0.0",
  "dependencies": {
    "alpha": "^1.0.0",
    "zeta": "^1.0.0"
  }
}
`

func TestAddDependencyWritesTheSavePrefixInSortedPlace(t *testing.T) {
	for _, tool := range []string{"npm", "pnpm", "yarn", "berry", "bun"} {
		t.Run(tool, func(t *testing.T) {
			a, p := toolProject(t, tool, map[string]string{"package.json": sortedDeps})
			changes, err := a.AddDependency(context.Background(), nil, p, "left-pad", "1.3.0", "dependencies")
			if err != nil {
				t.Fatal(err)
			}
			want := strings.Replace(sortedDeps, `    "alpha": "^1.0.0",`+"\n", `    "alpha": "^1.0.0",`+"\n"+`    "left-pad": "^1.3.0",`+"\n", 1)
			if got := applied(t, changes)["package.json"]; got != want {
				t.Errorf("got:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

func TestAddDependencyCreatesASectionAtTheEnd(t *testing.T) {
	a, p := toolProject(t, "npm", map[string]string{"package.json": sortedDeps})
	changes, err := a.AddDependency(context.Background(), nil, p, "@corp/thing", "2.0.0-beta.1", "devDependencies")
	if err != nil {
		t.Fatal(err)
	}
	want := strings.TrimSuffix(sortedDeps, "\n}\n") + ",\n  \"devDependencies\": {\n    \"@corp/thing\": \"^2.0.0-beta.1\"\n  }\n}\n"
	if got := applied(t, changes)["package.json"]; got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestAddDependencyKeepsTheFileLayout(t *testing.T) {
	for name, tc := range map[string]struct{ before, after string }{
		"tabs and CRLF": {
			"{\r\n\t\"name\": \"p\",\r\n\t\"dependencies\": {\r\n\t\t\"zeta\": \"1.0.0\"\r\n\t}\r\n}\r\n",
			"{\r\n\t\"name\": \"p\",\r\n\t\"dependencies\": {\r\n\t\t\"mid\": \"^1.0.0\",\r\n\t\t\"zeta\": \"1.0.0\"\r\n\t}\r\n}\r\n",
		},
		"empty section": {
			"{\n    \"name\": \"p\",\n    \"dependencies\": {}\n}",
			"{\n    \"name\": \"p\",\n    \"dependencies\": {\n        \"mid\": \"^1.0.0\"\n    }\n}",
		},
		"append after the last entry": {
			"{\n  \"dependencies\": {\n    \"alpha\": \"1\"\n  }\n}\n",
			"{\n  \"dependencies\": {\n    \"alpha\": \"1\",\n    \"mid\": \"^1.0.0\"\n  }\n}\n",
		},
		"new section in a CRLF file": {
			"{\r\n  \"name\": \"p\"\r\n}\r\n",
			"{\r\n  \"name\": \"p\",\r\n  \"dependencies\": {\r\n    \"mid\": \"^1.0.0\"\r\n  }\r\n}\r\n",
		},
		"one-line file": {
			`{"name":"p","dependencies":{"zeta":"1"}}`,
			`{"name":"p","dependencies":{"mid":"^1.0.0","zeta":"1"}}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			a, p := toolProject(t, "npm", map[string]string{"package.json": tc.before})
			changes, err := a.AddDependency(context.Background(), nil, p, "mid", "1.0.0", "dependencies")
			if err != nil {
				t.Fatal(err)
			}
			if got := applied(t, changes)["package.json"]; got != tc.after {
				t.Errorf("got:\n%q\nwant:\n%q", got, tc.after)
			}
		})
	}
}

func TestAddDependencyRefusesAnExistingDeclaration(t *testing.T) {
	a, p := toolProject(t, "npm", map[string]string{"package.json": sortedDeps})
	if _, err := a.AddDependency(context.Background(), nil, p, "alpha", "2.0.0", "dependencies"); err == nil || !strings.Contains(err.Error(), "already declares alpha") {
		t.Fatalf("err = %v", err)
	}
	for _, bad := range [][3]string{{"alpha beta", "1.0.0", "dependencies"}, {"mid", "latest", "dependencies"}, {"mid", "1.0.0", "bundledDependencies"}, {"@corp", "1.0.0", "dependencies"}} {
		if _, err := a.AddDependency(context.Background(), nil, p, bad[0], bad[1], bad[2]); err == nil {
			t.Errorf("AddDependency%v succeeded", bad)
		}
	}
}

// TestAddDependencyMovesBetweenSectionsLikeTheTool records each tool's
// rules, verified against npm 11, pnpm 12, yarn 1.22 and 4.19, and bun 1.4.
func TestAddDependencyMovesBetweenSectionsLikeTheTool(t *testing.T) {
	const start = `{
  "dependencies": {
    "alpha": "^1.0.0",
    "zeta": "^1.0.0"
  },
  "devDependencies": {
    "mid": "^1.0.0"
  },
  "optionalDependencies": {
    "opt": "^1.0.0"
  }
}
`
	type sections map[string][]string // section -> "name spec"
	for _, tc := range []struct {
		tool, name, kind string
		version          string // default 1.0.0
		want             sections
		refused          bool
	}{
		{tool: "npm", name: "alpha", kind: "devDependencies", want: sections{"dependencies": {"zeta ^1.0.0"}, "devDependencies": {"alpha ^1.0.0", "mid ^1.0.0"}, "optionalDependencies": {"opt ^1.0.0"}}},
		{tool: "npm", name: "mid", kind: "dependencies", want: sections{"dependencies": {"alpha ^1.0.0", "mid ^1.0.0", "zeta ^1.0.0"}, "optionalDependencies": {"opt ^1.0.0"}}},
		{tool: "npm", name: "zeta", kind: "peerDependencies", want: sections{"dependencies": {"alpha ^1.0.0"}, "devDependencies": {"mid ^1.0.0"}, "optionalDependencies": {"opt ^1.0.0"}, "peerDependencies": {"zeta ^1.0.0"}}},
		{tool: "npm", name: "mid", kind: "peerDependencies", want: sections{"dependencies": {"alpha ^1.0.0", "zeta ^1.0.0"}, "devDependencies": {"mid ^1.0.0"}, "optionalDependencies": {"opt ^1.0.0"}, "peerDependencies": {"mid ^1.0.0"}}},
		{tool: "pnpm", name: "opt", kind: "devDependencies", want: sections{"dependencies": {"alpha ^1.0.0", "zeta ^1.0.0"}, "devDependencies": {"mid ^1.0.0", "opt ^1.0.0"}}},
		{tool: "pnpm", name: "mid", kind: "dependencies", version: "1.3.0", want: sections{"dependencies": {"alpha ^1.0.0", "mid ^1.0.0", "zeta ^1.0.0"}, "optionalDependencies": {"opt ^1.0.0"}}},
		{tool: "npm", name: "mid", kind: "dependencies", version: "1.3.0", want: sections{"dependencies": {"alpha ^1.0.0", "mid ^1.3.0", "zeta ^1.0.0"}, "optionalDependencies": {"opt ^1.0.0"}}},
		{tool: "pnpm", name: "alpha", kind: "peerDependencies", want: sections{"dependencies": {"zeta ^1.0.0"}, "devDependencies": {"alpha ^1.0.0", "mid ^1.0.0"}, "optionalDependencies": {"opt ^1.0.0"}, "peerDependencies": {"alpha ^1.0.0"}}},
		{tool: "pnpm", name: "new", kind: "peerDependencies", want: sections{"dependencies": {"alpha ^1.0.0", "zeta ^1.0.0"}, "devDependencies": {"mid ^1.0.0", "new ^1.0.0"}, "optionalDependencies": {"opt ^1.0.0"}, "peerDependencies": {"new ^1.0.0"}}},
		{tool: "bun", name: "opt", kind: "peerDependencies", want: sections{"dependencies": {"alpha ^1.0.0", "zeta ^1.0.0"}, "devDependencies": {"mid ^1.0.0"}, "peerDependencies": {"opt ^1.0.0"}}},
		{tool: "bun", name: "mid", kind: "dependencies", refused: true},
		{tool: "yarn", name: "alpha", kind: "devDependencies", refused: true},
		{tool: "yarn", name: "opt", kind: "peerDependencies", refused: true},
		{tool: "berry", name: "alpha", kind: "devDependencies", refused: true},
		{tool: "berry", name: "mid", kind: "dependencies", refused: true},
		{tool: "berry", name: "mid", kind: "peerDependencies", want: sections{"dependencies": {"alpha ^1.0.0", "zeta ^1.0.0"}, "devDependencies": {"mid ^1.0.0"}, "optionalDependencies": {"opt ^1.0.0"}, "peerDependencies": {"mid *"}}},
		{tool: "berry", name: "zeta", kind: "optionalDependencies", want: sections{"dependencies": {"alpha ^1.0.0"}, "devDependencies": {"mid ^1.0.0"}, "optionalDependencies": {"opt ^1.0.0", "zeta ^1.0.0"}}},
	} {
		t.Run(tc.tool+" "+tc.name+" "+tc.kind, func(t *testing.T) {
			a, p := toolProject(t, tc.tool, map[string]string{"package.json": start})
			version := tc.version
			if version == "" {
				version = "1.0.0"
			}
			changes, err := a.AddDependency(context.Background(), nil, p, tc.name, version, tc.kind)
			if tc.refused {
				if err == nil || !strings.Contains(err.Error(), "first") {
					t.Fatalf("err = %v, want a refusal", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			m, err := parseManifest("package.json", []byte(applied(t, changes)["package.json"]))
			if err != nil {
				t.Fatal(err)
			}
			got := sections{}
			for _, s := range dependencySections {
				for _, n := range m.order[s] {
					got[s] = append(got[s], n+" "+m.sections[s][n])
				}
			}
			for s := range tc.want {
				sort.Strings(tc.want[s])
			}
			if !equalSections(got, tc.want) {
				t.Errorf("got %v\nwant %v", got, tc.want)
			}
		})
	}
}

func equalSections(a, b map[string][]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if strings.Join(v, ",") != strings.Join(b[k], ",") {
			return false
		}
	}
	return true
}

func TestSavePrefixFollowsEachToolsSettings(t *testing.T) {
	for _, tc := range []struct {
		tool  string
		files map[string]string
		want  string
	}{
		{"npm", map[string]string{".npmrc": "save-prefix=~\n"}, "~1.3.0"},
		{"npm", map[string]string{".npmrc": "save-exact=true\nsave-prefix=~\n"}, "1.3.0"},
		{"pnpm", map[string]string{".npmrc": "save-prefix=~\n"}, "^1.3.0"},
		{"pnpm", map[string]string{"pnpm-workspace.yaml": "savePrefix: '~'\n"}, "~1.3.0"},
		{"pnpm", map[string]string{"pnpm-workspace.yaml": "saveExact: true\n"}, "1.3.0"},
		{"pnpm", map[string]string{".npmrc": "save-exact=true\n", "package.json": `{"packageManager":"pnpm@9.15.0"}`}, "1.3.0"},
		{"yarn", map[string]string{".npmrc": "save-prefix=~\n"}, "^1.3.0"},
		{"yarn", map[string]string{".npmrc": "save-exact=true\n"}, "1.3.0"},
		{"yarn", map[string]string{".yarnrc": "save-prefix \"~\"\n"}, "~1.3.0"},
		{"berry", map[string]string{".yarnrc.yml": "defaultSemverRangePrefix: \"~\"\n"}, "~1.3.0"},
		{"berry", map[string]string{".yarnrc.yml": "defaultSemverRangePrefix: \"\"\n"}, "1.3.0"},
		{"bun", map[string]string{".npmrc": "save-prefix=~\n"}, "^1.3.0"},
		{"bun", map[string]string{"bunfig.toml": "[install]\nexact = true\n"}, "1.3.0"},
		{"bun", map[string]string{".npmrc": "save-exact=true\n"}, "1.3.0"},
	} {
		files := map[string]string{"package.json": `{"name":"p"}`}
		for k, v := range tc.files {
			files[k] = v
		}
		a, p := toolProject(t, tc.tool, files)
		changes, err := a.AddDependency(context.Background(), nil, p, "left-pad", "1.3.0", "dependencies")
		if err != nil {
			t.Fatal(err)
		}
		m, _ := parseManifest("package.json", []byte(applied(t, changes)["package.json"]))
		if got := m.sections["dependencies"]["left-pad"]; got != tc.want {
			t.Errorf("%s %v: %q, want %q", tc.tool, tc.files, got, tc.want)
		}
	}
}

func TestAddDependencySortsLikeTheTool(t *testing.T) {
	const start = "{\n  \"dependencies\": {\n    \"alpha\": \"1\",\n    \"zeta\": \"1\"\n  }\n}\n"
	order := func(tool string) string {
		a, p := toolProject(t, tool, map[string]string{"package.json": start})
		data := start
		for _, name := range []string{"alpha_beta", "alpha-beta", "@corp/thing", "alpha.js"} {
			if err := os.WriteFile(p.Manifest, []byte(data), 0o644); err != nil {
				t.Fatal(err)
			}
			changes, err := a.AddDependency(context.Background(), nil, p, name, "1.0.0", "dependencies")
			if err != nil {
				t.Fatal(err)
			}
			data = string(changes[0].After)
		}
		m, _ := parseManifest("package.json", []byte(data))
		return strings.Join(m.order["dependencies"], " ")
	}
	if got, want := order("npm"), "@corp/thing alpha alpha_beta alpha-beta alpha.js zeta"; got != want {
		t.Errorf("npm: %s, want %s", got, want)
	}
	if got, want := order("pnpm"), "@corp/thing alpha alpha-beta alpha.js alpha_beta zeta"; got != want {
		t.Errorf("pnpm: %s, want %s", got, want)
	}
}

func TestLocaleCompareMatchesNode(t *testing.T) {
	// Node 26: [...].sort((a, b) => a.localeCompare(b, "en")).
	want := "a_b a-b a!b a.b a'b a(b a@b a*b a/b a+b a=b a~b a$b a1 ab aB Ab"
	names := strings.Fields(want)
	shuffled := append([]string{}, names...)
	sort.Strings(shuffled)
	sort.SliceStable(shuffled, func(i, j int) bool { return localeCompare(shuffled[i], shuffled[j]) < 0 })
	if got := strings.Join(shuffled, " "); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestAddDependencyUsesPnpmCatalogs(t *testing.T) {
	const pkg = "{\n  \"name\": \"p\",\n  \"dependencies\": {\n    \"zeta\": \"^1.0.0\"\n  }\n}\n"
	for _, tc := range []struct {
		name, workspace, version string
		spec, workspaceAfter     string
		err                      string
	}{
		{name: "entry allows the version", workspace: "catalog:\n  mid: ^1.0.0\n", version: "1.2.0", spec: "catalog:"},
		{name: "entry does not allow it", workspace: "catalog:\n  mid: ~1.0.0\n", version: "1.2.0", spec: "^1.2.0"},
		{name: "strict refuses", workspace: "catalog:\n  mid: ~1.0.0\ncatalogMode: strict\n", version: "1.2.0", err: "catalogMode: strict"},
		{name: "manual leaves a missing entry alone", workspace: "catalog:\n  alpha: ^1.0.0\n", version: "1.0.0", spec: "^1.0.0"},
		{
			name: "prefer adds a missing entry in order", workspace: "catalog:\n  alpha: ^1.0.0\n  zeta: ^1.0.0\n  # end\ncatalogMode: prefer\n",
			version: "1.0.0", spec: "catalog:", workspaceAfter: "catalog:\n  alpha: ^1.0.0\n  mid: ^1.0.0\n  zeta: ^1.0.0\n  # end\ncatalogMode: prefer\n",
		},
		{
			name: "strict creates the catalog after packages", workspace: "packages:\n  - 'packages/*'\n\ncatalogMode: strict\n",
			version: "1.0.0", spec: "catalog:", workspaceAfter: "packages:\n  - 'packages/*'\n\ncatalog:\n  mid: ^1.0.0\ncatalogMode: strict\n",
		},
		{
			name: "saveCatalogName picks a named catalog", workspace: "catalog:\n  zeta: ^1.0.0\ncatalogMode: strict\nsaveCatalogName: tools\n",
			version: "1.0.0", spec: "catalog:tools", workspaceAfter: "catalog:\n  zeta: ^1.0.0\ncatalogMode: strict\ncatalogs:\n  tools:\n    mid: ^1.0.0\nsaveCatalogName: tools\n",
		},
		{
			name: "keeps CRLF and indentation", workspace: "catalog:\r\n    \"zeta\": \"^1.0.0\"\r\ncatalogMode: strict\r\n",
			version: "1.0.0", spec: "catalog:", workspaceAfter: "catalog:\r\n    mid: ^1.0.0\r\n    \"zeta\": \"^1.0.0\"\r\ncatalogMode: strict\r\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, p := toolProject(t, "pnpm", map[string]string{"package.json": pkg, "pnpm-workspace.yaml": tc.workspace})
			changes, err := a.AddDependency(context.Background(), nil, p, "mid", tc.version, "dependencies")
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err = %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			files := applied(t, changes)
			m, _ := parseManifest("package.json", []byte(files["package.json"]))
			if got := m.sections["dependencies"]["mid"]; got != tc.spec {
				t.Errorf("spec %q, want %q", got, tc.spec)
			}
			if got := files["pnpm-workspace.yaml"]; got != tc.workspaceAfter {
				t.Errorf("pnpm-workspace.yaml:\n%q\nwant:\n%q", got, tc.workspaceAfter)
			}
		})
	}
}

func TestAddDependencyQuotesScopedCatalogKeys(t *testing.T) {
	a, p := toolProject(t, "pnpm", map[string]string{"package.json": `{"name":"p"}`, "pnpm-workspace.yaml": "catalogMode: strict\n"})
	changes, err := a.AddDependency(context.Background(), nil, p, "@corp/thing", "1.5.0", "devDependencies")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := applied(t, changes)["pnpm-workspace.yaml"], "catalog:\n  '@corp/thing': ^1.5.0\ncatalogMode: strict\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestAddDependencyUsesBunCatalog(t *testing.T) {
	const pkg = `{
  "name": "p",
  "workspaces": {
    "packages": [],
    "catalog": {
      "mid": "^1.0.0"
    }
  },
  "dependencies": {
    "zeta": "^1.0.0"
  }
}
`
	a, p := toolProject(t, "bun", map[string]string{"package.json": pkg})
	for version, want := range map[string]string{"1.4.0": "catalog:", "2.0.0": "^2.0.0"} {
		changes, err := a.AddDependency(context.Background(), nil, p, "mid", version, "dependencies")
		if err != nil {
			t.Fatal(err)
		}
		m, _ := parseManifest("package.json", []byte(applied(t, changes)["package.json"]))
		if got := m.sections["dependencies"]["mid"]; got != want {
			t.Errorf("%s: %q, want %q", version, got, want)
		}
	}
}

func TestAddDependencyWritesTheWorkspaceMember(t *testing.T) {
	a, p := toolProject(t, "npm", map[string]string{
		"package.json":              `{"name":"root","workspaces":["packages/*"]}`,
		"packages/app/package.json": "{\n  \"name\": \"app\"\n}\n",
	}, "packages/app/package.json")
	changes, err := a.AddDependency(context.Background(), nil, p, "mid", "1.0.0", "dependencies")
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 1 || !strings.HasSuffix(changes[0].Path, filepath.Join("packages", "app", "package.json")) {
		t.Fatalf("changes = %v", changes)
	}
}

func removeAt(t *testing.T, a *Adapter, p ecosystem.Project, kind, name string) map[string]string {
	t.Helper()
	for i, d := range p.Dependencies {
		if d.Name == name && d.Kind == kind {
			changes, err := a.RemoveDependency(context.Background(), nil, p, i)
			if err != nil {
				t.Fatal(err)
			}
			return applied(t, changes)
		}
	}
	t.Fatalf("no %s %s", kind, name)
	return nil
}

func TestRemoveDependencyKeepsTheLayout(t *testing.T) {
	const start = "{\n  \"name\": \"p\",\n  \"dependencies\": {\n    \"alpha\": \"^1.0.0\",\n    \"mid\": \"^1.0.0\",\n    \"zeta\": \"^1.0.0\"\n  },\n  \"devDependencies\": {\n    \"dev\": \"1.0.0\"\n  }\n}\n"
	for name, want := range map[string]string{
		"alpha": "{\n  \"name\": \"p\",\n  \"dependencies\": {\n    \"mid\": \"^1.0.0\",\n    \"zeta\": \"^1.0.0\"\n  },\n  \"devDependencies\": {\n    \"dev\": \"1.0.0\"\n  }\n}\n",
		"mid":   "{\n  \"name\": \"p\",\n  \"dependencies\": {\n    \"alpha\": \"^1.0.0\",\n    \"zeta\": \"^1.0.0\"\n  },\n  \"devDependencies\": {\n    \"dev\": \"1.0.0\"\n  }\n}\n",
		"zeta":  "{\n  \"name\": \"p\",\n  \"dependencies\": {\n    \"alpha\": \"^1.0.0\",\n    \"mid\": \"^1.0.0\"\n  },\n  \"devDependencies\": {\n    \"dev\": \"1.0.0\"\n  }\n}\n",
	} {
		a, p := toolProject(t, "npm", map[string]string{"package.json": start})
		if got := removeAt(t, a, p, "dependencies", name)["package.json"]; got != want {
			t.Errorf("remove %s:\n%s\nwant:\n%s", name, got, want)
		}
	}
}

func TestRemoveDependencyDropsAnEmptySectionExceptYarn1(t *testing.T) {
	const start = "{\n  \"name\": \"p\",\n  \"devDependencies\": {\n    \"dev\": \"1.0.0\"\n  },\n  \"peerDependencies\": {\n    \"peer\": \"^1.0.0\"\n  },\n  \"peerDependenciesMeta\": {\n    \"peer\": {\n      \"optional\": true\n    }\n  }\n}\n"
	for tool, want := range map[string][2]string{
		"npm":   {"{\n  \"name\": \"p\",\n  \"peerDependencies\": {\n    \"peer\": \"^1.0.0\"\n  },\n  \"peerDependenciesMeta\": {\n    \"peer\": {\n      \"optional\": true\n    }\n  }\n}\n", "{\n  \"name\": \"p\",\n  \"devDependencies\": {\n    \"dev\": \"1.0.0\"\n  },\n  \"peerDependenciesMeta\": {\n    \"peer\": {\n      \"optional\": true\n    }\n  }\n}\n"},
		"berry": {"{\n  \"name\": \"p\",\n  \"peerDependencies\": {\n    \"peer\": \"^1.0.0\"\n  },\n  \"peerDependenciesMeta\": {\n    \"peer\": {\n      \"optional\": true\n    }\n  }\n}\n", "{\n  \"name\": \"p\",\n  \"devDependencies\": {\n    \"dev\": \"1.0.0\"\n  }\n}\n"},
		"bun":   {"{\n  \"name\": \"p\",\n  \"peerDependencies\": {\n    \"peer\": \"^1.0.0\"\n  },\n  \"peerDependenciesMeta\": {\n    \"peer\": {\n      \"optional\": true\n    }\n  }\n}\n", "{\n  \"name\": \"p\",\n  \"devDependencies\": {\n    \"dev\": \"1.0.0\"\n  },\n  \"peerDependenciesMeta\": {\n    \"peer\": {\n      \"optional\": true\n    }\n  }\n}\n"},
		"yarn":  {"{\n  \"name\": \"p\",\n  \"devDependencies\": {},\n  \"peerDependencies\": {\n    \"peer\": \"^1.0.0\"\n  },\n  \"peerDependenciesMeta\": {\n    \"peer\": {\n      \"optional\": true\n    }\n  }\n}\n", "{\n  \"name\": \"p\",\n  \"devDependencies\": {\n    \"dev\": \"1.0.0\"\n  },\n  \"peerDependencies\": {},\n  \"peerDependenciesMeta\": {\n    \"peer\": {\n      \"optional\": true\n    }\n  }\n}\n"},
	} {
		a, p := toolProject(t, tool, map[string]string{"package.json": start})
		if got := removeAt(t, a, p, "devDependencies", "dev")["package.json"]; got != want[0] {
			t.Errorf("%s remove dev:\n%s\nwant:\n%s", tool, got, want[0])
		}
		if got := removeAt(t, a, p, "peerDependencies", "peer")["package.json"]; got != want[1] {
			t.Errorf("%s remove peer:\n%s\nwant:\n%s", tool, got, want[1])
		}
	}
}

func TestRemoveDependencyRefusesAStaleOrReferencedDeclaration(t *testing.T) {
	a, p := toolProject(t, "npm", map[string]string{"package.json": `{"dependencies":{"foo":"^1.0.0"},"overrides":{"bar":{"foo":"$foo"}}}`})
	if _, err := a.RemoveDependency(context.Background(), nil, p, 0); err == nil || !strings.Contains(err.Error(), "$foo") {
		t.Fatalf("err = %v", err)
	}
	a, p = toolProject(t, "npm", map[string]string{"package.json": `{"dependencies":{"foo":"^1.0.0"}}`})
	if err := os.WriteFile(p.Manifest, []byte(`{"dependencies":{"foo":"^2.0.0"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := a.RemoveDependency(context.Background(), nil, p, 0); err == nil || !strings.Contains(err.Error(), "changed since") {
		t.Fatalf("err = %v", err)
	}
	if _, err := a.RemoveDependency(context.Background(), nil, p, 5); err == nil {
		t.Fatal("an index out of range must fail")
	}
}

func TestRemoveDependencyKeepsOrPrunesPnpmCatalogEntries(t *testing.T) {
	files := func(prune string) map[string]string {
		return map[string]string{
			"package.json":              "{\n  \"name\": \"root\",\n  \"dependencies\": {\n    \"alpha\": \"catalog:\",\n    \"zeta\": \"catalog:\"\n  }\n}\n",
			"packages/app/package.json": "{\n  \"name\": \"app\",\n  \"dependencies\": {\n    \"zeta\": \"catalog:default\"\n  }\n}\n",
			"pnpm-workspace.yaml":       "packages:\n  - packages/*\ncatalog:\n  alpha: ^1.0.0\n  zeta: ^1.0.0\n  # end\n" + prune,
		}
	}
	a, p := toolProject(t, "pnpm", files(""))
	if got := removeAt(t, a, p, "dependencies", "alpha"); got["pnpm-workspace.yaml"] != "" {
		t.Errorf("without catalogPrune the entry stays, got %q", got["pnpm-workspace.yaml"])
	}
	a, p = toolProject(t, "pnpm", files("catalogPrune: true\n"))
	if got, want := removeAt(t, a, p, "dependencies", "alpha")["pnpm-workspace.yaml"], "packages:\n  - packages/*\ncatalog:\n  zeta: ^1.0.0\n  # end\ncatalogPrune: true\n"; got != want {
		t.Errorf("pruned:\n%q\nwant\n%q", got, want)
	}
	if got := removeAt(t, a, p, "dependencies", "zeta"); got["pnpm-workspace.yaml"] != "" {
		t.Errorf("app still uses zeta, got %q", got["pnpm-workspace.yaml"])
	}
	a, p = toolProject(t, "pnpm", map[string]string{
		"package.json":        `{"name":"root","dependencies":{"alpha":"catalog:"}}`,
		"pnpm-workspace.yaml": "catalog:\n  alpha: ^1.0.0\ncleanupUnusedCatalogs: true\n",
	})
	if got, want := removeAt(t, a, p, "dependencies", "alpha")["pnpm-workspace.yaml"], "cleanupUnusedCatalogs: true\n"; got != want {
		t.Errorf("last entry: %q, want %q", got, want)
	}
}
