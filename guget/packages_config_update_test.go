package main

import (
	"archive/zip"
	"bytes"
	"cmp"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/clrname"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/clrname/clrnametest"
)

// configPackage is a package of the packages.config cases: the needs, files
// and assembly names of a real one, or of one made up.
type configPackage struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	Groups  []struct {
		Framework string   `json:"framework"`
		Needs     []string `json:"needs"` // "Id range"
	} `json:"groups"`
	References []struct {
		Framework string   `json:"framework"`
		Files     []string `json:"files"`
	} `json:"references"`
	// Framework are the framework's assemblies it names.
	Framework  []string         `json:"framework"`
	Assemblies []configAssembly `json:"assemblies"`
	Files      []string         `json:"files"`
	// Texts are files with their text, where Files are all alike.
	Texts map[string]string `json:"texts"`
}

type configAssembly struct {
	Path    string `json:"path"`
	Version string `json:"version"`
	Culture string `json:"culture"`
	Token   string `json:"token"`
	X86     bool   `json:"x86"`
	Native  bool   `json:"native"`
	// Refers are the assemblies it refers to: "Name 1.0.0.0 token".
	Refers []string `json:"refers"`
}

type configPackages struct {
	Keys     map[string]string `json:"keys"` // public keys by token
	Packages []configPackage   `json:"packages"`
}

var casePackages = sync.OnceValues(func() (configPackages, error) {
	var out configPackages
	data, err := os.ReadFile("testdata/packages-config/packages.json")
	if err == nil {
		err = json.Unmarshal(data, &out)
	}
	return out, err
})

