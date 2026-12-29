package updates_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/ecosystem/pypi"
	"github.com/nulifyer/guget/internal/updates"
)

// versions builds a version list, newest first, from specs in any order: a
// "!" suffix marks a version unlisted, "~x" incompatible, "~f" usable
// through a fallback, "~c" compatible, "~u" unchecked; otherwise Compat is
// unknown.
func versions(v ecosystem.Versioning, specs ...string) []ecosystem.PublishedVersion {
	var out []ecosystem.PublishedVersion
	for _, spec := range specs {
		var p ecosystem.PublishedVersion
		spec, p.Unlisted = strings.CutSuffix(spec, "!")
		version, compat, _ := strings.Cut(spec, "~")
		switch compat {
		case "x":
			p.Compat = ecosystem.Incompatible
		case "f":
			p.Compat = ecosystem.Fallback
		case "c":
			p.Compat = ecosystem.Compatible
		case "u":
			p.Compat = ecosystem.Unchecked
		}
		p.Version, p.Prerelease = version, v.Prerelease(version)
		out = append(out, p)
	}
	slices.SortStableFunc(out, func(a, b ecosystem.PublishedVersion) int {
		c, _ := v.Compare(b.Version, a.Version)
		return c
	})
	return out
}

func floor(version, spec string) updates.Floor { return updates.Floor{Version: version, Spec: spec} }

func pin(version, spec string) updates.Floor {
	return updates.Floor{Version: version, Spec: spec, Pinned: true}
}

const (
	patch = ecosystem.ChangePatch
	minor = ecosystem.ChangeMinor
	major = ecosystem.ChangeMajor
)

