package main

import (
	"cmp"
	"context"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/maven"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

// planRows are rows as text: file, operation, package, version, and the
// property with the packages it also sets.
func planRows(root string, rows []nuget.PlanRow) string {
	var out []string
	for _, row := range rows {
		text := strings.Join([]string{relOrAbs(root, row.Path), row.Operation, row.Package, cmp.Or(row.Version, "-")}, " ")
		if row.Property != "" {
			text += " " + row.Property + " (" + row.SharedWith + ")"
		}
		out = append(out, filepath.ToSlash(text))
	}
	return strings.Join(out, " | ")
}

// listedPackages is an adapter whose registry has only versions of each package.
type listedPackages struct {
	ecosystem.PackageManager
	versions []ecosystem.PublishedVersion
}

func (l *listedPackages) Package(_ context.Context, _ ecosystem.Project, name string) (ecosystem.PackageInfo, error) {
	return ecosystem.PackageInfo{Name: name, Versions: l.versions}, nil
}

// mavenCentral is the Maven adapter with a repository that has 1.0.0 and
// 1.0.5 of every library, and no advisories.
func mavenCentral(t *testing.T) *maven.Adapter {
	t.Helper()
	srv := serveHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost:
			io.WriteString(w, `{"results":[]}`)
		case strings.HasSuffix(r.URL.Path, "/maven-metadata.xml"):
			io.WriteString(w, `<metadata><versioning><versions><version>1.0.0</version><version>1.0.5</version></versions></versioning></metadata>`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return maven.New(maven.Options{Central: srv.URL + "/central/", Google: srv.URL + "/google/", PluginPortal: srv.URL + "/portal/",
		OSV: osv.New(osv.Options{API: srv.URL}), MavenSettings: filepath.Join(t.TempDir(), "settings.xml")})
}

// The plan rows of every ecosystem name the property a version is in, and
// the file for several projects an add writes a version to.
func TestPlanRowsNameWhereTheVersionIs(t *testing.T) {
	for _, test := range []struct {
		name  string
		files map[string]string
		args  []string
		want  string
	}{
		{"a Maven property", map[string]string{"pom.xml": "<project><groupId>g</groupId><artifactId>x</artifactId><version>1</version><properties><v>1.0.0</v></properties><dependencies>\n" +
			"<dependency><groupId>g</groupId><artifactId>b</artifactId><version>${v}</version></dependency>\n<dependency><groupId>g</groupId><artifactId>a</artifactId><version>${v}</version></dependency>\n</dependencies></project>\n"},
			[]string{"update", "g:a", "--version", "1.0.5", "--file", "pom.xml"}, "pom.xml update property g:a 1.0.5 v (g:b) | pom.xml update property g:b 1.0.5 v (g:a)"},
		{"a pnpm catalog", map[string]string{"package.json": `{"name": "root", "private": true, "packageManager": "pnpm@10.12.1"}`,
			"pnpm-workspace.yaml": "packages:\n  - a\ncatalogMode: strict\ncatalog:\n  left-pad: 1.0.0\n", "a/package.json": "{\n  \"name\": \"a\"\n}\n"},
			[]string{"add", "is-odd", "--version", "1.0.5", "--file", "a/package.json"}, "a/package.json add reference is-odd - | pnpm-workspace.yaml add central version is-odd 1.0.5"},
		{"a Gradle catalog", map[string]string{"build.gradle.kts": "dependencies {\n    implementation(libs.b)\n}\n",
			"settings.gradle.kts": "rootProject.name = \"x\"\n", "gradle/libs.versions.toml": "[libraries]\nb = \"g:b:1.0.0\"\n"},
			[]string{"add", "g:a", "--version", "1.0.5", "--file", "build.gradle.kts"}, "build.gradle.kts add reference g:a - | gradle/libs.versions.toml add central version g:a 1.0.5"},
		{"a manifest of its own", map[string]string{"package.json": "{\n  \"name\": \"a\"\n}\n"},
			[]string{"add", "is-odd", "--version", "1.0.5", "--file", "package.json"}, "package.json add reference is-odd 1.0.5"},
	} {
		t.Run(test.name, func(t *testing.T) {
			useNPMDirs(t)
			t.Setenv("GRADLE_USER_HOME", t.TempDir())
			central := mavenCentral(t)
			useFakeManagers(t, func(a ecosystem.Adapter) ecosystem.Adapter {
				if _, java := a.(*maven.Adapter); java {
					a = central
				}
				return &listedPackages{a.(ecosystem.PackageManager), []ecosystem.PublishedVersion{{Version: "1.0.5"}, {Version: "1.0.0"}}}
			})
			root := t.TempDir()
			for name, content := range test.files {
				mustWriteFile(t, filepath.Join(root, name), content)
			}
			code, stdout, stderr := runHermetic(t, append(test.args, "--project", root, "--dry-run", "--format", "json")...)
			if code != ExitSuccess {
				t.Fatalf("code %d: %s", code, stderr)
			}
			rows := strings.Split(planRows(root, decodePlan(t, stdout).Changes), " | ")
			slices.Sort(rows)
			if got := strings.Join(rows, " | "); got != test.want {
				t.Errorf("rows\n%s\nwant\n%s", got, test.want)
			}
		})
	}
}

// --interactive reaches the restore of a plan made through the adapters, and
// a .NET project's lock file is behind until it.
func TestSharedPlanRestoresNuGetProjects(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "App.csproj")
	mustWriteFile(t, project, `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`)
	adapter := nuget.New(nuget.Options{})
	loaded, _ := loadAdapter(adapter, root, []string{project})
	loaded[0].Lockfile = filepath.Join(root, "packages.lock.json")
	projects := []*ecoProject{{adapter: adapter, project: loaded[0]}}
	var argv []string
	r := &cliRuntime{stdout: io.Discard, stderr: io.Discard, stdin: strings.NewReader(""), runCommand: func(_ context.Context, _ string, args []string, _ io.Reader, _, _ io.Writer) error {
		argv = args
		return nil
	}}
	for _, interactive := range []bool{false, true} {
		argv = nil
		plan, _ := r.ecoMutationPlan(&planDocument{Workspace: root}, cliArgs{bools: map[string]bool{"restore": true, "interactive": interactive}}, nil, nil, projects, projects, nil, nil, false)
		if _, code := plan.restore(context.Background(), []string{project}); code != ExitSuccess || len(argv) == 0 || slices.Contains(argv, "--interactive") != interactive {
			t.Errorf("interactive %v: code %d, ran %q", interactive, code, argv)
		}
	}
	rows := lockfilesBehind(root, projects, projects, nil, true)
	if len(rows) != 1 || rows[0].Lockfile != loaded[0].Lockfile || rows[0].Project != "App.csproj" || !rows[0].Edited || rows[0].Restore != "guget restore --file App.csproj" {
		t.Errorf("lockfiles behind = %+v", rows)
	}
}