func packagesConfigCases(t *testing.T) configPackages {
	t.Helper()
	out, err := casePackages()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// nupkg is p as a .nupkg.
func (ps configPackages) nupkg(p configPackage) ([]byte, error) {
	var out bytes.Buffer
	z := zip.NewWriter(&out)
	write := func(name string, data []byte) {
		if f, err := z.Create(name); err == nil {
			_, _ = f.Write(data) // a buffer takes all
		}
	}
	var spec strings.Builder
	fmt.Fprintf(&spec, `<?xml version="1.0"?><package xmlns="http://schemas.microsoft.com/packaging/2013/05/nuspec.xsd"><metadata><id>%s</id><version>%s</version><authors>a</authors><description>d</description>`, p.ID, p.Version)
	if len(p.References) > 0 {
		spec.WriteString("<references>")
		for _, g := range p.References {
			fmt.Fprintf(&spec, `<group targetFramework="%s">`, g.Framework)
			for _, file := range g.Files {
				fmt.Fprintf(&spec, `<reference file="%s"/>`, file)
			}
			spec.WriteString("</group>")
		}
		spec.WriteString("</references>")
	}
	spec.WriteString("<frameworkAssemblies>")
	for _, name := range p.Framework {
		fmt.Fprintf(&spec, `<frameworkAssembly assemblyName="%s" targetFramework=".NETFramework4.5"/>`, name)
	}
	spec.WriteString("</frameworkAssemblies><dependencies>")
	for _, g := range p.Groups {
		if g.Framework != "" {
			fmt.Fprintf(&spec, `<group targetFramework="%s">`, g.Framework)
		}
		for _, need := range g.Needs {
			id, versions, _ := strings.Cut(need, " ")
			fmt.Fprintf(&spec, `<dependency id="%s" version="%s"/>`, id, versions)
		}
		if g.Framework != "" {
			spec.WriteString("</group>")
		}
	}
	spec.WriteString("</dependencies></metadata></package>")
	write(p.ID+".nuspec", []byte(spec.String()))
	for _, a := range p.Assemblies {
		data := []byte("MZ, not .NET")
		if !a.Native {
			n := clrname.Name{Name: strings.TrimSuffix(path.Base(a.Path), ".dll"), Culture: a.Culture, AnyCPU: !a.X86}
			for i, part := range strings.Split(a.Version, ".") {
				v, err := strconv.ParseUint(part, 10, 16)
				if err != nil {
					return nil, err
				}
				n.Version[i] = uint16(v)
			}
			var err error
			if n.PublicKey, err = hex.DecodeString(ps.Keys[a.Token]); err != nil {
				return nil, err
			}
			var refers []clrname.Reference
			for _, r := range a.Refers {
				fields := append(strings.Fields(r), "")
				refers = append(refers, clrname.Reference{Name: fields[0], Version: fields[1], Token: fields[2]})
			}
			data = clrnametest.Assembly(n, refers...)
		}
		write(a.Path, data)
	}
	for _, file := range p.Files {
		write(file, []byte(`<Project xmlns="http://schemas.microsoft.com/developer/msbuild/2003" />`))
	}
	for _, file := range slices.Sorted(maps.Keys(p.Texts)) {
		write(file, []byte(p.Texts[file]))
	}
	err := z.Close()
	return out.Bytes(), err
}

// configFeed is the index URL of a feed with packages.
func configFeed(t *testing.T, packages configPackages) string {
	t.Helper()
	return watchedConfigFeed(t, packages, func(string) {})
}

// watchedConfigFeed is configFeed, which calls asked with each path asked for.
func watchedConfigFeed(t *testing.T, packages configPackages, asked func(path string)) string {
	t.Helper()
	byID := map[string][]configPackage{}
	for _, p := range packages.Packages {
		byID[strings.ToLower(p.ID)] = append(byID[strings.ToLower(p.ID)], p)
	}
	normalized := func(version string) string {
		return map[string]string{"3.0.0.0": "3.0.0", "3.01.0": "3.1.0"}[version]
	}
	var url string
	srv := serveHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked(r.URL.Path)
		if r.URL.Path == "/v3/index.json" {
			fmt.Fprintf(w, `{"version":"3.0.0","resources":[{"@id":"%[1]s/registration/","@type":"RegistrationsBaseUrl/3.6.0"},{"@id":"%[1]s/flat/","@type":"PackageBaseAddress/3.0.0"},{"@id":"%[1]s/query","@type":"SearchQueryService"}]}`, url)
			return
		}
		if r.URL.Path == "/query" {
			var found []any
			for _, id := range slices.Sorted(maps.Keys(byID)) {
				if newest := byID[id][len(byID[id])-1]; strings.Contains(id, strings.ToLower(r.URL.Query().Get("q"))) {
					found = append(found, map[string]any{"id": newest.ID, "version": newest.Version})
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"totalHits": len(found), "data": found})
			return
		}
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(parts) < 3 || byID[parts[1]] == nil {
			http.NotFound(w, r)
			return
		}
		versions := byID[parts[1]]
		of := func(p configPackage) string {
			if v := normalized(p.Version); v != "" {
				return v
			}
			return p.Version
		}
		if parts[0] == "registration" {
			var items []any
			for _, p := range versions {
				var groups []any
				for _, g := range p.Groups {
					var needs []any
					for _, need := range g.Needs {
						id, versions, _ := strings.Cut(need, " ")
						if !strings.ContainsAny(versions, "[(") {
							versions = "[" + versions + ", )"
						}
						needs = append(needs, map[string]string{"id": id, "range": versions})
					}
					groups = append(groups, map[string]any{"targetFramework": g.Framework, "dependencies": needs})
				}
				items = append(items, map[string]any{"catalogEntry": map[string]any{"id": p.ID, "version": of(p), "listed": true, "dependencyGroups": groups}})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"count": 1, "items": []any{map[string]any{
				"count": len(items), "lower": of(versions[0]), "upper": of(versions[len(versions)-1]), "items": items,
			}}})
			return
		}
		at := slices.IndexFunc(versions, func(p configPackage) bool { return of(p) == parts[2] })
		if at < 0 || !strings.HasSuffix(r.URL.Path, ".nupkg") {
			http.NotFound(w, r)
			return
		}
		serveNupkg(w, packages, versions[at])
	}))
	t.Cleanup(srv.Close)
	url = srv.URL
	return url + "/v3/index.json"
}

func serveNupkg(w http.ResponseWriter, packages configPackages, p configPackage) {
	data, err := packages.nupkg(p)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(data)
}