func TestChoose(t *testing.T) {
	semver, exact := npm.Versioning{}, npm.ExactVersioning{}
	pep440, nuget := pypi.Versioning{}, nugetversion.Versioning{}
	cases := []struct {
		name        string
		v           ecosystem.Versioning
		versions    []string
		floors      []updates.Floor
		pastSpec    bool
		recommended string
		policy      updates.Policy
		want        updates.Offer
	}{
		// Ranges: u stays inside the spec, a leaves it.
		{"npm u stays in range", semver, []string{"1.0.0", "1.2.0", "2.0.0"}, []updates.Floor{floor("1.0.0", "^1.0.0")}, false, "", updates.CompatibleStable,
			updates.Offer{Candidate: "1.2.0", Update: "1.2.0", Latest: "2.0.0", LatestUpdate: "2.0.0", UpdateChange: minor, LatestChange: major, Limit: updates.LimitRange}},
		{"npm compatible stays in range", semver, []string{"1.0.0", "1.2.0", "2.0.0"}, []updates.Floor{floor("1.0.0", "^1.0.0")}, false, "", updates.Compatible,
			updates.Offer{Candidate: "1.2.0", Prerelease: true, Update: "1.2.0", Latest: "2.0.0", LatestUpdate: "2.0.0", UpdateChange: minor, LatestChange: major, Limit: updates.LimitRange}},
		{"npm stable leaves the range", semver, []string{"1.0.0", "1.2.0", "2.0.0"}, []updates.Floor{floor("1.0.0", "^1.0.0")}, false, "", updates.Stable,
			updates.Offer{Candidate: "2.0.0", Update: "2.0.0", Latest: "2.0.0", LatestUpdate: "2.0.0", UpdateChange: major, LatestChange: major}},
		{"unknown policy is compatible-stable", semver, []string{"1.0.0", "1.2.0", "2.0.0"}, []updates.Floor{floor("1.0.0", "^1.0.0")}, false, "", "newest",
			updates.Offer{Candidate: "1.2.0", Update: "1.2.0", Latest: "2.0.0", LatestUpdate: "2.0.0", UpdateChange: minor, LatestChange: major, Limit: updates.LimitRange}},
		// Recommended caps a, and u only under stable.
		{"recommended caps a", semver, []string{"1.0.0", "1.2.0", "2.0.0", "3.0.0"}, []updates.Floor{floor("1.0.0", "^1.0.0")}, false, "2.0.0", updates.CompatibleStable,
			updates.Offer{Candidate: "1.2.0", Update: "1.2.0", Latest: "2.0.0", LatestUpdate: "2.0.0", UpdateChange: minor, LatestChange: major, Limit: updates.LimitRange}},
		{"recommended caps u under stable", semver, []string{"1.0.0", "1.2.0", "2.0.0", "3.0.0"}, []updates.Floor{floor("1.0.0", "^1.0.0")}, false, "2.0.0", updates.Stable,
			updates.Offer{Candidate: "2.0.0", Update: "2.0.0", Latest: "2.0.0", LatestUpdate: "2.0.0", UpdateChange: major, LatestChange: major}},
		{"recommended does not cap compatible u", semver, []string{"1.0.0", "1.2.0"}, []updates.Floor{floor("1.0.0", "^1.0.0")}, false, "1.0.0", updates.CompatibleStable,
			updates.Offer{Candidate: "1.2.0", Update: "1.2.0", Latest: "1.0.0", UpdateChange: minor}},
		// The prerelease rule.
		{"prerelease floor follows prereleases the spec allows", semver, []string{"1.0.0-beta.1", "1.0.0-beta.2", "1.1.0-beta.1"}, []updates.Floor{floor("1.0.0-beta.1", "^1.0.0-beta.1")}, false, "", updates.CompatibleStable,
			updates.Offer{Candidate: "1.0.0-beta.2", Prerelease: true, Update: "1.0.0-beta.2", Latest: "1.1.0-beta.1", LatestUpdate: "1.1.0-beta.1", UpdateChange: patch, LatestChange: minor, Limit: updates.LimitRange}},
		{"prerelease floor moves to a newer stable", semver, []string{"1.0.0-beta.1", "1.0.0", "1.0.1-beta.1"}, []updates.Floor{floor("1.0.0-beta.1", "^1.0.0-beta.1")}, false, "", updates.CompatibleStable,
			updates.Offer{Candidate: "1.0.0", Update: "1.0.0", Latest: "1.0.0", LatestUpdate: "1.0.0", UpdateChange: patch, LatestChange: patch}},
		{"compatible counts prereleases the resolver accepts", semver, []string{"1.0.0", "1.1.0", "1.2.0-beta.1"}, []updates.Floor{floor("1.0.0", "^1.0.0")}, false, "", updates.Compatible,
			updates.Offer{Candidate: "1.1.0", Prerelease: true, Update: "1.1.0", Latest: "1.1.0", LatestUpdate: "1.1.0", UpdateChange: minor, LatestChange: minor}},
		{"the spec's lower bound decides the prerelease rule", nuget, []string{"11.0.0", "11.1.0-beta"}, []updates.Floor{floor("11.0.0", "[11.0.0-preview.1,)")}, true, "", updates.CompatibleStable,
			updates.Offer{Candidate: "11.1.0-beta", Prerelease: true, Update: "11.1.0-beta", Latest: "11.1.0-beta", LatestUpdate: "11.1.0-beta", UpdateChange: minor, LatestChange: minor}},
		{"a stable lower bound ignores prereleases", nuget, []string{"11.0.0", "11.1.0-beta"}, []updates.Floor{floor("11.0.0", "11.0.0")}, true, "", updates.CompatibleStable,
			updates.Offer{Candidate: "11.0.0", Latest: "11.0.0"}},
		// Compatibility.
		{"incompatible newer version is skipped and named", semver, []string{"1.0.0", "1.1.0", "1.2.0~x"}, []updates.Floor{floor("1.0.0", "^1.0.0")}, false, "", updates.CompatibleStable,
			updates.Offer{Candidate: "1.1.0", Update: "1.1.0", Latest: "1.2.0", LatestCompat: ecosystem.Incompatible, LatestUpdate: "1.2.0", UpdateChange: minor, LatestChange: minor, Skipped: "1.2.0", Limit: updates.LimitPlatform}},
		{"stable takes the incompatible version", semver, []string{"1.0.0", "1.1.0", "1.2.0~x"}, []updates.Floor{floor("1.0.0", "^1.0.0")}, false, "", updates.Stable,
			updates.Offer{Candidate: "1.2.0", Compat: ecosystem.Incompatible, Update: "1.2.0", Latest: "1.2.0", LatestCompat: ecosystem.Incompatible, LatestUpdate: "1.2.0", UpdateChange: minor, LatestChange: minor}},
		{"fallback counts as compatible", nuget, []string{"1.0.0~c", "2.0.0~f"}, []updates.Floor{floor("1.0.0", "1.0.0")}, true, "", updates.CompatibleStable,
			updates.Offer{Candidate: "2.0.0", Compat: ecosystem.Fallback, Update: "2.0.0", Latest: "2.0.0", LatestCompat: ecosystem.Fallback, LatestUpdate: "2.0.0", UpdateChange: major, LatestChange: major}},
		{"nothing compatible", nuget, []string{"1.0.0~x", "2.0.0~x"}, []updates.Floor{floor("1.0.0", "1.0.0")}, true, "", updates.CompatibleStable,
			updates.Offer{Latest: "2.0.0", LatestCompat: ecosystem.Incompatible, LatestUpdate: "2.0.0", LatestChange: major, Skipped: "2.0.0", Limit: updates.LimitPlatform}},
		{"unchecked versions are not offered", semver, []string{"1.0.0", "1.1.0~u", "1.2.0~x"}, []updates.Floor{floor("1.0.0", "^1.0.0")}, false, "", updates.CompatibleStable,
			updates.Offer{Candidate: "1.0.0", Latest: "1.2.0", LatestCompat: ecosystem.Incompatible, LatestUpdate: "1.2.0", LatestChange: minor, Skipped: "1.2.0", Limit: updates.LimitPlatform}},
		{"stable takes an unchecked version", semver, []string{"1.0.0", "1.1.0~u"}, []updates.Floor{floor("1.0.0", "^1.0.0")}, false, "", updates.Stable,
			updates.Offer{Candidate: "1.1.0", Compat: ecosystem.Unchecked, Update: "1.1.0", Latest: "1.1.0", LatestCompat: ecosystem.Unchecked, LatestUpdate: "1.1.0", UpdateChange: minor, LatestChange: minor}},
		// Pins and specs.
		{"a pin's spec does not limit u", semver, []string{"1.0.0", "2.0.0"}, []updates.Floor{pin("1.0.0", "1.0.0")}, false, "", updates.CompatibleStable,
			updates.Offer{Candidate: "2.0.0", Update: "2.0.0", Latest: "2.0.0", LatestUpdate: "2.0.0", UpdateChange: major, LatestChange: major}},
		{"a pin's constraints limit u", pep440, []string{"2.0.0", "2.2.5", "2.3.0", "3.0.0"}, []updates.Floor{{Version: "2.0.0", Spec: "==2.0.0,<2.3", Pinned: true, Constraints: "<2.3"}}, false, "", updates.CompatibleStable,
			updates.Offer{Candidate: "2.2.5", Update: "2.2.5", Latest: "3.0.0", LatestUpdate: "3.0.0", UpdateChange: minor, LatestChange: major, Limit: updates.LimitConstraints}},
		{"an exact spec holds u", semver, []string{"1.0.0", "2.0.0"}, []updates.Floor{floor("1.0.0", "1.0.0")}, false, "", updates.CompatibleStable,
			updates.Offer{Candidate: "1.0.0", Latest: "2.0.0", LatestUpdate: "2.0.0", LatestChange: major, Limit: updates.LimitRange}},
		{"a spec the resolver cannot judge allows nothing", semver, []string{"1.0.0", "2.0.0"}, []updates.Floor{floor("1.0.0", "workspace:*")}, false, "", updates.CompatibleStable,
			updates.Offer{Latest: "2.0.0", LatestUpdate: "2.0.0", LatestChange: major, Limit: updates.LimitRange}},
		{"exact versions update past the spec", exact, []string{"3.6.0", "3.7.1", "4.0.0"}, []updates.Floor{floor("3.6.0", "3.6.0")}, true, "", updates.CompatibleStable,
			updates.Offer{Candidate: "4.0.0", Update: "4.0.0", Latest: "4.0.0", LatestUpdate: "4.0.0", UpdateChange: major, LatestChange: major}},
		{"constraints limit u past the spec", pep440, []string{"2.0", "2.31.0", "2.34.2"}, []updates.Floor{{Version: "2.0", Spec: ">=2.0,<2.32", Constraints: "<2.32"}}, true, "", updates.CompatibleStable,
			updates.Offer{Candidate: "2.31.0", Update: "2.31.0", Latest: "2.34.2", LatestUpdate: "2.34.2", UpdateChange: minor, LatestChange: minor, Limit: updates.LimitConstraints}},
		{"past the spec, u stops at recommended", semver, []string{"1.0.0", "1.5.0", "2.0.0", "3.0.0"}, []updates.Floor{floor("1.0.0", "^1.0.0")}, true, "2.0.0", updates.CompatibleStable,
			updates.Offer{Candidate: "2.0.0", Update: "2.0.0", Latest: "2.0.0", LatestUpdate: "2.0.0", UpdateChange: major, LatestChange: major}},
		{"past the spec, the spec may still pass recommended", semver, []string{"1.0.0", "1.5.0", "2.0.0"}, []updates.Floor{floor("1.0.0", "^1.0.0")}, true, "1.4.0", updates.CompatibleStable,
			updates.Offer{Candidate: "1.5.0", Update: "1.5.0", Latest: "1.0.0", UpdateChange: minor}},
		{"past the spec, pip still falls back to prereleases", pep440, []string{"1.0", "2.0b1", "2.0b2"}, []updates.Floor{floor("", ">=1.5")}, true, "", updates.CompatibleStable,
			updates.Offer{Candidate: "2.0b2", Prerelease: true, Update: "2.0b2", Latest: "1.0", UpdateChange: major}},
		{"exact versions stay without PastSpec", exact, []string{"3.6.0", "3.7.1", "4.0.0"}, []updates.Floor{floor("3.6.0", "3.6.0")}, false, "", updates.CompatibleStable,
			updates.Offer{Candidate: "3.6.0", Latest: "4.0.0", LatestUpdate: "4.0.0", LatestChange: major, Limit: updates.LimitRange}},
		{"an unchecked newer version is named", semver, []string{"1.0.0", "1.1.0~u"}, []updates.Floor{floor("1.0.0", "^1.0.0")}, true, "", updates.CompatibleStable,
			updates.Offer{Candidate: "1.0.0", Latest: "1.1.0", LatestCompat: ecosystem.Unchecked, LatestUpdate: "1.1.0", LatestChange: minor, Limit: updates.LimitUnchecked}},
		{"a hold keeps u inside it", semver, []string{"5.3.3", "5.3.4", "5.4.0"}, []updates.Floor{{Version: "5.3.3", Spec: "~5.3.3", Held: true}}, true, "", updates.CompatibleStable,
			updates.Offer{Candidate: "5.3.4", Update: "5.3.4", Latest: "5.4.0", LatestUpdate: "5.4.0", UpdateChange: patch, LatestChange: minor, Unheld: "5.4.0", UnheldChange: minor, Limit: updates.LimitHold}},
		{"a hold with nothing past it usable is the platform's", semver, []string{"5.3.3", "5.4.0~x"}, []updates.Floor{{Version: "5.3.3", Spec: "~5.3.3", Held: true}}, true, "", updates.CompatibleStable,
			updates.Offer{Candidate: "5.3.3", Latest: "5.4.0", LatestCompat: ecosystem.Incompatible, LatestUpdate: "5.4.0", LatestChange: minor, Skipped: "5.4.0", Limit: updates.LimitPlatform}},
		{"past the spec, nothing holds u", semver, []string{"1.0.0", "2.0.0"}, []updates.Floor{floor("1.0.0", "^1.0.0")}, true, "", updates.CompatibleStable,
			updates.Offer{Candidate: "2.0.0", Update: "2.0.0", Latest: "2.0.0", LatestUpdate: "2.0.0", UpdateChange: major, LatestChange: major}},
		// Floors.
		{"never below the version in use", semver, []string{"1.0.0", "1.2.0"}, []updates.Floor{floor("1.5.0", "^1.0.0")}, false, "", updates.CompatibleStable,
			updates.Offer{Candidate: "1.2.0", Latest: "1.2.0"}},
		{"diverged floors converge", semver, []string{"1.0.0", "1.2.0", "1.5.0"}, []updates.Floor{floor("1.0.0", "^1.0.0"), floor("1.5.0", "^1.5.0")}, false, "", updates.CompatibleStable,
			updates.Offer{Candidate: "1.5.0", Update: "1.5.0", Latest: "1.5.0", LatestUpdate: "1.5.0", UpdateChange: minor, LatestChange: minor}},
		{"diverged floors never lower the newest", nuget, []string{"1.0.0", "2.0.0"}, []updates.Floor{floor("1.0.0", "1.0.0"), floor("3.0.0", "3.0.0")}, true, "", updates.CompatibleStable,
			updates.Offer{Candidate: "2.0.0", Latest: "2.0.0"}},
		{"diverged floors follow the newest one's prerelease", nuget, []string{"1.0.0", "2.0.0", "3.0.0-beta", "3.0.0-rc"}, []updates.Floor{floor("1.0.0", "1.0.0"), floor("3.0.0-beta", "3.0.0-beta")}, true, "", updates.CompatibleStable,
			updates.Offer{Candidate: "3.0.0-rc", Prerelease: true, Update: "3.0.0-rc", Latest: "3.0.0-rc", LatestUpdate: "3.0.0-rc", UpdateChange: major, LatestChange: major}},
		{"diverged floors move to a stable newer than the newest", nuget, []string{"1.0.0", "3.0.0-beta", "3.0.0", "4.0.0-alpha"}, []updates.Floor{floor("1.0.0", "1.0.0"), floor("3.0.0-beta", "3.0.0-beta")}, true, "", updates.CompatibleStable,
			updates.Offer{Candidate: "3.0.0", Update: "3.0.0", Latest: "3.0.0", LatestUpdate: "3.0.0", UpdateChange: major, LatestChange: major}},
		{"a floor with no known version is raised by anything", nuget, []string{"1.0.0", "2.0.0"}, []updates.Floor{floor("", "(,3.0.0)")}, true, "", updates.CompatibleStable,
			updates.Offer{Candidate: "2.0.0", Update: "2.0.0", Latest: "2.0.0", LatestUpdate: "2.0.0"}},
		{"the spec's floor stands in for an unknown version", nuget, []string{"1.0.0", "2.0.0"}, []updates.Floor{floor("", "2.0.0")}, true, "", updates.CompatibleStable,
			updates.Offer{Candidate: "2.0.0", Latest: "2.0.0"}},
		{"unlisted versions never count", semver, []string{"1.0.0", "1.1.0!"}, []updates.Floor{floor("1.0.0", "^1.0.0")}, false, "", updates.Compatible,
			updates.Offer{Candidate: "1.0.0", Prerelease: true, Latest: "1.0.0"}},
		{"adding takes the candidate", semver, []string{"1.0.0", "2.0.0-beta"}, nil, false, "", updates.CompatibleStable,
			updates.Offer{Candidate: "1.0.0", Update: "1.0.0", Latest: "1.0.0", LatestUpdate: "1.0.0"}},
		{"0.x minor is major", semver, []string{"0.2.0", "0.3.0"}, []updates.Floor{floor("0.2.0", ">=0.2.0")}, false, "", updates.CompatibleStable,
			updates.Offer{Candidate: "0.3.0", Update: "0.3.0", Latest: "0.3.0", LatestUpdate: "0.3.0", UpdateChange: major, LatestChange: major}},
		{"no common version", nuget, nil, []updates.Floor{floor("1.0.0", "1.0.0")}, true, "", updates.CompatibleStable,
			updates.Offer{NoCommonVersion: true}},
		// pip takes prereleases when no final release satisfies the spec.
		{"pip falls back to prereleases", pep440, []string{"1.0", "2.0b1", "2.0b2"}, []updates.Floor{floor("", ">=1.5")}, false, "", updates.CompatibleStable,
			updates.Offer{Candidate: "2.0b2", Prerelease: true, Update: "2.0b2", Latest: "1.0", UpdateChange: major}},
		{"pip keeps finals when one matches", pep440, []string{"1.0", "1.6", "2.0b1"}, []updates.Floor{floor("1.6", ">=1.5")}, false, "", updates.CompatibleStable,
			updates.Offer{Candidate: "1.6", Latest: "1.6"}},
		{"pip's fallback ignores unusable finals", pep440, []string{"1.6~x", "2.0b1"}, []updates.Floor{floor("", ">=1.5")}, false, "", updates.CompatibleStable,
			updates.Offer{Candidate: "2.0b1", Prerelease: true, Update: "2.0b1", Latest: "1.6", LatestCompat: ecosystem.Incompatible, LatestUpdate: "1.6", UpdateChange: major, LatestChange: minor}},
		{"no fallback without the capability", semver, []string{"1.0.0", "2.0.0-beta.1"}, []updates.Floor{floor("", ">=1.5.0")}, false, "", updates.CompatibleStable,
			updates.Offer{Latest: "1.0.0"}},
		{"a spec naming a prerelease moves to the newer stable", pep440, []string{"2.0b1", "2.0b2", "2.0", "2.1b1"}, []updates.Floor{floor("2.0b1", ">=2.0b1")}, false, "", updates.CompatibleStable,
			updates.Offer{Candidate: "2.0", Update: "2.0", Latest: "2.0", LatestUpdate: "2.0", UpdateChange: patch, LatestChange: patch}},
		{"compatible keeps pip's prerelease exclusion", pep440, []string{"1.0", "1.1", "1.2b1"}, []updates.Floor{floor("1.0", ">=1.0")}, false, "", updates.Compatible,
			updates.Offer{Candidate: "1.1", Prerelease: true, Update: "1.1", Latest: "1.1", LatestUpdate: "1.1", UpdateChange: minor, LatestChange: minor}},
		{"a pinned pip spec does not limit u", pep440, []string{"1.0", "1.1"}, []updates.Floor{pin("1.0", "==1.0")}, false, "", updates.CompatibleStable,
			updates.Offer{Candidate: "1.1", Update: "1.1", Latest: "1.1", LatestUpdate: "1.1", UpdateChange: minor, LatestChange: minor}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := updates.Input{V: tc.v, Versions: versions(tc.v, tc.versions...), Floors: tc.floors, PastSpec: tc.pastSpec, Recommended: tc.recommended}
			if got := updates.Choose(in, tc.policy); got != tc.want {
				t.Fatalf("Choose =\n  %+v\nwant\n  %+v", got, tc.want)
			}
		})
	}
}

