package model

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
)

// published builds a list, newest first as given: "~x" marks a version the
// project cannot use, "!" an unlisted one.
func published(v ecosystem.Versioning, specs ...string) []ecosystem.PublishedVersion {
	var out []ecosystem.PublishedVersion
	for _, spec := range specs {
		var p ecosystem.PublishedVersion
		spec, p.Unlisted = strings.CutSuffix(spec, "!")
		version, incompatible := strings.CutSuffix(spec, "~x")
		if incompatible {
			p.Compat = ecosystem.Incompatible
		}
		p.Version, p.Prerelease = version, v.Prerelease(version)
		out = append(out, p)
	}
	return out
}

// A row's versions are those every project's list has, matched by spelling
// or, where spellings differ, by the ecosystem's equality (NuGet's 2.0 is
// 2.0.0), each Unlisted when any list says so and as usable as the worst.
func TestCommonVersionsKeepsWhatEveryListHas(t *testing.T) {
	v := nugetversion.Versioning{}
	a := published(v, "3.0.0", "2.0.0", "1.0.0!", "0.9.0")
	b := published(v, "3.0.0~x", "2.0", "1.0.0", "0.5.0")
	c := published(v, "3.0.0", "2.0.0", "1.0.0", "0.9.0")
	got := commonVersions(v, []*ecosystem.Assessment{{Versions: a}, nil, {Versions: b}, {Err: "offline", Versions: a[:1]}, {Versions: c}})
	var spelled []string
	for _, pv := range got {
		spelled = append(spelled, fmt.Sprintf("%s unlisted=%t compat=%d", pv.Version, pv.Unlisted, pv.Compat))
	}
	want := []string{
		fmt.Sprintf("3.0.0 unlisted=false compat=%d", ecosystem.Incompatible),
		fmt.Sprintf("2.0.0 unlisted=false compat=%d", ecosystem.Compatibility(0)),
		fmt.Sprintf("1.0.0 unlisted=true compat=%d", ecosystem.Compatibility(0)),
	}
	if !slices.Equal(spelled, want) {
		t.Errorf("common versions\n%q\nwant\n%q", spelled, want)
	}
}

// A package with thousands of releases declared in many projects, as
// typescript is in a large monorepo, is merged in one pass a list.
func BenchmarkCommonVersions(b *testing.B) {
	v := npm.Versioning{}
	var specs []string
	for major := 4; major >= 0; major-- {
		for minor := 29; minor >= 0; minor-- {
			for patch := 19; patch >= 0; patch-- {
				specs = append(specs, fmt.Sprintf("%d.%d.%d", major, minor, patch))
			}
		}
	}
	var assessments []*ecosystem.Assessment
	for range 20 {
		assessments = append(assessments, &ecosystem.Assessment{Versions: published(v, specs...)})
	}
	b.ResetTimer()
	for range b.N {
		commonVersions(v, assessments)
	}
}

func TestEveryVersionMergesWhatEachListSays(t *testing.T) {
	v := npm.Versioning{}
	pv := func(version string, compat ecosystem.Compatibility, reason string) ecosystem.PublishedVersion {
		return ecosystem.PublishedVersion{Version: version, Compat: compat, Reason: reason}
	}
	advisory := ecosystem.Advisory{ID: "GHSA-1"}
	one := []ecosystem.PublishedVersion{pv("3.0.0", ecosystem.Incompatible, "same"), pv("2.0.0", ecosystem.Compatible, ""), pv("1.0.0", ecosystem.Compatible, "")}
	two := []ecosystem.PublishedVersion{pv("3.0.0", ecosystem.Incompatible, "same"), pv("2.5.0", ecosystem.Compatible, ""), pv("2.0.0", ecosystem.Incompatible, "why"), pv("1.0.0", ecosystem.Compatible, "")}
	two[2].WarnOnly, two[3].Advisories, two[3].Deprecated = true, []ecosystem.Advisory{advisory}, "old"
	got := EveryVersion(v, [][]ecosystem.PublishedVersion{one, two}, func(i int, pv *ecosystem.PublishedVersion) string {
		if pv == nil {
			return fmt.Sprintf("%d lacks it", i)
		}
		return fmt.Sprintf("%d: %s", i, pv.Reason)
	})
	var said []string
	for _, pv := range got {
		said = append(said, fmt.Sprintf("%s %s %q %t %d %q", pv.Version, pv.Compat, pv.Reason, pv.WarnOnly, len(pv.Advisories), pv.Deprecated))
	}
	want := []string{
		`3.0.0 incompatible "same" false 0 ""`,
		`2.5.0 incompatible "0 lacks it" false 0 ""`,
		`2.0.0 incompatible "1: why" true 0 ""`,
		`1.0.0 compatible "" false 1 "old"`,
	}
	if !slices.Equal(said, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(said, "\n"), strings.Join(want, "\n"))
	}
	if one[1].Compat != ecosystem.Compatible || len(one[2].Advisories) != 0 {
		t.Error("the lists changed")
	}
}
