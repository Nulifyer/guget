package main

import (
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/set"
	"github.com/nulifyer/guget/internal/updates"
)

// UpdateTarget is the update-target policy, owned by internal/updates (see
// updates.Policy for the rule). The alias keeps package main's names while
// NuGet's assessment moves onto updates.Choose.
type UpdateTarget = updates.Policy

const (
	UpdateTargetCompatibleStable = updates.CompatibleStable
	UpdateTargetCompatible       = updates.Compatible
	UpdateTargetStable           = updates.Stable
)

// parseUpdateTarget accepts a policy name in any case.
func parseUpdateTarget(value string) (UpdateTarget, bool) { return updates.ParsePolicy(value) }

// updateTargetOrDefault parses a configured policy, falling back to the
// default for an empty or unknown value (settings report the warning).
func updateTargetOrDefault(value string) UpdateTarget { return updates.PolicyOrDefault(value) }

// InstalledAdvisory is a vulnerability reported for an installed version.
type InstalledAdvisory struct {
	Version nugetversion.SemVer
	feed.PackageVulnerability
}

// InstalledDeprecation is the deprecation of an installed version.
type InstalledDeprecation struct {
	Version nugetversion.SemVer
	*feed.PackageDeprecation
}

// PackageAssessment is guget's judgement of one package in one scope: a
// project, or every project sharing a decision such as All Projects.
type PackageAssessment struct {
	Policy UpdateTarget
	// Prerelease reports whether prereleases were candidates: always under
	// compatible, otherwise while the reference is on a prerelease and no
	// stable version newer than it qualifies.
	Prerelease bool
	// Candidate is the newest listed version the policy allows, whether or
	// not it is newer than what is installed; nil when none qualifies.
	Candidate *feed.PackageVersion
	// CandidateCompatibility is Candidate's framework compatibility with the
	// scope's targets. Under stable it can be FrameworkIncompatible.
	CandidateCompatibility framework.FrameworkCompatibility
	// Target is Candidate when it is an update: no reference would move
	// below its current version and at least one would move up. Nil when the
	// scope is up to date under the policy.
	Target *feed.PackageVersion
	// Latest is the stable policy's choice, what the a key writes, whether
	// or not it is newer; LatestTarget is Latest when it is an update.
	Latest, LatestTarget *feed.PackageVersion
	// LatestStable is the newest listed stable version, ignoring frameworks.
	LatestStable *feed.PackageVersion
	// LatestVersion is the newest listed version, prerelease or not.
	LatestVersion *feed.PackageVersion
	// Limit says why Target is older than LatestStable's update, or why
	// there is none (updates.Offer.Limit).
	Limit updates.Limit
	// Unheld is the update past a deliberately narrowed range
	// (updates.Offer.Unheld), when the hold keeps Target below it: what
	// --include-pinned moves to. Nil otherwise.
	Unheld *feed.PackageVersion
	// Installed are the distinct versions the scope uses, oldest first.
	// Unknown versions (an unresolved float) are left out.
	Installed []nugetversion.SemVer
	// Advisories and Deprecations apply to the installed versions, matched by
	// NuGet version equality.
	Advisories   []InstalledAdvisory
	Deprecations []InstalledDeprecation
}

func (a PackageAssessment) Vulnerable() bool { return len(a.Advisories) > 0 }

func (a PackageAssessment) Deprecated() bool { return len(a.Deprecations) > 0 }

// assessPackage computes the assessment for package info as referenced by
// refs, used by projects targeting frameworks, under policy. Each ref's
// Version is the version in use: the restored version where the caller knows
// it, otherwise guget's known version; an invalid Version is resolved from
// info's versions the way restore would (rowVersion). Requested holds the
// version expression for the prerelease rule and lower bound.
//
// The choice is updates.Choose over NuGet's data (nugetUpdateInput): for
// several references (All Projects, or a shared central version), the
// target never moves any reference below its current version, and the
// prerelease rule follows the references at the newest installed version.
// It does no I/O.
func assessPackage(info *feed.PackageInfo, refs []msbuild.PackageReference, frameworks set.Set[framework.TargetFramework], policy UpdateTarget) PackageAssessment {
	return assessPackageCapped(info, refs, frameworks, policy, moveLimits{})
}

// moveLimits are the versions other packages keep an update from:
// updates.Input.Capped and Companion. Nil functions limit nothing.
type moveLimits struct{ capped, companion func(version string) bool }

