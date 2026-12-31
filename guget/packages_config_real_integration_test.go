//go:build integration

package main

import (
	"archive/zip"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
)

// realPackagesConfig are updates of real packages. nuget.exe itself makes the
// start, by updating each of from to its version in at.
var realPackagesConfig = []struct {
	name     string
	from, at []string // "Id Version"
	update   string
	to       string
	needed   bool
	adds     string // the framework's assembly guget adds
	config   string // the name of the config file, Web.config when empty
	library  bool
}{
	{name: "jquery", from: []string{"jQuery 1.12.4"}, at: []string{"jQuery 3.3.1"}, update: "jQuery", to: "3.7.1"},
	{name: "bootstrap", from: []string{"bootstrap 3.3.7", "jQuery 3.3.1"}, at: []string{"bootstrap 3.4.1"}, update: "bootstrap", to: "5.3.3"},
	{name: "modernizr", from: []string{"Modernizr 2.0.6"}, at: []string{"Modernizr 2.6.2"}, update: "Modernizr", to: "2.8.3"},
	{name: "validation", from: []string{"jQuery.Validation 1.11.1", "jQuery 3.3.1"}, at: []string{"jQuery.Validation 1.17.0"}, update: "jQuery.Validation", to: "1.19.5"},
	{name: "unobtrusive", from: []string{"Microsoft.jQuery.Unobtrusive.Validation 3.2.0", "jQuery.Validation 1.17.0", "jQuery 3.3.1"}, at: []string{"Microsoft.jQuery.Unobtrusive.Validation 3.2.11"}, update: "Microsoft.jQuery.Unobtrusive.Validation", to: "4.0.0"},
	{name: "respond", from: []string{"Respond 1.2.0"}, at: []string{"Respond 1.2.0"}, update: "Respond", to: "1.4.2"},
	{name: "popper", from: []string{"popper.js 1.14.0"}, at: []string{"popper.js 1.14.3"}, update: "popper.js", to: "1.16.1"},
	{name: "webpages", from: []string{"Microsoft.AspNet.WebPages 3.2.0", "Microsoft.AspNet.Razor 3.2.9", "Microsoft.Web.Infrastructure 1.0.0"}, at: []string{"Microsoft.AspNet.WebPages 3.2.3"}, update: "Microsoft.AspNet.WebPages", to: "3.2.9"},
	{name: "mvc", from: []string{"Microsoft.AspNet.Mvc 5.2.0", "Microsoft.AspNet.WebPages 3.2.0", "Microsoft.AspNet.Razor 3.2.0", "Microsoft.Web.Infrastructure 1.0.0"}, at: []string{"Microsoft.AspNet.Mvc 5.2.3"}, update: "Microsoft.AspNet.Mvc", to: "5.2.9", needed: true},
	{name: "entityframework", from: []string{"EntityFramework 6.1.3"}, at: []string{"EntityFramework 6.2.0"}, update: "EntityFramework", to: "6.5.1", adds: "System.ComponentModel.DataAnnotations"},
	{name: "entityframework-library", from: []string{"EntityFramework 6.1.3"}, at: []string{"EntityFramework 6.2.0"}, update: "EntityFramework", to: "6.5.1", adds: "System.ComponentModel.DataAnnotations", config: "App.config", library: true},
	{name: "codedom", from: []string{"Microsoft.CodeDom.Providers.DotNetCompilerPlatform 1.0.8"}, at: []string{"Microsoft.CodeDom.Providers.DotNetCompilerPlatform 2.0.1"}, update: "Microsoft.CodeDom.Providers.DotNetCompilerPlatform", to: "4.1.0", config: "web.config"},
	{name: "codedom-library", from: []string{"Microsoft.CodeDom.Providers.DotNetCompilerPlatform 1.0.8"}, at: []string{"Microsoft.CodeDom.Providers.DotNetCompilerPlatform 2.0.1"}, update: "Microsoft.CodeDom.Providers.DotNetCompilerPlatform", to: "4.1.0", config: "app.config", library: true},
}

