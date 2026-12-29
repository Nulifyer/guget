package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// show --versions lists what the version picker lists, in its order, and says
// which versions are unlisted, yanked, or retracted.
func TestShowVersionsListsWhatThePickerLists(t *testing.T) {
	serve := func(t *testing.T, answers map[string]string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			answer, ok := answers[r.URL.Path]
			if !ok {
				http.NotFound(w, r)
				return
			}
			if strings.HasPrefix(answer, "{\"meta\"") {
				w.Header().Set("Content-Type", "application/vnd.pypi.simple.v1+json")
			}
			io.WriteString(w, answer)
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	for _, tc := range []struct {
		name, pkg string
		write     func(t *testing.T, root string)
		// want is each version, with its mark after a space.
		want []string
	}{
		{"nuget", "A", func(t *testing.T, root string) {
			feed := newGoldenFeed(t, []goldenFeedPackage{withUnlisted("A", "1.0.0", "1.5.0!", "2.0.0", "3.0.0!")}, false)
			mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+feed.indexURL()+`"/></packageSources></configuration>`)
			project := writeCLIProject(t, root, "App", netProject("A", "1.0.0"))
			writeAssetsFile(t, project, assetsTarget{framework: "net8.0", refs: map[string]string{"A": "1.0.0"}, libraries: map[string]map[string]string{"A/1.0.0": nil}})
		}, []string{"3.0.0 unlisted", "2.0.0", "1.5.0 unlisted", "1.0.0"}},
		{"python", "idna", func(t *testing.T, root string) {
			file := func(version string, yanked string) string {
				return fmt.Sprintf(`{"filename":"idna-%s-py3-none-any.whl","url":"/f","hashes":{},"yanked":%s}`, version, yanked)
			}
			url := serve(t, map[string]string{"/simple/idna/": `{"meta":{"api-version":"1.1"},"name":"idna","versions":["3.4","3.7","3.8"],"files":[` + file("3.4", `"broken"`) + "," + file("3.7", "false") + "," + file("3.8", "false") + "]}"})
			t.Setenv("PIP_INDEX_URL", url+"/simple/")
			mustWriteFile(t, filepath.Join(root, "requirements.txt"), "idna==3.4\n")
		}, []string{"3.8", "3.7", "3.4 yanked"}},
		{"go", "example.com/m", func(t *testing.T, root string) {
			const mod = "module example.com/m\n\ngo 1.20\n\nretract v1.1.0 // broken\n"
			answers := map[string]string{"/example.com/m/@v/list": "v1.0.0\nv1.1.0\nv1.2.0\nv2.0.0+incompatible\n", "/example.com/m/@latest": `{"Version":"v1.2.0"}`}
			for _, v := range []string{"v1.0.0", "v1.1.0", "v1.2.0", "v2.0.0+incompatible"} {
				answers["/example.com/m/@v/"+v+".mod"], answers["/example.com/m/@v/"+v+".info"] = mod, `{"Version":"`+v+`","Time":"2024-01-01T00:00:00Z"}`
			}
			for name, value := range map[string]string{"GOPROXY": serve(t, answers), "GOSUMDB": "off", "GOENV": "off", "GOMODCACHE": t.TempDir()} {
				t.Setenv(name, value)
			}
			mustWriteFile(t, filepath.Join(root, "go.mod"), "module example.com/app\n\ngo 1.22\n\nrequire example.com/m v1.0.0\n")
		}, []string{"v2.0.0+incompatible", "v1.2.0", "v1.1.0 retracted", "v1.0.0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateNuGetUser(t)
			isolateEcosystemHome(t)
			resetEcosystemsAfter(t)
			root := t.TempDir()
			tc.write(t, root)
			show := []string{"show", tc.pkg, "--versions", "--project", root}

			code, stdout, stderr := runHermetic(t, append(show, "--format", "json")...)
			var doc listDocument
			if err := json.Unmarshal([]byte(stdout), &doc); err != nil || code != ExitSuccess {
				t.Fatalf("code %d, %v: %s", code, err, stderr)
			}
			var got, versions []string
			for _, row := range doc.Versions {
				versions = append(versions, row.Version)
				got = append(got, strings.TrimSpace(row.Version+" "+deref(row.Withdrawn)))
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("versions %q, want %q", got, tc.want)
			}

			m := loadTestApp(t, root, BuiltFlags{NoUpdateCheck: true})
			info, err := packageFrom(t.Context(), m.eco.projects[0], "", tc.pkg)
			if err != nil {
				t.Fatal(err)
			}
			var picker []string
			for _, v := range newEcoVersionPicker(m, info, m.eco.projects[0]).info.Versions {
				picker = append(picker, v.Version)
			}
			if !slices.Equal(versions, picker) {
				t.Errorf("show lists %q, the picker %q", versions, picker)
			}

			_, table, _ := runHermetic(t, append(show, "--format", "table")...)
			_, tsv, _ := runHermetic(t, append(show, "--format", "tsv", "--no-headers")...)
			tableLines, tsvLines := strings.Split(strings.TrimSpace(table), "\n"), strings.Split(strings.TrimRight(tsv, "\n"), "\n")
			if len(tableLines) != len(tc.want)+1 || len(tsvLines) != len(tc.want) || !strings.HasSuffix(strings.TrimSpace(tableLines[0]), "WITHDRAWN") {
				t.Fatalf("table:\n%s\ntsv:\n%s", table, tsv)
			}
			for i, want := range tc.want {
				version, mark, _ := strings.Cut(want, " ")
				cells := strings.Split(tsvLines[i], "\t")
				if cells[1] != version || cells[len(cells)-1] != mark {
					t.Errorf("tsv row %q, want %q", tsvLines[i], want)
				}
				if row := strings.TrimSpace(tableLines[i+1]); !strings.Contains(row, version) || mark != "" && !strings.HasSuffix(row, mark) {
					t.Errorf("table row %q, want %q", row, want)
				}
			}
			if _, out, _ := runHermetic(t, append(show, "--format", "{{.version}} {{.withdrawn}}")...); !strings.Contains(out, strings.Fields(tc.want[0])[0]) {
				t.Errorf("template:\n%s", out)
			}
		})
	}
}

// show --versions names a failed NuGet source and says why, as list does.
func TestShowVersionsNamesAFailedSource(t *testing.T) {
	for status, reason := range map[int]string{
		http.StatusUnauthorized:        "source company wants credentials, and none were found for it",
		http.StatusInternalServerError: "source company answered with a server error (500)",
	} {
		root := sourceFailureWorkspace(t, status, "")
		config := filepath.Join(root, "NuGet.Config")
		mustWriteFile(t, config, strings.Replace(readFile(t, config), `<package pattern="Acme.*"/>`, `<package pattern="Acme.*"/><package pattern="*"/>`, 1))
		for _, tc := range []struct {
			pkg, warning string
			code         ExitCode
		}{
			{"Current", "metadata for Current may be incomplete: " + reason + "\n", ExitPartial},
			{"Acme.Widgets", "App.csproj: versions of Acme.Widgets unavailable: " + reason + "\n", ExitSource},
		} {
			code, _, stderr := runCLIWith(t, &cliRuntime{}, "show", tc.pkg, "--versions", "--project", root)
			if code != tc.code || !strings.Contains(stderr, tc.warning) {
				t.Errorf("%d: code %d, want %d and %q:\n%s", status, code, tc.code, tc.warning, stderr)
			}
		}
	}
}