// assessPackageCapped is assessPackage for an update that another
// installed package may cap: capped reports the versions it caps
// (updates.Input.Capped, capReader), and those that need another package
// above the version the update target keeps it at (updates.Input.Companion),
// and Target stops below both, with Limit "dependency".
func assessPackageCapped(info *feed.PackageInfo, refs []msbuild.PackageReference, frameworks set.Set[framework.TargetFramework], policy UpdateTarget, limits moveLimits) PackageAssessment {
	policy = updateTargetOrDefault(string(policy))
	a := PackageAssessment{Policy: policy}
	if info == nil {
		return a
	}
	in, installed := nugetUpdateInput(info, refs, frameworks)
	in.Capped, in.Companion = limits.capped, limits.companion
	o := updates.Choose(in, policy)
	// With no versions nothing is chosen, and Prerelease stays false.
	a.Prerelease = o.Prerelease
	a.Candidate = listedVersion(info, o.Candidate)
	if a.Candidate != nil {
		a.CandidateCompatibility = compatibilityOf(info, a.Candidate, frameworks)
		if o.Update != "" {
			a.Target = a.Candidate
		}
	}
	a.Limit = o.Limit
	a.Unheld = listedVersion(info, o.Unheld)
	a.Latest = listedVersion(info, o.Latest)
	if a.Latest != nil && o.LatestUpdate != "" {
		a.LatestTarget = a.Latest
	}
	for i := range info.Versions { // newest first
		if a.LatestVersion != nil && a.LatestStable != nil {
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
	}

	seen := set.New[string]()
	for _, v := range installed {
		if seen.Contains(v.VersionKey()) {
			continue
		}
		seen.Add(v.VersionKey())
		a.Installed = append(a.Installed, v)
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

// listedVersion is the listed version of info that Choose named: the
// entry itself, so callers can compare pointers. Nil for an empty name.
func listedVersion(info *feed.PackageInfo, version string) *feed.PackageVersion {
	if version == "" {
		return nil
	}
	for i := range info.Versions {
		v := &info.Versions[i]
		if !v.Unlisted && v.SemVer.String() == version {
			return v
		}
	}
	return nil
}

// nugetUpdateInput is what assessPackage's inputs become for updates.Choose:
// every version with its framework compatibility, and one floor per
// reference at the version restore uses (rowVersion), spec as requested.
// NuGet specs name one version and dotnet package update crosses majors,
// so the spec never limits an update. It also returns the versions in use,
// which the assessment reports as Installed.
func nugetUpdateInput(info *feed.PackageInfo, refs []msbuild.PackageReference, frameworks set.Set[framework.TargetFramework]) (updates.Input, []nugetversion.SemVer) {
	in := updates.Input{
		V:        nugetversion.Versioning{},
		PastSpec: true,
		Versions: make([]ecosystem.PublishedVersion, 0, len(info.Versions)),
		Floors:   make([]updates.Floor, 0, len(refs)),
	}
	for _, v := range info.Versions {
		in.Versions = append(in.Versions, ecosystem.PublishedVersion{
			Version:    v.SemVer.String(),
			Prerelease: v.SemVer.IsPreRelease(),
			Unlisted:   v.Unlisted,
		})
	}
	// Framework reduction is the costly part; Choose asks only for the
	// versions it looks at.
	in.CompatOf = func(i int) ecosystem.Compatibility {
		return nugetCompatibility(info.CompatibilityAt(i, frameworks))
	}
	in.DroppedFor = func(i int) []string {
		return info.DroppedTargets(i, frameworks)
	}
	var installed []nugetversion.SemVer
	for _, ref := range refs {
		f := updates.Floor{Spec: ref.Requested, Pinned: ref.Locked, Held: !ref.Locked && nugetversion.Held(ref.Requested)}
		if f.Spec == "" {
			f.Spec = ref.Version.Raw
		}
		if v := rowVersion(ref, info); v.IsValid() {
			f.Version = v.String()
			installed = append(installed, v)
		}
		in.Floors = append(in.Floors, f)
	}
	return in, installed
}

// nugetCompatibility maps NuGet's framework compatibility to the shared
// scale.
func nugetCompatibility(c framework.FrameworkCompatibility) ecosystem.Compatibility {
	switch c {
	case framework.FrameworkCompatible:
		return ecosystem.Compatible
	case framework.FrameworkFallback:
		return ecosystem.Fallback
	case framework.FrameworkDropped:
		return ecosystem.Dropped
	case framework.FrameworkUnknown:
		return ecosystem.Unchecked
	}
	return ecosystem.Incompatible
}

// compatibilityLabel is the CLI and JSON name of a compatibility level.
func compatibilityLabel(c framework.FrameworkCompatibility) string {
	switch c {
	case framework.FrameworkCompatible:
		return "compatible"
	case framework.FrameworkFallback:
		return "fallback"
	case framework.FrameworkDropped:
		return "dropped"
	case framework.FrameworkUnknown:
		return "unknown"
	}
	return "incompatible"
}

// rowVersion is the version ref resolves to: its own when it names one,
// otherwise the newest of pkg's versions its range allows.
func rowVersion(ref msbuild.PackageReference, pkg *feed.PackageInfo) nugetversion.SemVer {
	if ref.Version.IsValid() || pkg == nil {
		return ref.Version
	}
	expression := ref.Requested
	if expression == "" {
		expression = ref.Version.Raw
	}
	if resolved, ok := feed.ResolveRequestedVersion(expression, pkg.Versions); ok {
		return resolved
	}
	return ref.Version
}

// compatibilityOf is the compatibility of v, an entry of info.Versions.
func compatibilityOf(info *feed.PackageInfo, v *feed.PackageVersion, frameworks set.Set[framework.TargetFramework]) framework.FrameworkCompatibility {
	for i := range info.Versions {
		if &info.Versions[i] == v {
			return info.CompatibilityAt(i, frameworks)
		}
	}
	return v.CompatibilityFor(frameworks)
}
