package nuget

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
)

// configSearchState lists no package and has the packages of needs, "Id
// Version" to "Id range"s.
func configSearchState(versions int, needs func(id string, version int) []string) *configState {
	return &configState{
		target: framework.ParseTargetFramework("net48"), listed: map[string]msbuild.ConfigPackage{}, names: map[string]string{},
		versions: map[[2]string]*configVersion{}, followed: map[[2]string]configFollowed{},
		info: func(id string) *feed.PackageInfo {
			info := &feed.PackageInfo{ID: id}
			for v := versions; v > 0; v-- {
				group := feed.DependencyGroup{TargetFramework: ".NETFramework4.8"}
				for _, need := range needs(id, v) {
					name, text, _ := strings.Cut(need, " ")
					group.Dependencies = append(group.Dependencies, feed.PackageDependency{ID: name, Range: text})
				}
				info.Versions = append(info.Versions, feed.PackageVersion{SemVer: nugetversion.ParseSemVer(fmt.Sprintf("%d.0.0", v)), DependencyGroups: []feed.DependencyGroup{group}})
			}
			return info
		},
	}
}

// The search for the packages an edit adds stops after maxConfigTries, and
// goes back past the packages without a part in what failed.
func TestConfigSearchIsBounded(t *testing.T) {
	first := nugetversion.ParseSemVer("1.0.0")
	chain := func(id string, next string) []string {
		var n int
		_, _ = fmt.Sscanf(id, "p%d", &n)
		if n < 30 {
			return []string{fmt.Sprintf("p%d %s", n+1, next)}
		}
		return nil
	}
	// Thirty packages with twenty versions each, and one that no version fits.
	apart := configSearchState(20, func(id string, _ int) []string {
		if id == "root" {
			return []string{"p1 [1.0.0, )", "none [99.0.0, )"}
		}
		return chain(id, "[1.0.0, )")
	})
	if got := apart.follow("root", first, nil, true); got.err != nil || len(got.lacks) != 1 || got.lacks[0].need.id != "none" || len(got.adds) != 30 {
		t.Errorf("a need no version meets: %d adds, lacks %v, %v", len(got.adds), got.lacks, got.err)
	}
	// Each version of each has a part in the failure at the end.
	tangled := configSearchState(20, func(id string, _ int) []string {
		if id == "root" {
			return []string{"p1 [1.0.0, )"}
		}
		if id == "p30" {
			return []string{"none [99.0.0, )"}
		}
		return chain(id, "[1.0.0, )")
	})
	if got := tangled.follow("root", first, nil, true); !errors.Is(got.err, errConfigTries) {
		t.Errorf("err %v, want %v", got.err, errConfigTries)
	}
}