// Under stable, u is a.
func TestChooseStableUpdateIsLatest(t *testing.T) {
	v := npm.Versioning{}
	in := updates.Input{V: v, Versions: versions(v, "1.0.0", "1.1.0~x", "2.0.0-beta.1", "2.0.0", "3.0.0"), Floors: []updates.Floor{floor("1.0.0", "^1.0.0")}, Recommended: "2.0.0"}
	o := updates.Choose(in, updates.Stable)
	if o.Update != o.LatestUpdate || o.Candidate != o.Latest || o.Update != "2.0.0" {
		t.Fatalf("offer = %+v", o)
	}
}

func TestParsePolicy(t *testing.T) {
	for _, value := range []string{"compatible-stable", "Compatible", " stable "} {
		if _, ok := updates.ParsePolicy(value); !ok {
			t.Fatalf("%q rejected", value)
		}
	}
	for alias, want := range map[string]updates.Policy{"prerelease": updates.Compatible, " PreRelease ": updates.Compatible, "latest": updates.Stable, "Latest": updates.Stable} {
		if got, ok := updates.ParsePolicy(alias); !ok || got != want {
			t.Errorf("%q = %q, %v, want %q", alias, got, ok, want)
		}
	}
	for _, value := range []string{"", "rc", "beta", "unstable", "compatable"} {
		if _, ok := updates.ParsePolicy(value); ok {
			t.Errorf("unknown policy %q accepted", value)
		}
	}
	if updates.PolicyOrDefault("") != updates.CompatibleStable || updates.PolicyOrDefault("STABLE") != updates.Stable {
		t.Fatal("PolicyOrDefault")
	}
	if updates.Stable.ChecksCompatibility() || !updates.CompatibleStable.ChecksCompatibility() ||
		!updates.Compatible.AlwaysPrerelease() || updates.CompatibleStable.AlwaysPrerelease() {
		t.Fatal("policy rules")
	}
}