// packagesConfigCase is an update of the project in
// testdata/packages-config/<name>/start, and of nuget.exe's result in nuget
// beside it (TestRecordPackagesConfigCases).
type packagesConfigCase struct {
	name  string
	guget []string // after update
	nuget []string // after nuget.exe update S.sln
	// verb is guget's command, update when empty, and steps what edit.exe
	// (testdata/packages-config/edit.cs) does in place of nuget.exe update.
	verb  string
	steps []string
	// dir is the project's folder, file its packages.config and repository
	// the packages folder a nuget.config names; App, packages.config and
	// none when empty.
	dir, file, repository string
	// unchanged is set for an update that leaves the files as they are.
	unchanged bool
	// whole compares the project file as text and every other file byte for
	// byte, where the others compare the References and the entries.
	whole bool
	says  string // a warning guget gives, "" for none
}

var packagesConfigUpdates = []packagesConfigCase{
	{name: "newtonsoft", guget: []string{"Newtonsoft.Json"}, nuget: []string{"-Id", "Newtonsoft.Json"}},
	{name: "downgrade", guget: []string{"Newtonsoft.Json", "--version", "12.0.2"}, nuget: []string{"-Id", "Newtonsoft.Json", "-Version", "12.0.2"}},
	{name: "serilog", guget: []string{"Serilog", "--version", "4.0.0"}, nuget: []string{"-Id", "Serilog", "-Version", "4.0.0"}},
	{name: "many-references", guget: []string{"Serilog", "--version", "4.0.0"}, nuget: []string{"-Id", "Serilog", "-Version", "4.0.0"}},
	{name: "no-reference", guget: []string{"Serilog", "--version", "4.0.0"}, nuget: []string{"-Id", "Serilog", "-Version", "4.0.0"}},
	{name: "extensions", guget: []string{"Microsoft.Extensions.Primitives", "--include-needed"}, nuget: []string{"-Id", "Microsoft.Extensions.Primitives"}},
	{name: "multi", guget: []string{"Lib.Multi"}, nuget: []string{"-Id", "Lib.Multi"}},
	{name: "references"},
	{name: "root-lib"},
	{name: "native"},
	{name: "metadata", guget: []string{"Odd.Version", "--version", "2.0.0"}, nuget: []string{"-Id", "Odd.Version", "-Version", "2.0.0"}},
	{name: "id-casing", guget: []string{"Odd.Version", "--version", "2.0.0"}, nuget: []string{"-Id", "Odd.Version", "-Version", "2.0.0"}},
	{name: "version-text", guget: []string{"Odd.Version", "--version", "3.0.0"}, nuget: []string{"-Id", "Odd.Version", "-Version", "3.0.0"}},
	{name: "version-zero"},
	{name: "crlf-bom"},
	{name: "named-config", file: "packages.App.config"},
	{name: "nested", dir: "src/App"},
	{name: "repository-path", repository: "ext/libs"},
	{name: "cap-moves", guget: []string{"Up.Core", "--include-needed"}, nuget: []string{"-Id", "Up.Core", "-Version", "2.0.0"}},
	{name: "cap-bulk"},
	{name: "new-needs-newer", guget: []string{"Pick.Root", "--include-needed"}, nuget: []string{"-Id", "Pick.Root"}},
	{name: "new-needs-newer-bulk"},
	{name: "new-in-range"},
	{name: "allowed-versions", unchanged: true},
	{name: "imports-added", guget: []string{"Imp.Lib", "--version", "2.0.0"}, nuget: []string{"-Id", "Imp.Lib", "-Version", "2.0.0"}, whole: true},
	{name: "imports-targets", guget: []string{"Imp.Lib", "--version", "4.0.0"}, nuget: []string{"-Id", "Imp.Lib", "-Version", "4.0.0"}, whole: true},
	{name: "imports-moved", guget: []string{"Imp.Lib", "--version", "3.0.0"}, nuget: []string{"-Id", "Imp.Lib", "-Version", "3.0.0"}, whole: true},
	{name: "imports-removed", guget: []string{"Imp.Lib", "--version", "5.0.0"}, nuget: []string{"-Id", "Imp.Lib", "-Version", "5.0.0"}, whole: true},
	{name: "scripts", guget: []string{"Scr.Lib"}, nuget: []string{"-Id", "Scr.Lib"}, whole: true, says: "Scr.Lib 2.0.0: install.ps1 and 1.0.0 uninstall.ps1 not run, analyzers not added"},
	{name: "lib-subfolder", guget: []string{"Sub.Lib"}, nuget: []string{"-Id", "Sub.Lib"}, whole: true},
	{name: "content", guget: []string{"Con.Lib"}, nuget: []string{"-Id", "Con.Lib", "-FileConflictAction", "Overwrite"}, whole: true},
	{name: "add-first", verb: "add", guget: []string{"Newtonsoft.Json", "--version", "12.0.3"}, steps: []string{"install Newtonsoft.Json 12.0.3"}, whole: true},
	{name: "add-needs", verb: "add", guget: []string{"Microsoft.Extensions.Primitives", "--version", "2.1.1"}, steps: []string{"install System.Runtime.CompilerServices.Unsafe 6.1.2", "install System.Buffers 4.6.1", "install System.Numerics.Vectors 4.6.1", "install System.Memory 4.6.3", "install Microsoft.Extensions.Primitives 2.1.1"}},
	{name: "add-imports", verb: "add", guget: []string{"Kind.Build"}, steps: []string{"install Kind.Build 2.0.0"}, whole: true},
	{name: "add-content", verb: "add", guget: []string{"Con.Lib"}, steps: []string{"install Con.Lib 2.0.0"}, whole: true},
	{name: "add-scripts", verb: "add", guget: []string{"Kind.Script"}, steps: []string{"install Kind.Script 2.0.0"}, whole: true, says: "Kind.Script 2.0.0: install.ps1 not run"},
	{name: "remove", verb: "remove", guget: []string{"Serilog.Sinks.Console"}, steps: []string{"uninstall Serilog.Sinks.Console 3.1.1"}, whole: true},
	{name: "remove-content", verb: "remove", guget: []string{"Con.Lib"}, steps: []string{"uninstall Con.Lib 1.0.0"}, whole: true},
	{name: "remove-imports", verb: "remove", guget: []string{"Imp.Lib"}, steps: []string{"uninstall Imp.Lib 2.0.0"}, whole: true},
	{name: "content-framework", guget: []string{"Con.Net"}, nuget: []string{"-Id", "Con.Net", "-FileConflictAction", "Overwrite"}, whole: true},
}