const realProject = `<?xml version="1.0" encoding="utf-8"?>
<Project ToolsVersion="15.0" DefaultTargets="Build" xmlns="http://schemas.microsoft.com/developer/msbuild/2003">
  <Import Project="$(MSBuildExtensionsPath)\$(MSBuildToolsVersion)\Microsoft.Common.props" Condition="Exists('$(MSBuildExtensionsPath)\$(MSBuildToolsVersion)\Microsoft.Common.props')" />
  <PropertyGroup>
    <Configuration Condition=" '$(Configuration)' == '' ">Debug</Configuration>
    <Platform Condition=" '$(Platform)' == '' ">AnyCPU</Platform>
    <ProjectGuid>{3D9F5F0B-0B6A-4B4C-9C43-0B3C8A6D1C11}</ProjectGuid>PROJECTTYPES
    <OutputType>Library</OutputType>
    <RootNamespace>My.App</RootNamespace>
    <AssemblyName>App</AssemblyName>
    <TargetFrameworkVersion>v4.8</TargetFrameworkVersion>
  </PropertyGroup>
  <ItemGroup>
    <Reference Include="Microsoft.CSharp" />
    <Reference Include="System" />
    <Reference Include="System.Web" />
  </ItemGroup>
  <ItemGroup>
    <None Include="packages.config" />
  </ItemGroup>
  <Import Project="$(MSBuildToolsPath)\Microsoft.CSharp.targets" />
  <!-- To modify your build process, add your task inside one of the targets below and uncomment it.
  <Target Name="BeforeBuild">
  </Target>
  -->
</Project>
`

const realConfig = `<?xml version="1.0" encoding="utf-8"?>
<!-- the site -->
<configuration>
    <appSettings>
        <add key="own" value="1 &amp; 2"/>
    </appSettings>

    <system.web>
        <compilation debug="true" targetFramework="4.8" />
    </system.web>
</configuration>
`

