package projectedit

import (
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
	const private = "      <Private>True</Private>\n"
	extra := AssemblyReference{Assembly: "Extra", Include: "Extra, Version=1.0.0.0, Culture=neutral, PublicKeyToken=null", Path: "Newtonsoft.Json.13.0.3/lib/net45/Extra.dll"}
	for _, tt := range []struct {
		name, before, after string
		was                 []string
		now                 []AssemblyReference
		folder              string
	}{
		{name: "nuget.exe form", before: item(old, hint(oldHint)+private), after: item(jsonInclude, hint(newHint)+private)},
		{name: "private added", before: item(old, hint(oldHint)), after: item(jsonInclude, hint(newHint)+private)},
		{name: "processor kept", before: item(old+", processorArchitecture=MSIL", hint(oldHint)+private), after: item(jsonInclude+", processorArchitecture=MSIL", hint(newHint)+private)},
		{name: "metadata kept", before: item(old, "      <Aliases>json</Aliases>\n      <Private>False</Private>\n"+hint(oldHint)), after: item(jsonInclude, "      <Aliases>json</Aliases>\n      <Private>False</Private>\n"+hint(newHint))},
		{name: "short name", before: "    <Reference Include=\"newtonsoft.json\" />\n", after: item(jsonInclude, hint(newHint)+private)},
		{name: "one line", before: "    <Reference Include=\"" + old + "\"><HintPath>" + oldHint + "</HintPath></Reference>\n", after: "    <Reference Include=\"" + jsonInclude + "\"><HintPath>" + newHint + "</HintPath><Private>True</Private></Reference>\n"},
		{name: "slashes", folder: "../packages/", before: item(old, hint(strings.ReplaceAll(oldHint, `\`, "/"))+private), after: item(jsonInclude, hint(strings.ReplaceAll(newHint, `\`, "/"))+private)},
		{name: "assembly added", before: item(old, hint(oldHint)+private), now: append([]AssemblyReference{extra}, jsonNow...),
			after: item(extra.Include, hint(`..\packages\Newtonsoft.Json.13.0.3\lib\net45\Extra.dll`)+private) + item(jsonInclude, hint(newHint)+private)},
		{name: "sorted in", was: []string{"Gone"}, now: []AssemblyReference{extra}, before: item("Gone", hint(`a`)) + item("Humanizer", "") + item("EA", ""),
			after: item(extra.Include, hint(`..\packages\Newtonsoft.Json.13.0.3\lib\net45\Extra.dll`)+private) + item("Humanizer", "") + item("EA", "")},
		{name: "had none", before: item("Aaa", ""), after: item("Aaa", "") + item(jsonInclude, hint(newHint)+private)},
		{name: "assembly dropped", was: []string{"Newtonsoft.Json", "Gone"}, before: item("Gone, Version=1.0.0.0", hint(`..\packages\Newtonsoft.Json.12.0.3\lib\net45\Gone.dll`)) + item(old, hint(oldHint)+private), after: item(jsonInclude, hint(newHint)+private)},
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