// The pypi Versioning is the only one with pip's prerelease fallback.
func TestPrereleaseFallbackCapability(t *testing.T) {
	if _, ok := ecosystem.Versioning(pypi.Versioning{}).(updates.PrereleaseFallback); !ok {
		t.Fatal("pypi.Versioning lacks MatchesPrerelease")
	}
	for _, v := range []ecosystem.Versioning{npm.Versioning{}, npm.ExactVersioning{}, nugetversion.Versioning{}} {
		if _, ok := v.(updates.PrereleaseFallback); ok {
			t.Fatalf("%T has a prerelease fallback", v)
		}
	}
	if m, ok := (pypi.Versioning{}).MatchesPrerelease(">=1.5", "2.0b1"); !m || !ok {
		t.Fatal("MatchesPrerelease(>=1.5, 2.0b1)")
	}
	if m, ok := (pypi.Versioning{}).MatchesPrerelease("<2.0", "2.0b1"); m || !ok {
		t.Fatal("MatchesPrerelease(<2.0, 2.0b1) must follow PEP 440's exclusive ordering")
	}
}

// A Python package that has published only prereleases offers its newest
// one under every policy, to a reference without a version spec too: pip
// installs it rather than nothing. npm, without pip's fallback, offers no
// prerelease to such a reference.
func TestOnlyPrereleasesAreOfferedWithPipsFallback(t *testing.T) {
	for _, policy := range []updates.Policy{updates.CompatibleStable, updates.Stable, updates.Compatible} {
		for _, f := range []updates.Floor{{}, {Spec: ">=0.40b0"}, {Version: "0.40b0", Spec: "==0.40b0", Pinned: true}} {
			o := updates.Choose(updates.Input{V: pypi.Versioning{}, Versions: versions(pypi.Versioning{}, "0.40b0", "0.66b0", "0.67b1"), Floors: []updates.Floor{f}}, policy)
			if o.Latest != "0.67b1" || (!f.Pinned && o.Update != "0.67b1") {
				t.Errorf("%s, floor %+v: Latest %q Update %q, want 0.67b1", policy, f, o.Latest, o.Update)
			}
		}
	}
	// One final release ends the fallback for a spec it satisfies.
	o := updates.Choose(updates.Input{V: pypi.Versioning{}, Versions: versions(pypi.Versioning{}, "0.9", "1.0b1"), Floors: []updates.Floor{{}}}, updates.CompatibleStable)
	if o.Latest != "0.9" || o.Update != "0.9" {
		t.Errorf("with a final release: Latest %q Update %q, want 0.9", o.Latest, o.Update)
	}
	o = updates.Choose(updates.Input{V: npm.Versioning{}, Versions: versions(npm.Versioning{}, "1.0.0-beta.1"), Floors: []updates.Floor{{Spec: "*"}}}, updates.CompatibleStable)
	if o.Latest != "" || o.Update != "" {
		t.Errorf("npm: Latest %q Update %q, want none", o.Latest, o.Update)
	}
}