// TestPackagesConfigRealPackages compares guget's update of the packages of
// realPackagesConfig with nuget.exe's (monoImage, through podman, without a
// network). Set GUGET_NUGET_EXE to a nuget.exe and GUGET_NUPKG_DIR to a folder
// with the packages of every version named, and what they need.
//
// Every file is compared byte for byte, a config file but for its line
// endings, and the project file as text. nuget.exe runs with
// -FileConflictAction Overwrite, since without it it loses each file that both
// versions have. It adds and removes no Content items: those are left out. So
// is the app.config it writes in a web project, and the web.config in another,
// and the framework's assemblies, which only Visual Studio adds in an update.
func TestPackagesConfigRealPackages(t *testing.T) {
	nugetExe, packages := os.Getenv("GUGET_NUGET_EXE"), os.Getenv("GUGET_NUPKG_DIR")
	if nugetExe == "" || packages == "" {
		t.Skip("set GUGET_NUGET_EXE and GUGET_NUPKG_DIR to compare with nuget.exe")
	}
	feed := nupkgFolderFeed(t, packages)
	nugetUpdate := func(t *testing.T, root string, args ...string) {
		t.Helper()
		script := `mono /nuget.exe restore S.sln -NonInteractive && mono /nuget.exe update S.sln -NonInteractive -FileConflictAction Overwrite "$@"`
		run := append([]string{"run", "--rm", "--pull=never", "--network=none", "-v", root + ":/work:Z", "-v", packages + ":/feed:ro,z", "-v", nugetExe + ":/nuget.exe:ro,z", "-w", "/work", monoImage, "sh", "-c", script, "sh"}, args...)
		if out, err := exec.Command("podman", run...).CombinedOutput(); err != nil {
			t.Fatalf("nuget.exe: %v\n%s", err, out)
		}
		if err := os.RemoveAll(filepath.Join(root, "packages")); err != nil {
			t.Fatal(err)
		}
	}
	only := os.Getenv("GUGET_ORACLE_ONLY")
	for _, c := range realPackagesConfig {
		if !strings.Contains(c.name, only) {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			theirs := t.TempDir()
			app := filepath.Join(theirs, "App")
			project, listed := filepath.Join(app, "App.csproj"), filepath.Join(app, "packages.config")
			kinds := "\n    <ProjectTypeGuids>{349c5851-65df-11da-9384-00065b846f21};{fae04ec0-301f-11d3-bf4b-00c04f79efbc}</ProjectTypeGuids>"
			if c.library {
				kinds = ""
			}
			mustWriteFile(t, project, strings.Replace(realProject, "PROJECTTYPES", kinds, 1))
			entries := ""
			for _, p := range c.from {
				id, version, _ := strings.Cut(p, " ")
				entries += fmt.Sprintf("  <package id=\"%s\" version=\"%s\" targetFramework=\"net48\" />\n", id, version)
			}
			mustWriteFile(t, listed, "<?xml version=\"1.0\" encoding=\"utf-8\"?>\n<packages>\n"+entries+"</packages>\n")
			config := c.config
			if config == "" {
				config = "Web.config"
			}
			mustWriteFile(t, filepath.Join(app, config), realConfig)
			settings := func(source string) string {
				return `<configuration><packageSources><clear /><add key="cases" value="` + source + `" allowInsecureConnections="true" /></packageSources></configuration>`
			}
			mustWriteFile(t, filepath.Join(theirs, "nuget.config"), settings("/feed"))
			mustWriteFile(t, filepath.Join(theirs, "S.sln"), strings.Replace(packagesConfigSolution, "DIR", "App", 1))
			for _, p := range c.at {
				id, version, _ := strings.Cut(p, " ")
				if !slices.Contains(c.from, p) {
					nugetUpdate(t, theirs, "-Id", id, "-Version", version)
				} else {
					copyContent(t, filepath.Join(packages, strings.ToLower(id)+"."+version+".nupkg"), app)
				}
			}
			// The items Visual Studio would have added. nuget.exe under Mono
			// finds a file in a folder only by a slash.
			var items strings.Builder
			for _, file := range slices.Sorted(maps.Keys(folderFiles(t, app))) {
				if file != "App.csproj" && file != "packages.config" {
					fmt.Fprintf(&items, "    <Content Include=\"%s\" />\n", file)
				}
			}
			editText(t, project, `    <None Include="packages.config" />`, items.String()+`    <None Include="packages.config" />`)
			ours := nugetWorkspace(t, feed)
			if err := os.CopyFS(filepath.Join(ours, "App"), os.DirFS(app)); err != nil {
				t.Fatal(err)
			}
			mustWriteFile(t, filepath.Join(ours, "NuGet.Config"), settings(feed))

			nugetUpdate(t, theirs, "-Id", c.update, "-Version", c.to)
			args := []string{"update", c.update, "--version", c.to, "--project", ours}
			if c.needed { // the newest of the folder
				args = []string{"update", c.update, "--include-needed", "--project", ours}
			}
			code, stdout, stderr := runHermetic(t, args...)
			if code != ExitSuccess {
				t.Fatalf("code %d\n%s%s", code, stdout, stderr)
			}
			for _, line := range strings.Split(stderr, "\n") {
				if strings.Contains(line, "warning") {
					t.Log(line)
				}
			}

			want, got := folderFiles(t, app), folderFiles(t, filepath.Join(ours, "App"))
			if a, b := slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)); !slices.Equal(a, b) {
				t.Errorf("files\n%v\nnuget.exe\n%v", a, b)
			}
			for file, text := range want {
				mine := got[file]
				switch {
				case file == "packages.config":
					if a, b := configEntries(t, mine), configEntries(t, text); !maps.Equal(a, b) {
						t.Errorf("packages.config\n%v\nnuget.exe\n%v", a, b)
					}
					continue
				case file == "App.csproj":
					if c.adds != "" {
						line := "    <Reference Include=\"" + c.adds + "\" />\n"
						if strings.Count(mine, line) != 1 || strings.Contains(text, line) {
							t.Errorf("the Reference of %s is not only guget's", c.adds)
						}
						mine = strings.Replace(mine, line, "", 1)
					}
					mine, text = comparedProject(mine), comparedProject(text)
				case strings.EqualFold(file, map[bool]string{true: "web.config", false: "app.config"}[c.library]):
					continue // Visual Studio leaves it alone in such a project
				case strings.EqualFold(file, config):
					mine, text = strings.ReplaceAll(mine, "\r\n", "\n"), strings.ReplaceAll(text, "\r\n", "\n")
				}
				if mine != text {
					if len(text) > 20000 {
						mine, text = fmt.Sprint(len(mine), " bytes"), fmt.Sprint(len(text), " bytes")
					}
					t.Errorf("%s\n%s\nnuget.exe\n%s", file, mine, text)
				}
			}
			t.Logf("%d files alike", len(want))
			t.Log("items: " + strings.Join(contentItem.FindAllString(got["App.csproj"], -1), ""))
		})
	}
}

