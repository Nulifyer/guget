package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// update without a package goes on when no source has a package that a central
// file gives a version, referenced or not.
func TestUpdateGoesOnPastACentralPackageNoSourceHas(t *testing.T) {
	for reference, want := range map[string]ExitCode{"": ExitSuccess, `<PackageReference Include="Gone"/>`: ExitPartial} {
		tc := bulkCase{feeds: oneFeed(packageA), files: map[string]string{
			"Directory.Packages.props": `<Project>` + testCPMOn + `<ItemGroup><PackageVersion Include="A" Version="1.0.0"/><PackageVersion Include="Gone" Version="1.0.0"/></ItemGroup></Project>`,
			"one/one.csproj":           shapeProject(fmt.Sprintf(`<ItemGroup><PackageReference Include="A"/>%s</ItemGroup>`, reference)),
		}}
		tc.serve(t)
		root := tc.write(t)
		code, _, stderr := runHermetic(t, "update", "--project", root)
		if props := readFile(t, filepath.Join(root, "Directory.Packages.props")); code != want || !strings.Contains(props, `"A" Version="2.0.0"`) {
			t.Errorf("reference %q: exit %d, want %d\n%s\n%s", reference, code, want, stderr, props)
		}
	}
}
