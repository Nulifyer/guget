package ecosystem_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
)

// nugetFeed serves a NuGet V3 feed whose every package has the same
// versions, so a request for any name gets an answer: a private name that
// reached the public feed would be served, not refused.
func nugetFeed(t *testing.T) *fakeServer {
	var f *fakeServer
	f = newFakeServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := f.URL()
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		switch {
		case r.URL.Path == "/index.json":
			_ = json.NewEncoder(w).Encode(map[string]any{"version": "3.0.0", "resources": []map[string]string{
				{"@id": base + "/registration/", "@type": "RegistrationsBaseUrl/3.6.0"},
				{"@id": base + "/query", "@type": "SearchQueryService/3.5.0"},
				{"@id": base + "/flat/", "@type": "PackageBaseAddress/3.0.0"},
			}})
		case len(parts) == 4 && parts[0] == "flat" && strings.HasSuffix(parts[3], ".nuspec"):
			// Every version's .nuspec names its feed, so a test can tell
			// which feed answered.
			_, _ = w.Write([]byte(`<?xml version="1.0"?><package><metadata><id>` + parts[1] + `</id><version>` + parts[2] +
				`</version><releaseNotes>Notes from ` + base + `</releaseNotes><repository type="git" url="https://github.com/example/` + parts[1] + `" /></metadata></package>`))
		case len(parts) == 3 && parts[0] == "registration" && parts[2] == "index.json":
			var items []map[string]any
			for _, v := range []string{"1.0.0", "1.3.0", "2.0.0-beta.1", "9.9.9"} {
				items = append(items, map[string]any{"catalogEntry": map[string]any{
					"id": parts[1], "version": v, "listed": true,
					"dependencyGroups": []map[string]any{{"targetFramework": "net8.0"}},
				}})
			}
			// An unlisted version newer than every listed one.
			items = append(items, map[string]any{"catalogEntry": map[string]any{"id": parts[1], "version": "10.0.0", "listed": false}})
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{{"items": items}}})
		case r.URL.Path == "/query":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}})
		default:
			http.NotFound(w, r)
		}
	}))
	return f
}

// nugetFixture is a workspace whose NuGet.Config names a fake nuget.org and
// a private feed, with package source mapping sending Contoso.* to the
// private feed alone. One project references packages directly, with a
// PackageDownload; the other takes versions from Directory.Packages.props.
func nugetFixture(t *testing.T) *fixture {
	public := nugetFeed(t)
	private := nugetFeed(t)
	config := `<?xml version="1.0" encoding="utf-8"?>
<configuration>
  <packageSources>
    <clear />
    <add key="nuget.org" value="` + public.URL() + `/index.json" />
    <add key="private" value="` + private.URL() + `/index.json" />
  </packageSources>
  <packageSourceMapping>
    <packageSource key="private"><package pattern="Contoso.*" /></packageSource>
    <packageSource key="nuget.org"><package pattern="*" /></packageSource>
  </packageSourceMapping>
</configuration>
`
	root := writeTree(t, map[string]string{
		"NuGet.Config": config,
		"App/App.csproj": `<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>
  <ItemGroup>
    <PackageReference Include="Newtonsoft.Json" Version="1.0.0" />
    <PackageReference Include="Contoso.Secret" Version="1.0.0" />
    <PackageDownload Include="Contoso.Tools" Version="[1.0.0]" />
  </ItemGroup>
</Project>
`,
		"central/Directory.Packages.props": `<Project>
  <PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup>
  <ItemGroup>
    <PackageVersion Include="Contoso.Central" Version="1.0.0" />
    <PackageVersion Include="Serilog" Version="1.3.0" />
  </ItemGroup>
</Project>
`,
		"central/Lib/Lib.csproj": `<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>
  <ItemGroup>
    <PackageReference Include="Contoso.Central" />
    <PackageReference Include="Serilog" />
  </ItemGroup>
</Project>
`,
	})
	return &fixture{
		adapter: nuget.New(nuget.Options{}), root: root,
		// NuGet's advisories come from its sources' vulnerability data,
		// so OSV must hear nothing at all.
		osv: newOSV(t), router: newRouter(t, nil),
		private:    []string{"Contoso.Secret", "Contoso.Tools", "Contoso.Central"},
		privateReg: private, privateAsked: []string{"/registration/contoso.secret/", "/registration/contoso.tools/", "/registration/contoso.central/"},
		publicReg: public, publicAsked: []string{"/registration/newtonsoft.json/", "/registration/serilog/"},
		bump: "9.9.9",
	}
}

// NuGet's release notes come from the .nuspec of the sources package
// source mapping allows for the name: a private package's notes are read
// from the private feed, and nuget.org never hears its name.
func TestNuGetVersionNotesFollowSourceMapping(t *testing.T) {
	f := nugetFixture(t)
	adapter := f.adapter.(*nuget.Adapter)
	projects, warnings := adapter.Load(f.root, walk(t, adapter, f.root))
	if len(warnings) > 0 {
		t.Fatalf("Load warnings: %q", warnings)
	}
	var app ecosystem.Project
	for _, p := range projects {
		if p.Name == "App.csproj" {
			app = p
		}
	}
	if app.Manifest == "" {
		t.Fatalf("no App project in %+v", projects)
	}
	ctx := context.Background()
	notes, err := adapter.VersionNotes(ctx, app, "Contoso.Secret", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if want := "Notes from " + f.privateReg.URL(); notes.Text != want {
		t.Errorf("Contoso.Secret notes = %q, want %q", notes.Text, want)
	}
	if notes.Repository != "https://github.com/example/contoso.secret" {
		t.Errorf("Contoso.Secret repository = %q", notes.Repository)
	}
	if f.publicReg.heard("Contoso.Secret") {
		t.Errorf("Contoso.Secret's notes were asked of nuget.org: %q", f.publicReg.paths())
	}
	notes, err = adapter.VersionNotes(ctx, app, "Newtonsoft.Json", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if want := "Notes from " + f.publicReg.URL(); notes.Text != want {
		t.Errorf("Newtonsoft.Json notes = %q, want %q", notes.Text, want)
	}
	if got := adapter.NotesLabel(); got != "NuSpec" {
		t.Errorf("NotesLabel() = %q", got)
	}
}

// Search sends the user's text to every source, except that a query the
// mapping sends to the private feed alone, a private package's ID, never
// reaches nuget.org.
func TestNuGetSearchKeepsAPrivatelyMappedQueryFromNuGetOrg(t *testing.T) {
	f := nugetFixture(t)
	adapter := f.adapter.(*nuget.Adapter)
	projects, _ := adapter.Load(f.root, walk(t, adapter, f.root))
	var app ecosystem.Project
	for _, p := range projects {
		if p.Name == "App.csproj" {
			app = p
		}
	}
	queried := func(s *fakeServer) bool { return slices.Contains(s.paths(), "/query") }
	if _, err := adapter.Search(context.Background(), app, "Contoso.Secret", 5); err != nil {
		t.Fatal(err)
	}
	if queried(f.publicReg) {
		t.Errorf("a search for Contoso.Secret reached nuget.org: %q", f.publicReg.paths())
	}
	if !queried(f.privateReg) {
		t.Errorf("the private feed was not searched: %q", f.privateReg.paths())
	}
	if _, err := adapter.Search(context.Background(), app, "json", 5); err != nil {
		t.Fatal(err)
	}
	if !queried(f.publicReg) {
		t.Errorf("a search for json did not reach nuget.org: %q", f.publicReg.paths())
	}
}
