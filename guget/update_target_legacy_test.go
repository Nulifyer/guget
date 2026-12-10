package main

import (
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/set"
)

// The NuGet update-target computation as it was before NuGet moved onto
// updates.Choose. It stays as the reference the equivalence tests compare
// assessPackage and Choose against.

// legacyAssessPackage is the old assessPackage.
func legacyAssessPackage(info *feed.PackageInfo, refs []msbuild.PackageReference, frameworks set.Set[framework.TargetFramework], policy UpdateTarget) PackageAssessment {
	if info == nil {
		return legacyAssessFloors(nil, legacyFloors{}, frameworks, policy)
	}
	return legacyAssessFloors(info, legacyFloorsOf(info, refs), frameworks, policy)
}

// legacyFloors holds each reference's floor: the version in use, else its
// lower bound. It depends only on the references and info, so a caller that
// assesses several policies computes it once.
type legacyFloors struct {
	floors     []legacyFloor
	newest     nugetversion.SemVer
	haveNewest bool
}

type legacyFloor struct {
	version    nugetversion.SemVer
	known      bool // version is set
	installed  bool // version is the one in use, not only the lower bound
	preRelease bool // the requested lower bound is a prerelease
}

func legacyFloorsOf(info *feed.PackageInfo, refs []msbuild.PackageReference) legacyFloors {
	result := legacyFloors{floors: make([]legacyFloor, 0, len(refs))}
	for _, ref := range refs {
		r, parsed := ref.RequestedRange()
		f := legacyFloor{preRelease: parsed && r.LowerBoundIsPreRelease()}
		if installed := rowVersion(ref, info); installed.IsValid() {
			f.version, f.known, f.installed = installed, true, true
		} else if lower, ok := r.LowerBound(); parsed && ok && lower.IsValid() {
			f.version, f.known = lower, true
		}
		if f.known && (!result.haveNewest || f.version.IsNewerThan(result.newest)) {
			result.newest, result.haveNewest = f.version, true
		}
		result.floors = append(result.floors, f)
	}
	return result
}

func legacyAssessFloors(info *feed.PackageInfo, computed legacyFloors, frameworks set.Set[framework.TargetFramework], policy UpdateTarget) PackageAssessment {
	if _, ok := parseUpdateTarget(string(policy)); !ok {
		policy = UpdateTargetCompatibleStable
	}
	a := PackageAssessment{Policy: policy}
	if info == nil {
		return a
	}
	floors, newest, haveNewest := computed.floors, computed.newest, computed.haveNewest

	a.Prerelease = policy.AlwaysPrerelease()
	if !a.Prerelease {
		for _, f := range floors {
			if f.preRelease && (!haveNewest || (f.known && f.version.Equal(newest))) {
				a.Prerelease = true
				break
			}
		}
	}

	// A prerelease reference follows prereleases only until a qualifying
	// stable version newer than it is listed.
	untilStable := a.Prerelease && !policy.AlwaysPrerelease() && haveNewest
	var newerStable *feed.PackageVersion
	var newerStableCompatibility framework.FrameworkCompatibility
	for i := range info.Versions { // newest first
		if a.Candidate != nil && a.LatestStable != nil && (!untilStable || newerStable != nil || !a.Candidate.SemVer.IsNewerThan(newest)) {
			break
		}
		v := &info.Versions[i]
		if v.Unlisted || !v.SemVer.IsValid() {
			continue
		}
		if a.LatestVersion == nil {
			a.LatestVersion = v
		}
		if a.LatestStable == nil && !v.SemVer.IsPreRelease() {
			a.LatestStable = v
		}
		if v.SemVer.IsPreRelease() && !a.Prerelease {
			continue
		}
		needStable := untilStable && newerStable == nil && !v.SemVer.IsPreRelease() && v.SemVer.IsNewerThan(newest)
		if a.Candidate != nil && !needStable {
			continue
		}
		compatibility := v.CompatibilityFor(frameworks)
		if policy.ChecksCompatibility() && (compatibility == framework.FrameworkIncompatible || compatibility == framework.FrameworkUnknown) {
			continue
		}
		if needStable {
			newerStable, newerStableCompatibility = v, compatibility
		}
		if a.Candidate == nil {
			a.Candidate, a.CandidateCompatibility = v, compatibility
		}
	}
	if newerStable != nil {
		a.Candidate, a.CandidateCompatibility, a.Prerelease = newerStable, newerStableCompatibility, false
	}

	if a.Candidate != nil {
		raises := len(floors) == 0
		lowers := false
		for _, f := range floors {
			switch {
			case !f.known:
				raises = true // no lower bound: any version is an update
			case a.Candidate.SemVer.IsNewerThan(f.version):
				raises = true
			case !a.Candidate.SemVer.Equal(f.version):
				lowers = true
			}
		}
		if raises && !lowers {
			a.Target = a.Candidate
		}
	}

	seen := set.New[string]()
	for _, f := range floors {
		if !f.installed || seen.Contains(f.version.VersionKey()) {
			continue
		}
		seen.Add(f.version.VersionKey())
		a.Installed = append(a.Installed, f.version)
	}
	slices.SortFunc(a.Installed, nugetversion.SemVer.Compare)
	for _, installed := range a.Installed {
		for _, v := range info.Versions {
			if !v.SemVer.Equal(installed) {
				continue
			}
			for _, advisory := range v.Vulnerabilities {
				a.Advisories = append(a.Advisories, InstalledAdvisory{Version: v.SemVer, PackageVulnerability: advisory})
			}
			if v.Deprecation != nil {
				a.Deprecations = append(a.Deprecations, InstalledDeprecation{Version: v.SemVer, PackageDeprecation: v.Deprecation})
			}
			break
		}
	}
	return a
}

// legacyAssessHeld is legacyAssessPackage with holds applied: under a
// policy other than stable, the candidate and target come only from the
// versions every held reference ("1.*", "(1.0.0,2.0.0)") allows, as u
// chooses them now, and so does Prerelease. Every other field is the old
// computation's.
func legacyAssessHeld(info *feed.PackageInfo, refs []msbuild.PackageReference, frameworks set.Set[framework.TargetFramework], policy UpdateTarget) PackageAssessment {
	a := legacyAssessPackage(info, refs, frameworks, policy)
	if info == nil || a.Policy == UpdateTargetStable {
		return a
	}
	var held []string
	for _, ref := range refs {
		if !ref.Locked && nugetversion.Held(ref.Requested) {
			held = append(held, ref.Requested)
		}
	}
	if len(held) == 0 {
		return a
	}
	inside := *info
	inside.Versions = nil
	v := nugetversion.Versioning{}
	for _, pv := range info.Versions {
		if !slices.ContainsFunc(held, func(spec string) bool {
			m, ok := v.Matches(spec, pv.SemVer.String())
			return ok && !m
		}) {
			inside.Versions = append(inside.Versions, pv)
		}
	}
	h := legacyAssessFloors(&inside, legacyFloorsOf(info, refs), frameworks, policy)
	// Point at info's own entries, as assessPackage does.
	entry := func(p *feed.PackageVersion) *feed.PackageVersion {
		if p == nil {
			return nil
		}
		for i := range info.Versions {
			if info.Versions[i].SemVer.Equal(p.SemVer) {
				return &info.Versions[i]
			}
		}
		return nil
	}
	// A prerelease reference follows prereleases until a stable version
	// newer than it is listed inside the hold, so Prerelease comes from the
	// held versions too.
	a.Candidate, a.CandidateCompatibility, a.Target = entry(h.Candidate), h.CandidateCompatibility, entry(h.Target)
	a.Prerelease = h.Prerelease
	return a
}
