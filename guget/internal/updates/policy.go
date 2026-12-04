// Package updates chooses the version an update aims for, for every
// ecosystem: the update-target policy, the prerelease rule they share, and
// the patch, minor, or major label of each offered update. It works only on
// the data an adapter reports (ecosystem.PublishedVersion and the
// ecosystem's Versioning) and does no I/O.
package updates

import "strings"

// Policy is the update-target policy: which listed versions an update may
// aim for. It is the single owner of that rule for the TUI and the CLI.
//
//   - compatible-stable (default): the newest listed stable version the
//     project's platforms can use (for NuGet, every affected target
//     framework, directly or through AssetTargetFallback) and, where the
//     ecosystem's specs are ranges, that the spec allows.
//   - compatible: the same, with prereleases always counting.
//   - stable: the newest listed stable version regardless of platforms and
//     spec. For a stable NuGet reference this is what `dotnet package
//     update` writes and what `dotnet list package --outdated` reports as
//     Latest.
//
// A reference on a prerelease follows newer prereleases until a stable
// version newer than it is listed, then the newest stable, under
// compatible-stable and stable. `dotnet package update` looks at
// prereleases whenever the reference's VersionRange.MinVersion is a
// prerelease (NuGet.CommandLine.XPlat PackageUpdateCommandRunner.cs:553 and
// :725), and would offer 12.0.0-preview.1 over a newer 11.0.0; guget offers
// 11.0.0, and leaves following every prerelease to compatible. Candidates
// are listed versions only (PackageUpdateIO.cs:511-517, includeUnlisted:
// false), and an update never goes below the requested lower bound
// (PackageUpdateCommandRunner.cs:583).
type Policy string

const (
	CompatibleStable Policy = "compatible-stable"
	Compatible       Policy = "compatible"
	Stable           Policy = "stable"
)

// ParsePolicy accepts a policy name in any case.
func ParsePolicy(value string) (Policy, bool) {
	switch p := Policy(strings.ToLower(strings.TrimSpace(value))); p {
	case CompatibleStable, Compatible, Stable:
		return p, true
	}
	return "", false
}

// PolicyOrDefault parses a configured policy, falling back to the default
// for an empty or unknown value (settings report the warning).
func PolicyOrDefault(value string) Policy {
	if p, ok := ParsePolicy(value); ok {
		return p
	}
	return CompatibleStable
}

// ChecksCompatibility reports whether the policy passes over versions the
// project's platforms cannot use, and versions outside the spec.
func (p Policy) ChecksCompatibility() bool { return p != Stable }

// AlwaysPrerelease reports whether prereleases always count as candidates.
func (p Policy) AlwaysPrerelease() bool { return p == Compatible }
