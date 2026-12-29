package main

import (
	"slices"
	"strings"
	"testing"
)

// Under CentralPackageTransitivePinningEnabled a central version no project
// references sets the version of a package projects get through others. The
// property it takes that from stays while no source has the package, and the
// reason names it, as it does for a package a project references.
func TestAPinNoSourceHasKeepsItsProperty(t *testing.T) {
	const why = `package "B" not found (B in Directory.Packages.props)`
	tc := bulkCase{
		feeds: oneFeed(packageA, nugetPackage("C", "1.0.0", "2.0.0")),
		files: map[string]string{
			"Directory.Packages.props": strings.NewReplacer("%s</PropertyGroup>", "<V>1.0.0</V></PropertyGroup>",
				"%s</ItemGroup>", `<PackageVersion Include="A" Version="$(V)"/><PackageVersion Include="B" Version="$(V)"/><PackageVersion Include="C" Version="1.0.0"/></ItemGroup>`).Replace(pinnedCentral),
			"one/one.csproj": shapeProject(`<ItemGroup><PackageReference Include="A"/><PackageReference Include="C"/></ItemGroup>`),
		},
	}
	tc.serve(t)
	moves := []string{"Directory.Packages.props C 2.0.0"}
	if got, said := tc.ctrlUMoves(t); !slices.Equal(got, moves) || !strings.Contains(said, "A stays in one.csproj: "+why) {
		t.Errorf("ctrl+u moved %q, want %q and %q\n%s", got, moves, why, said)
	}
	if got, said := tc.updateMoves(t); !slices.Equal(got, moves) || !strings.Contains(said, why) {
		t.Errorf("update moved %q, want %q and %q\n%s", got, moves, why, said)
	}
	if u := (singleCase{bulkCase: tc, pkg: "A"}).pressed(t); len(u.moves) > 0 || !strings.Contains(u.said, why) {
		t.Errorf("u: %+v, want no move and %q", u, why)
	}
	root := tc.write(t)
	before := declaredIn(t, root)
	code, _, stderr := runHermetic(t, "update", "A", "--project", root, "--all")
	if got := movedIn(t, root, before, nil); code != ExitSource || len(got) > 0 || !strings.Contains(stderr, why) {
		t.Errorf("update A: exit %d, moved %q, want exit %d and %q\n%s", code, got, ExitSource, why, stderr)
	}
}
