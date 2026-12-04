package msbuildstatic

import (
	"fmt"
	"strings"
	"testing"
)

func TestNuGetAuditSuppressItems(t *testing.T) {
	root := writeTree(t, map[string]string{
		"Directory.Build.props": `<Project><ItemGroup><NuGetAuditSuppress Include="https://github.com/advisories/GHSA-1;https://github.com/advisories/GHSA-2" /></ItemGroup></Project>`,
		"App/App.csproj": sdkProject(`<NuGetAuditSuppress Remove="https://github.com/advisories/GHSA-2" />` +
			`<NuGetAuditSuppress Include="https://github.com/advisories/GHSA-3" Condition="'$(Undecidable)' == 'x'" />` +
			`<NuGetAuditSuppress Include="$(Undecidable)" />` +
			`<PackageReference Include="Pkg" Version="1.0.0" />`),
	})
	result := evaluate(t, root, "App/App.csproj")
	var got []string
	for _, s := range result.AuditSuppressions {
		got = append(got, fmt.Sprintf("%s conditional=%v", s.URL, s.Conditional))
	}
	want := "https://github.com/advisories/GHSA-1 conditional=false\nhttps://github.com/advisories/GHSA-3 conditional=true"
	if strings.Join(got, "\n") != want {
		t.Fatalf("suppressions:\n%s\nwant:\n%s", strings.Join(got, "\n"), want)
	}
	// What static evaluation cannot decide about a suppression never blocks
	// edits of package declarations.
	for _, gap := range result.Gaps {
		if strings.Contains(gap, "NuGetAuditSuppress") {
			t.Fatalf("suppression recorded as a gap: %q", gap)
		}
	}
}