// copyContent copies the files of a package's content folder to dir.
func copyContent(t *testing.T, nupkg, dir string) {
	t.Helper()
	archive, err := zip.OpenReader(nupkg)
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	for _, f := range archive.File {
		if top, rest, _ := strings.Cut(f.Name, "/"); strings.EqualFold(top, "content") && filepath.IsLocal(rest) {
			mustWriteFile(t, filepath.Join(dir, rest), string(zipText(t, f)))
		}
	}
}

func zipText(t *testing.T, f *zip.File) []byte {
	t.Helper()
	r, err := f.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// nupkgFolderFeed is the index URL of a feed with the .nupkg files in dir.
func nupkgFolderFeed(t *testing.T, dir string) string {
	t.Helper()
	type group struct {
		Framework string `xml:"targetFramework,attr" json:"targetFramework"`
		Needs     []struct {
			ID    string `xml:"id,attr" json:"id"`
			Range string `xml:"version,attr" json:"range"`
		} `xml:"dependency" json:"dependencies"`
	}
	type version struct {
		ID      string `xml:"metadata>id" json:"id"`
		Version string `xml:"metadata>version" json:"version"`
		Listed  bool   `json:"listed"`
		Needs   struct {
			group
			Groups []group `xml:"group"`
		} `xml:"metadata>dependencies" json:"-"`
		Groups []group `xml:"-" json:"dependencyGroups"`
		file   string
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.nupkg"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no packages in %s: %v", dir, err)
	}
	byID := map[string][]version{}
	for _, file := range files {
		archive, err := zip.OpenReader(file)
		if err != nil {
			t.Fatal(err)
		}
		v := version{Listed: true, file: file}
		for _, f := range archive.File {
			if !strings.Contains(f.Name, "/") && strings.HasSuffix(f.Name, ".nuspec") {
				spec := xml.NewDecoder(strings.NewReader(strings.Trim(strings.ReplaceAll(string(zipText(t, f)), "\x00", ""), "\xff\xfe\xef\xbb\xbf")))
				spec.CharsetReader = func(_ string, text io.Reader) (io.Reader, error) { return text, nil } // one is UTF-16
				if err := spec.Decode(&v); err != nil {
					t.Fatal(file, err)
				}
			}
		}
		archive.Close()
		if v.Groups = v.Needs.Groups; len(v.Needs.Needs) > 0 {
			v.Groups = append(v.Groups, v.Needs.group)
		}
		for _, g := range v.Groups {
			for i, need := range g.Needs {
				if need.Range != "" && !strings.ContainsAny(need.Range, "[(") {
					g.Needs[i].Range = "[" + need.Range + ", )"
				}
			}
		}
		byID[strings.ToLower(v.ID)] = append(byID[strings.ToLower(v.ID)], v)
	}
	var url string
	srv := serveHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v3/index.json" {
			fmt.Fprintf(w, `{"version":"3.0.0","resources":[{"@id":"%[1]s/registration/","@type":"RegistrationsBaseUrl/3.6.0"},{"@id":"%[1]s/flat/","@type":"PackageBaseAddress/3.0.0"}]}`, url)
			return
		}
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(parts) < 3 || byID[parts[1]] == nil {
			http.NotFound(w, r)
			return
		}
		versions := slices.Clone(byID[parts[1]])
		slices.SortFunc(versions, func(a, b version) int {
			return nugetversion.ParseSemVer(a.Version).Compare(nugetversion.ParseSemVer(b.Version))
		})
		if parts[0] == "registration" {
			var items []any
			for _, v := range versions {
				items = append(items, map[string]any{"catalogEntry": v})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"count": 1, "items": []any{map[string]any{
				"count": len(items), "lower": versions[0].Version, "upper": versions[len(versions)-1].Version, "items": items,
			}}})
			return
		}
		at := slices.IndexFunc(versions, func(v version) bool { return strings.EqualFold(v.Version, parts[2]) })
		if at < 0 || !strings.HasSuffix(r.URL.Path, ".nupkg") {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, versions[at].file)
	}))
	t.Cleanup(srv.Close)
	url = srv.URL
	return url + "/v3/index.json"
}