func hold(version, spec string) updates.Floor {
	return updates.Floor{Version: version, Spec: spec, Held: true}
}

// A hold limits u even where u leaves the spec, and Unheld is what u would
// take without it: npm "~5.4.2" stays on 5.4, "^5.4.2" crosses.
func TestChooseRespectsHolds(t *testing.T) {
	v := npm.Versioning{}
	list := versions(v, "5.4.2", "5.4.5", "5.5.0", "7.0.2")
	cases := []struct {
		name   string
		floors []updates.Floor
		policy updates.Policy
		update string
		unheld string
	}{
		{"held moves inside", []updates.Floor{hold("5.4.2", "~5.4.2")}, updates.CompatibleStable, "5.4.5", "7.0.2"},
		{"held at its newest offers past it", []updates.Floor{hold("5.4.5", "~5.4.2")}, updates.CompatibleStable, "", "7.0.2"},
		{"caret is no hold", []updates.Floor{floor("5.4.2", "^5.4.2")}, updates.CompatibleStable, "7.0.2", ""},
		{"compatible holds too", []updates.Floor{hold("5.4.2", "~5.4.2")}, updates.Compatible, "5.4.5", "7.0.2"},
		{"stable ignores holds", []updates.Floor{hold("5.4.2", "~5.4.2")}, updates.Stable, "7.0.2", ""},
		{"a pin is no hold", []updates.Floor{{Version: "5.4.2", Spec: "~5.4.2", Held: true, Pinned: true}}, updates.CompatibleStable, "7.0.2", ""},
		{"one held floor holds a merged row", []updates.Floor{hold("5.4.2", "~5.4.2"), floor("5.4.2", "^5.4.2")}, updates.CompatibleStable, "5.4.5", "7.0.2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := updates.Choose(updates.Input{V: v, Versions: list, Floors: tc.floors, PastSpec: true}, tc.policy)
			if o.Update != tc.update || o.Unheld != tc.unheld || o.Latest != "7.0.2" {
				t.Fatalf("Update %q Unheld %q Latest %q, want %q %q 7.0.2", o.Update, o.Unheld, o.Latest, tc.update, tc.unheld)
			}
			if tc.unheld != "" && o.UnheldChange != major {
				t.Fatalf("UnheldChange = %v", o.UnheldChange)
			}
		})
	}
}