func (c packagesConfigCase) fixture(side, file string) string {
	return filepath.Join("testdata", "packages-config", c.name, side, file)
}

const packagesConfigSolution = `
Microsoft Visual Studio Solution File, Format Version 12.00
# Visual Studio 15
Project("{FAE04EC0-301F-11D3-BF4B-00C04F79EFBC}") = "App", "DIR\App.csproj", "{3D9F5F0B-0B6A-4B4C-9C43-0B3C8A6D1C11}"
EndProject
Global
	GlobalSection(SolutionConfigurationPlatforms) = preSolution
		Debug|Any CPU = Debug|Any CPU
	EndGlobalSection
	GlobalSection(ProjectConfigurationPlatforms) = postSolution
		{3D9F5F0B-0B6A-4B4C-9C43-0B3C8A6D1C11}.Debug|Any CPU.ActiveCfg = Debug|Any CPU
		{3D9F5F0B-0B6A-4B4C-9C43-0B3C8A6D1C11}.Debug|Any CPU.Build.0 = Debug|Any CPU
	EndGlobalSection
EndGlobal
`

// write puts the case's project in root and returns its two files.
func (c packagesConfigCase) write(t *testing.T, root, source string) (project, config string) {
	t.Helper()
	dir, file := filepath.Join(root, "App"), "packages.config"
	if c.dir != "" {
		dir = filepath.Join(root, filepath.FromSlash(c.dir))
	}
	if c.file != "" {
		file = c.file
	}
	project, config = filepath.Join(dir, "App.csproj"), filepath.Join(dir, file)
	for name, text := range folderFiles(t, c.fixture("start", "")) {
		if name == "packages.config" {
			name = file
		}
		mustWriteFile(t, filepath.Join(dir, filepath.FromSlash(name)), text)
	}
	mustWriteFile(t, filepath.Join(root, "S.sln"), strings.Replace(packagesConfigSolution, "DIR", strings.ReplaceAll(cmp.Or(c.dir, "App"), "/", `\`), 1))
	settings := ""
	if c.repository != "" {
		settings = `<config><add key="repositoryPath" value="` + c.repository + `" /></config>`
	}
	mustWriteFile(t, filepath.Join(root, "nuget.config"), `<configuration><packageSources><clear /><add key="cases" value="`+source+`" allowInsecureConnections="true" /></packageSources>`+settings+`</configuration>`)
	return project, config
}

// projectReferences are the Reference items of a project file, each with its
// Include and metadata, by assembly name. HintPaths are written with
// backslashes: nuget.exe under Mono writes slashes. The processor, which
// Visual Studio writes and nuget.exe does not, and nuget.exe's Private are left
// out.
func projectReferences(t *testing.T, text string) map[string]map[string]string {
	t.Helper()
	var project struct {
		Groups []struct {
			References []struct {
				Include  string `xml:"Include,attr"`
				Metadata []struct {
					XMLName xml.Name
					Text    string `xml:",chardata"`
				} `xml:",any"`
			} `xml:"Reference"`
		} `xml:"ItemGroup"`
	}
	if err := xml.Unmarshal([]byte(text), &project); err != nil {
		t.Fatal(err)
	}
	out := map[string]map[string]string{}
	for _, g := range project.Groups {
		for _, r := range g.References {
			name, _, _ := strings.Cut(r.Include, ",")
			if out[name] != nil {
				t.Errorf("two References of %s", name)
			}
			out[name] = map[string]string{"Include": strings.Replace(r.Include, ", processorArchitecture=MSIL", "", 1)}
			for _, m := range r.Metadata {
				if m.XMLName.Local == "Private" && m.Text == "True" {
					continue
				}
				out[name][m.XMLName.Local] = strings.ReplaceAll(m.Text, "/", `\`)
			}
		}
	}
	return out
}

// referenceOrder are the assemblies of a project file's Reference items.
func referenceOrder(text string) []string {
	var out []string
	for _, match := range referenceName.FindAllStringSubmatch(text, -1) {
		out = append(out, match[1])
	}
	return out
}

var referenceName = regexp.MustCompile(`<Reference Include="([^",]+)`)

// configEntries are the package elements of a packages.config, by their id as
// written, with their attributes.
func configEntries(t *testing.T, text string) map[string]string {
	t.Helper()
	var config struct {
		Packages []struct {
			Attributes []xml.Attr `xml:",any,attr"`
		} `xml:"package"`
	}
	if err := xml.Unmarshal([]byte(text), &config); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, p := range config.Packages {
		attributes := map[string]string{}
		for _, a := range p.Attributes {
			attributes[a.Name.Local] = a.Value
		}
		out[attributes["id"]] = fmt.Sprint(attributes)
	}
	return out
}

// TestPackagesConfigUpdates compares guget's edits with nuget.exe's. guget
// keeps what nuget.exe loses and the comparison leaves out: the metadata a
// Reference already had, the order of the entries, comments and formatting. It
// moves no Reference, where nuget.exe sorts those it updates too.
func TestPackagesConfigUpdates(t *testing.T) {
	packages := packagesConfigCases(t)
	feed := configFeed(t, packages)
	for _, c := range packagesConfigUpdates {
		t.Run(c.name, func(t *testing.T) {
			root := nugetWorkspace(t, feed)
			if err := os.Remove(filepath.Join(root, "NuGet.Config")); err != nil {
				t.Fatal(err)
			}
			project, config := c.write(t, root, feed)
			before := projectReferences(t, readText(t, project))
			unchanged := nothingWritten(t, root)
			code, stdout, stderr := runHermetic(t, append(append([]string{cmp.Or(c.verb, "update")}, c.guget...), "--project", root)...)
			if code != ExitSuccess {
				t.Fatalf("code %d\n%s%s", code, stdout, stderr)
			}
			if c.unchanged {
				unchanged()
			} else {
				// Nothing is on disk: a project that lists a package misses it.
				_, err := os.Stat(config)
				if strings.Contains(stderr, "App.csproj: restore with nuget.exe or Visual Studio") != (err == nil) {
					t.Errorf("the word of the restore, with packages.config %v: %s", err, stderr)
				}
			}
			if strings.Contains(stderr, " not run") && c.says == "" || !strings.Contains(stderr, c.says) {
				t.Errorf("warnings, want %q:\n%s", c.says, stderr)
			}
			if _, err := os.Stat(c.fixture("nuget", "packages.config")); err != nil {
				if _, err := os.Stat(config); err == nil {
					t.Errorf("nuget.exe deletes packages.config")
				}
			} else if got, want := configEntries(t, readText(t, config)), configEntries(t, readText(t, c.fixture("nuget", "packages.config"))); !maps.Equal(got, want) {
				t.Errorf("packages.config\n%v\nnuget.exe\n%v", got, want)
			}
			if c.whole {
				got, want := folderFiles(t, filepath.Dir(project)), folderFiles(t, c.fixture("nuget", ""))
				for _, files := range []map[string]string{got, want} {
					files["App.csproj"] = strings.ReplaceAll(comparedProject(files["App.csproj"]), `\`, "/")
					delete(files, "packages.config")
				}
				for _, name := range slices.Sorted(maps.Keys(want)) {
					if got[name] != want[name] {
						t.Errorf("%s\n%s\nnuget.exe\n%s", name, got[name], want[name])
					}
				}
				if a, b := slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)); !slices.Equal(a, b) {
					t.Errorf("files\n%v\nnuget.exe\n%v", a, b)
				}
				return
			}
			got, want := projectReferences(t, readText(t, project)), projectReferences(t, readText(t, c.fixture("nuget", "App.csproj")))
			for name, metadata := range before {
				for key, value := range metadata {
					if want[name] != nil && key != "Include" && key != "HintPath" {
						want[name][key] = value
					}
				}
			}
			if !maps.EqualFunc(got, want, maps.Equal) {
				t.Errorf("References\n%v\nnuget.exe\n%v", got, want)
			}
			sorted := slices.IsSorted(referenceOrder(readText(t, c.fixture("start", "App.csproj"))))
			if got, want := referenceOrder(readText(t, project)), referenceOrder(readText(t, c.fixture("nuget", "App.csproj"))); sorted && !slices.Equal(got, want) {
				t.Errorf("order of the References\n%v\nnuget.exe\n%v", got, want)
			}
			for _, pair := range [][2]string{{project, "App.csproj"}, {config, "packages.config"}} {
				sameFormat(t, readText(t, c.fixture("start", pair[1])), readText(t, pair[0]))
			}
		})
	}
}

var contentItem = regexp.MustCompile(`(?m)^ *<(Content|Compile|None) Include=.*\n`)
var emptyGroup = regexp.MustCompile(`(?m)^ *<ItemGroup>\n *</ItemGroup>\n|^ *<ItemGroup />\n`)

var importStamp = regexp.MustCompile(` *<NuGetPackageImportStamp>\s*</NuGetPackageImportStamp>\n`)

// visualStudioText are texts of nuget.exe that Visual Studio and guget write
// in another way, or not at all.
var visualStudioText = strings.NewReplacer(
	"      <Private>True</Private>\n", "",
	", processorArchitecture=MSIL", "",
	"Enable NuGet Package Restore", "Use NuGet Package Restore",
	"LinkID=322105.The missing", "LinkID=322105. The missing")

// comparedProject is a project file without the items of its content files and
// packages.config, which nuget.exe does not write, without the line break
// nuget.exe drops at its end, and with visualStudioText.
func comparedProject(text string) string {
	text = visualStudioText.Replace(importStamp.ReplaceAllString(text, ""))
	return strings.TrimRight(emptyGroup.ReplaceAllString(contentItem.ReplaceAllString(strings.TrimPrefix(text, "\ufeff"), ""), ""), "\n")
}

func folderFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		out[filepath.ToSlash(rel)] = readText(t, path)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// sameFormat fails when an edit changed more than whole Reference and package
// elements: the lines without them are as they were, and so are the line
// endings and the BOM.
func sameFormat(t *testing.T, before, after string) {
	t.Helper()
	rest := func(text string) string {
		var out strings.Builder
		inside := false
		for _, line := range strings.SplitAfter(text, "\n") {
			opens := strings.Contains(line, "<Reference ") && !strings.Contains(line, "/>")
			if !opens && !inside && !strings.Contains(line, "<package ") {
				out.WriteString(line)
			}
			inside = (inside || opens) && !strings.Contains(line, "</Reference>")
		}
		return out.String()
	}
	if rest(before) != rest(after) {
		t.Errorf("other lines changed:\n%s\nbefore:\n%s", after, before)
	}
	if strings.Contains(before, "\r\n") && strings.Count(after, "\n") != strings.Count(after, "\r\n") {
		t.Errorf("mixed line endings:\n%q", after)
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
