package ecosystem_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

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
			}})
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