// Without PastSpec (Go) a hold changes nothing: every spec limits u.
func TestChooseHoldWithoutPastSpec(t *testing.T) {
	v := npm.Versioning{}
	o := updates.Choose(updates.Input{V: v, Versions: versions(v, "5.4.2", "5.4.5", "7.0.2"), Floors: []updates.Floor{hold("5.4.2", "~5.4.2")}}, updates.CompatibleStable)
	if o.Update != "5.4.5" || o.Unheld != "" {
		t.Fatalf("offer = %+v", o)
	}
}

// A version another installed package caps (Input.Capped) is passed over
// as one the platforms cannot use: u takes the newest version below the
// cap and says why (LimitDependency), Latest still names the latest, and a
// reference already at the newest allowed version has no update. A
// reference already past the cap is not held by it. Under every policy,
// LatestCapped is the newest stable version below the cap.
func TestChooseStopsBelowACap(t *testing.T) {
	v := nugetversion.Versioning{}
	list := versions(v, "5.1.0", "5.3.0", "6.0.0", "6.2.0")
	below6 := func(version string) bool { c, _ := v.Compare(version, "6.0.0"); return c >= 0 }
	cases := []struct {
		name                   string
		at                     string
		policy                 updates.Policy
		update, capped, latest string
		limit                  updates.Limit
		latestCapped           string
	}{
		{"moves to the newest allowed", "5.1.0", updates.CompatibleStable, "5.3.0", "6.2.0", "6.2.0", updates.LimitDependency, "5.3.0"},
		{"nothing newer allowed", "5.3.0", updates.CompatibleStable, "", "6.2.0", "6.2.0", updates.LimitDependency, ""},
		{"compatible too", "5.1.0", updates.Compatible, "5.3.0", "6.2.0", "6.2.0", updates.LimitDependency, "5.3.0"},
		{"stable ignores the cap", "5.1.0", updates.Stable, "6.2.0", "", "6.2.0", "", "5.3.0"},
		{"past the cap already: no hold", "6.0.0", updates.CompatibleStable, "6.2.0", "", "6.2.0", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			asked := 0
			capped := func(version string) bool { asked++; return below6(version) }
			o := updates.Choose(updates.Input{V: v, Versions: list, Floors: []updates.Floor{floor(tc.at, tc.at)}, PastSpec: true, Capped: capped}, tc.policy)
			if o.LatestCapped != tc.latestCapped {
				t.Fatalf("LatestCapped %q, want %q", o.LatestCapped, tc.latestCapped)
			}
			if o.Update != tc.update || o.Capped != tc.capped || o.LatestUpdate != tc.latest || o.Limit != tc.limit {
				t.Fatalf("Update %q Capped %q LatestUpdate %q Limit %q, want %q %q %q %q", o.Update, o.Capped, o.LatestUpdate, o.Limit, tc.update, tc.capped, tc.latest, tc.limit)
			}
			if asked > len(list) {
				t.Fatalf("asked %d times", asked)
			}
		})
	}
	// Without a cap on the choice, Capped is asked once.
	asked := 0
	o := updates.Choose(updates.Input{V: v, Versions: list, Floors: []updates.Floor{floor("5.1.0", "5.1.0")}, PastSpec: true, Capped: func(string) bool { asked++; return false }}, updates.CompatibleStable)
	if o.Update != "6.2.0" || o.Limit != "" || asked != 1 {
		t.Fatalf("Update %q Limit %q asked %d", o.Update, o.Limit, asked)
	}
}

