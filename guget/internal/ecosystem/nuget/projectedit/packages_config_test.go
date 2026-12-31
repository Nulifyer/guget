package projectedit

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/edit"
)

const (
	jsonInclude = "Newtonsoft.Json, Version=13.0.0.0, Culture=neutral, PublicKeyToken=30ad4fe6b2a6aeed"
	jsonPath    = "Newtonsoft.Json.13.0.3/lib/net45/Newtonsoft.Json.dll"
)

var jsonNow = []AssemblyReference{{Assembly: "Newtonsoft.Json", Include: jsonInclude, AnyCPU: true, Path: jsonPath}}

// frameworkProject is an old-style project with the References in items.
func frameworkProject(items string) string {
	return `<?xml version="1.0" encoding="utf-8"?>
<Project ToolsVersion="15.0" xmlns="http://schemas.microsoft.com/developer/msbuild/2003">
  <ItemGroup>
` + items + `    <!-- framework -->
    <Reference Include="System" />
  </ItemGroup>
</Project>
`
}

func planned(t *testing.T, change edit.Change, err error) string {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	return string(change.After)
}

func TestSetReferences(t *testing.T) {
	const old = `Newtonsoft.Json, Version=12.0.0.0, Culture=neutral, PublicKeyToken=30ad4fe6b2a6aeed`
	const oldHint = `..\packages\Newtonsoft.Json.12.0.3\lib\net45\Newtonsoft.Json.dll`
	const newHint = `..\packages\Newtonsoft.Json.13.0.3\lib\net45\Newtonsoft.Json.dll`
	item := func(include, inner string) string {
		return "    <Reference Include=\"" + include + "\">\n" + inner + "    </Reference>\n"
	}
	hint := func(path string) string { return "      <HintPath>" + path + "</HintPath>\n" }
	const json = jsonInclude + ", processorArchitecture=MSIL"
	const private = "      <Private>True</Private>\n"
	extra := AssemblyReference{Assembly: "Extra", Include: "Extra, Version=1.0.0.0, Culture=neutral, PublicKeyToken=null", Path: "Newtonsoft.Json.13.0.3/lib/net45/Extra.dll"}
	for _, tt := range []struct {
		name, before, after string
		was                 []string
		now                 []AssemblyReference
		folder              string
	}{
		{name: "nuget.exe form", before: item(old, hint(oldHint)+private), after: item(json, hint(newHint)+private)},
		{name: "Visual Studio form", before: item(old+", processorArchitecture=MSIL", hint(oldHint)), after: item(json, hint(newHint))},
		{name: "metadata kept", before: item(old, "      <Aliases>json</Aliases>\n      <Private>False</Private>\n"+hint(oldHint)), after: item(json, "      <Aliases>json</Aliases>\n      <Private>False</Private>\n"+hint(newHint))},
		{name: "short name", before: "    <Reference Include=\"newtonsoft.json\" />\n", after: item(json, hint(newHint))},
		{name: "one line", before: "    <Reference Include=\"" + old + "\"><HintPath>" + oldHint + "</HintPath></Reference>\n", after: "    <Reference Include=\"" + json + "\"><HintPath>" + newHint + "</HintPath></Reference>\n"},
		{name: "slashes", folder: "../packages/", before: item(old, hint(strings.ReplaceAll(oldHint, `\`, "/"))+private), after: item(json, hint(strings.ReplaceAll(newHint, `\`, "/"))+private)},
		{name: "assembly added", before: item(old, hint(oldHint)+private), now: append([]AssemblyReference{extra}, jsonNow...),
			after: item(extra.Include, hint(`..\packages\Newtonsoft.Json.13.0.3\lib\net45\Extra.dll`)) + item(json, hint(newHint)+private)},
		{name: "sorted in", was: []string{"Gone"}, now: []AssemblyReference{extra}, before: item("Gone", hint(`a`)) + item("Humanizer", "") + item("EA", ""),
			after: item(extra.Include, hint(`..\packages\Newtonsoft.Json.13.0.3\lib\net45\Extra.dll`)) + item("Humanizer", "") + item("EA", "")},
		{name: "had none", before: item("Aaa", ""), after: item("Aaa", "") + item(json, hint(newHint))},
		{name: "assembly dropped", was: []string{"Newtonsoft.Json", "Gone"}, before: item("Gone, Version=1.0.0.0", hint(`..\packages\Newtonsoft.Json.12.0.3\lib\net45\Gone.dll`)) + item(old, hint(oldHint)+private), after: item(json, hint(newHint)+private)},
	} {
		for _, style := range []struct{ name, bom, newline string }{{"LF", "", "\n"}, {"CRLF and BOM", "\xef\xbb\xbf", "\r\n"}} {
			t.Run(tt.name+"/"+style.name, func(t *testing.T) {
				write := func(items string) string {
					return style.bom + strings.ReplaceAll(frameworkProject(items), "\n", style.newline)
				}
				was, now, folder := tt.was, tt.now, tt.folder
				if was == nil {
					was = []string{"Newtonsoft.Json"}
				}
				if now == nil {
					now = jsonNow
				}
				if folder == "" {
					folder = `..\packages\`
				}
				path := writeProject(t, "App.csproj", write(tt.before))
				change, err := SetReferences(nil, path, was, now, folder)
				if got, want := planned(t, change, err), write(tt.after); got != want {
					t.Errorf("got\n%s\nwant\n%s", got, want)
				}
			})
		}
	}
}

func TestSetReferencesRefuses(t *testing.T) {
	const ref = `<Reference Include="Newtonsoft.Json"><HintPath>..\packages\Newtonsoft.Json.12.0.3\lib\net45\Newtonsoft.Json.dll</HintPath></Reference>`
	for name, tt := range map[string]struct{ project, want string }{
		"condition":       {`<Project><ItemGroup Condition="'$(Configuration)' == 'Debug'">` + ref + `</ItemGroup></Project>`, "has a condition"},
		"choose":          {`<Project><Choose><When Condition="true"><ItemGroup>` + ref + `</ItemGroup></When></Choose></Project>`, "has a condition"},
		"twice":           {`<Project><ItemGroup>` + ref + ref + `</ItemGroup></Project>`, "more than one Reference"},
		"a list":          {`<Project><ItemGroup><Reference Include="Newtonsoft.Json;System" /></ItemGroup></Project>`, "in a list"},
		"attribute":       {`<Project><ItemGroup><Reference Include="Newtonsoft.Json" HintPath="a.dll" /></ItemGroup></Project>`, "in an attribute"},
		"hint with child": {`<Project><ItemGroup><Reference Include="Newtonsoft.Json"><HintPath><!-- a --></HintPath></Reference></ItemGroup></Project>`, "not plain text"},
	} {
		path := writeProject(t, "App.csproj", tt.project)
		if _, err := SetReferences(nil, path, []string{"Newtonsoft.Json"}, jsonNow, `..\packages\`); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: got %v, want %q", name, err, tt.want)
		}
	}
}

func TestPackagesFolder(t *testing.T) {
	hint := func(paths ...string) string {
		var items strings.Builder
		for _, p := range paths {
			items.WriteString(`<Reference Include="X"><HintPath>` + p + `</HintPath></Reference>`)
		}
		return frameworkProject(items.String())
	}
	for _, tt := range []struct{ project, want string }{
		{hint(`..\..\packages\Other.1.0.0\lib\O.dll`, `..\lib\My.Id.1.0.0\lib\a.dll`), `..\lib\`},
		{hint(`..\..\packages\other.1.0.0\lib\O.dll`), `..\..\packages\`},
		{hint(`$(SolutionDir)packages/My.Id.1.0/lib/a.dll`), `$(SolutionDir)packages/`},
		{hint(`..\packages\My.Id.Extra.1.0.0\lib\a.dll`), ``},
		{hint(`My.Id.1.0.0\lib\a.dll`), ``},
	} {
		got, err := PackagesFolder([]byte(tt.project), "My.Id", []string{"Other"})
		if err != nil || got != tt.want {
			t.Errorf("got %q, %v; want %q", got, err, tt.want)
		}
	}
}

func TestSetConfigPackages(t *testing.T) {
	const before = `<?xml version="1.0" encoding="utf-8"?>
<!-- top -->
<packages>
  <package id="b.lib" version="1.0.0" targetFramework="net472" allowedVersions="[1,3)" requireReinstallation="true" />
  <!-- kept -->
  <package id="D.Lib" version='1.0.0' />
</packages>
`
	for _, tt := range []struct {
		name, want string
		moved      ConfigEntry
		added      []ConfigEntry
	}{
		{name: "moved", moved: ConfigEntry{ID: "B.Lib", Version: "2.0.0", TargetFramework: "net48"},
			want: strings.Replace(before, `id="b.lib" version="1.0.0" targetFramework="net472" allowedVersions="[1,3)" requireReinstallation="true"`, `id="B.Lib" version="2.0.0" targetFramework="net48" allowedVersions="[1,3)"`, 1)},
		{name: "framework added", moved: ConfigEntry{ID: "D.Lib", Version: "2.0.0", TargetFramework: "net48"},
			want: strings.Replace(before, `version='1.0.0' />`, `version='2.0.0' targetFramework="net48" />`, 1)},
		{name: "packages added", moved: ConfigEntry{ID: "D.Lib", Version: "2.0.0", TargetFramework: "net48"},
			added: []ConfigEntry{{ID: "Z", Version: "1.0.0", TargetFramework: "net48"}, {ID: "E", Version: "1.0.0", TargetFramework: "net48"}, {ID: "C", Version: "1.0.0", TargetFramework: "net48", Development: true}, {ID: "A", Version: "1.0.0", TargetFramework: "net48"}},
			want: `<?xml version="1.0" encoding="utf-8"?>
<!-- top -->
<packages>
  <package id="A" version="1.0.0" targetFramework="net48" />
  <package id="b.lib" version="1.0.0" targetFramework="net472" allowedVersions="[1,3)" requireReinstallation="true" />
  <!-- kept -->
  <package id="C" version="1.0.0" targetFramework="net48" developmentDependency="true" />
  <package id="D.Lib" version='2.0.0' targetFramework="net48" />
  <package id="E" version="1.0.0" targetFramework="net48" />
  <package id="Z" version="1.0.0" targetFramework="net48" />
</packages>
`},
	} {
		for _, style := range []struct{ name, bom, newline string }{{"LF", "", "\n"}, {"CRLF and BOM", "\xef\xbb\xbf", "\r\n"}} {
			t.Run(tt.name+"/"+style.name, func(t *testing.T) {
				write := func(text string) string { return style.bom + strings.ReplaceAll(text, "\n", style.newline) }
				path := writeProject(t, "packages.config", write(before))
				change, err := SetConfigPackages(nil, path, tt.moved, tt.added)
				if got := planned(t, change, err); got != write(tt.want) {
					t.Errorf("got\n%s\nwant\n%s", got, write(tt.want))
				}
			})
		}
	}
	path := writeProject(t, "packages.config", before)
	if _, err := SetConfigPackages(nil, path, ConfigEntry{ID: "Gone", Version: "1.0.0"}, nil); err == nil {
		t.Error("an entry that is not listed was updated")
	}
}

func TestProperty(t *testing.T) {
	data := []byte(`<Project><PropertyGroup><RootNamespace>My &amp; App</RootNamespace><Two>1</Two><Computed>$(Two)</Computed><When Condition="'$(X)' == ''">1</When></PropertyGroup><PropertyGroup><Two>2</Two></PropertyGroup></Project>`)
	for name, want := range map[string]string{"rootnamespace": "My & App", "Two": "", "Computed": "", "When": "", "Missing": ""} {
		if got, plain := Property(data, name); plain != (want != "") || plain && got != want {
			t.Errorf("%s: %q, %v", name, got, plain)
		}
	}
}

// The items of files that go and come. Not compared with Visual Studio.
func TestSetFiles(t *testing.T) {
	const other = "    <Content Include=\"b.txt\" />\n"
	content := func(path string) ItemType {
		if strings.HasSuffix(path, ".xsd") {
			return ItemType{Kind: "None", Metadata: [][2]string{{"SubType", "Designer"}}}
		}
		if strings.HasSuffix(path, ".map") {
			return ItemType{Kind: "Content", Placed: "None"}
		}
		return ItemType{Kind: "Content"}
	}
	const schema = "    <None Include=\"%s\">\n      <SubType>Designer</SubType>\n    </None>\n"
	for _, c := range []struct {
		name, before, after, err string
		removed                  []string
		added                    []AddedFile
	}{
		{name: "removed", before: other + "    <Content Include=\"Sub\\A%20b.txt\">\n      <DependentUpon>b.txt</DependentUpon>\n    </Content>\n", after: other, removed: []string{"Sub/A b.txt"}},
		{name: "successor", before: "    <None Include=\"a-1.0.js\">\n      <X>1</X>\n    </None>\n" + other, after: "    <None Include=\"a-2.0.js\" />\n" + other,
			removed: []string{"a-1.0.js"}, added: []AddedFile{{Path: "a-2.0.js", Follows: "a-1.0.js"}}},
		{name: "successor with metadata", before: fmt.Sprintf(schema, "a-1.0.xsd") + other, after: fmt.Sprintf(schema, "a-2.0.xsd") + other,
			removed: []string{"a-1.0.xsd"}, added: []AddedFile{{Path: "a-2.0.xsd", Follows: "a-1.0.xsd"}}},
		{name: "no place to take", before: other, after: "    <Content Include=\"a.map\" />\n" + other, added: []AddedFile{{Path: "a.map"}}},
		{name: "sorted", before: "    <Content Include=\"a.txt\" />\n    <Content Include=\"c.txt\" />\n", after: "    <Content Include=\"a.txt\" />\n    <Content Include=\"B.txt\" />\n    <Content Include=\"c.txt\" />\n", added: []AddedFile{{Path: "B.txt"}}},
		{name: "has an item", before: other, after: other, added: []AddedFile{{Path: "B.txt"}}},
		{name: "wildcard", before: "    <Content Include=\"Sub\\**\\*.txt\" />\n", after: "    <Content Include=\"Sub\\**\\*.txt\" />\n", removed: []string{"Sub/a.txt"}, added: []AddedFile{{Path: "Sub/x/y.txt"}}},
		{name: "list", before: "    <Content Include=\"a.txt;b.txt\" />\n", removed: []string{"a.txt"}, err: "has the item of a.txt in a list"},
		{name: "condition", before: "    <Content Include=\"b.txt\" Condition=\"'$(X)' == ''\" />\n", removed: []string{"b.txt"}, err: "has a condition"},
		// As Visual Studio writes them (the samples 20-content-chars).
		{name: "characters MSBuild reads", before: other, after: "    <Content Include=\"a%3bb %281%29.txt\" />\n" + other + "    <Content Include=\"c%40%24%25%27.txt\" />\n",
			added: []AddedFile{{Path: "a;b (1).txt"}, {Path: "c@$%'.txt"}}},
		{name: "characters MSBuild reads, removed", before: "    <Content Include=\"a%3bb %281%29.txt\" />\n" + other, after: other, removed: []string{"a;b (1).txt"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := writeProject(t, "App.csproj", frameworkProject(c.before))
			change, err := SetFiles(nil, path, c.removed, c.added, content)
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("error %v, want %q", err, c.err)
				}
				return
			}
			if got, want := planned(t, change, err), frameworkProject(c.after); got != want {
				t.Errorf("got\n%s\nwant\n%s", got, want)
			}
		})
	}
}

// The Imports of other packages, and what a project had between them, stay.
// nuget.exe's own results are the imports cases of TestPackagesConfigUpdates.
func TestSetImports(t *testing.T) {
	path := writeProject(t, "App.csproj", frameworkProject(""))
	const old, now = "A.1.0.0/build/A.targets", "A.2.0.0/build/A.targets"
	change, err := SetImports(nil, path, nil, []string{old}, `..\packages\`)
	first := planned(t, change, err)
	if !strings.Contains(first, `<Import Project="..\packages\A.1.0.0\build\A.targets" Condition="Exists('..\packages\A.1.0.0\build\A.targets')" />`) {
		t.Fatalf("added:\n%s", first)
	}
	path = writeProject(t, "App.csproj", first)
	change, err = SetImports(nil, path, []string{old}, []string{now}, `..\packages\`)
	if got, want := planned(t, change, err), strings.ReplaceAll(first, "A.1.0.0", "A.2.0.0"); got != want {
		t.Errorf("moved\n%s\nwant\n%s", got, want)
	}
	change, err = SetImports(nil, path, []string{old}, nil, "")
	if got := planned(t, change, err); got != frameworkProject("") {
		t.Errorf("removed\n%s", got)
	}
	if _, err := SetImports(nil, path, nil, []string{"A'.1.0.0/build/A.targets"}, ""); err == nil {
		t.Error("a path with a quote is written")
	}
}

// Visual Studio leaves an empty NuGetPackageImportStamp when an import changes.
func TestSetImportsStamps(t *testing.T) {
	project := func(properties string) string {
		return strings.Replace(frameworkProject(""), "  <ItemGroup>\n", "  <PropertyGroup Condition=\"a\">\n    <B />\n  </PropertyGroup>\n  <PropertyGroup>\n    <A>1</A>\n"+properties+"  </PropertyGroup>\n  <ItemGroup>\n", 1)
	}
	const stamp = "    <NuGetPackageImportStamp>\n    </NuGetPackageImportStamp>\n"
	for before, want := range map[string]string{
		"":    stamp,
		stamp: stamp,
		"    <NuGetPackageImportStamp>af617720</NuGetPackageImportStamp>\n":          stamp,
		"    <NuGetPackageImportStamp Condition=\"a\">b</NuGetPackageImportStamp>\n": "    <NuGetPackageImportStamp Condition=\"a\">b</NuGetPackageImportStamp>\n",
	} {
		path := writeProject(t, "App.csproj", project(before))
		change, err := SetImports(nil, path, []string{"A.1.0.0/build/A.targets"}, nil, "")
		if got := planned(t, change, err); got != project(want) {
			t.Errorf("got\n%s\nwant\n%s", got, project(want))
		}
	}
}

// A group goes with its last item, but not with a comment in it.
func TestAnEmptiedGroupGoes(t *testing.T) {
	const group, other = "  <ItemGroup>\n    <None Include=\"packages.config\" />\n  </ItemGroup>\n", "  <ItemGroup>\n    <None Include=\"a.txt\" />\n  </ItemGroup>\n"
	kept := strings.Replace(group, "    <None", "    <!-- why -->\n    <None", 1)
	for before, want := range map[string]string{
		group + other: other,
		other + kept:  other + "  <ItemGroup>\n    <!-- why -->\n  </ItemGroup>\n",
	} {
		path := writeProject(t, "App.csproj", "<Project>\n"+before+"</Project>\n")
		change, err := SetFiles(nil, path, []string{"packages.config"}, nil, nil)
		if got := planned(t, change, err); got != "<Project>\n"+want+"</Project>\n" {
			t.Errorf("got\n%s\nwant\n%s", got, want)
		}
	}
	path := writeProject(t, "App.csproj", "<Project>\n"+`  <ItemGroup>
    <Reference Include="A"><HintPath>a</HintPath></Reference>
  </ItemGroup>
`+other+"</Project>\n")
	change, err := SetReferences(nil, path, []string{"A"}, nil, "")
	if got := planned(t, change, err); got != "<Project>\n"+other+"</Project>\n" {
		t.Errorf("got\n%s", got)
	}
}