// With the registry's latest pointer, u follows npm-pick-manifest inside
// the range: the pointer when the range allows it and the project can use
// it, else the newest version the range allows, passing over deprecated
// ones while another fits.
func TestChooseFollowsTheLatestPointerInsideTheRange(t *testing.T) {
	v := npm.Versioning{}
	for _, tc := range []struct {
		name        string
		versions    []string
		deprecated  []string
		floors      []updates.Floor
		recommended string
		update      string
	}{
		{"a mistagged version past latest", []string{"6.0.1", "6.0.2", "6.65.7"}, []string{"6.65.7"}, []updates.Floor{floor("6.0.1", "^6.0.1")}, "6.0.2", "6.0.2"},
		{"a newer version past latest", []string{"1.0.0", "1.2.0", "1.3.0"}, nil, []updates.Floor{floor("1.0.0", "^1.0.0")}, "1.2.0", "1.2.0"},
		{"inside a hold", []string{"1.2.0", "1.2.1", "1.2.2", "2.0.0"}, nil, []updates.Floor{hold("1.2.0", "~1.2.0")}, "1.2.1", "1.2.1"},
		{"a hold without latest", []string{"1.2.0", "1.2.1", "1.2.2", "2.0.0"}, []string{"1.2.2"}, []updates.Floor{hold("1.2.0", "~1.2.0")}, "2.0.0", "1.2.1"},
		{"an exact pin", []string{"6.0.1", "6.0.2", "6.65.7"}, nil, []updates.Floor{pin("6.0.1", "6.0.1")}, "6.0.2", "6.0.2"},
		{"an exact pin already past latest", []string{"1.0.0", "2.0.0", "2.0.1"}, nil, []updates.Floor{pin("2.0.0", "2.0.0")}, "1.0.0", "2.0.1"},
		{"a range past latest", []string{"1.0.0", "2.0.0", "2.0.1"}, nil, []updates.Floor{floor("2.0.0", "^2.0.0")}, "1.0.0", "2.0.1"},
		{"already past latest", []string{"1.2.0", "1.3.0", "1.4.0"}, nil, []updates.Floor{floor("1.3.0", "^1.0.0")}, "1.2.0", ""},
		{"latest the project cannot use", []string{"1.0.0", "1.2.0~x", "1.3.0"}, nil, []updates.Floor{floor("1.0.0", "^1.0.0")}, "1.2.0", "1.3.0"},
		{"latest held back by a release age", []string{"1.0.0", "1.1.0", "1.2.0!"}, nil, []updates.Floor{floor("1.0.0", "^1.0.0")}, "1.2.0", "1.1.0"},
		{"latest past the range, unusable", []string{"6.0.1", "6.0.2", "6.65.7", "7.0.0~x"}, []string{"6.65.7"}, []updates.Floor{floor("6.0.1", "^6.0.1")}, "7.0.0", "6.0.2"},
		{"every version deprecated", []string{"1.0.0", "1.1.0"}, []string{"1.0.0", "1.1.0"}, []updates.Floor{floor("1.0.0", "^1.0.0")}, "1.1.0", "1.1.0"},
		{"only older versions are not deprecated", []string{"1.0.0", "2.0.0", "2.1.0"}, []string{"2.0.0", "2.1.0"}, []updates.Floor{floor("2.0.0", "^2.0.0")}, "1.0.0", "2.1.0"},
		{"the newest is deprecated", []string{"1.0.0", "1.1.0"}, []string{"1.1.0"}, []updates.Floor{floor("1.0.0", "^1.0.0")}, "1.0.0", ""},
		{"a new reference", []string{"6.0.1", "6.0.2", "6.65.7"}, nil, nil, "6.0.2", "6.0.2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			list := versions(v, tc.versions...)
			for i := range list {
				if slices.Contains(tc.deprecated, list[i].Version) {
					list[i].Deprecated = "deprecated"
				}
			}
			o := updates.Choose(updates.Input{V: v, Versions: list, Floors: tc.floors, PastSpec: true, Recommended: tc.recommended}, updates.CompatibleStable)
			if o.Update != tc.update {
				t.Fatalf("Update %q, want %q", o.Update, tc.update)
			}
		})
	}
}
