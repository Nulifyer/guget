package framework

import (
	"errors"
	"strings"
)

// ErrNearestUnsure is Nearest's answer when the frameworks left are ones
// whose order guget does not decide as NuGet does: portable profiles,
// profiles, or a tie NuGet breaks by its precedence table.
var ErrNearestUnsure = errors.New("framework choice not covered")

// Nearest is the index of the framework in candidates NuGet's
// FrameworkReducer.GetNearest picks for target, or -1 when none is
// compatible. It covers the choices of common packages: an exact match,
// the highest compatible version of the target's own framework, .NET
// Standard, .NET Framework and "any" groups; others are ErrNearestUnsure.
func Nearest(target TargetFramework, candidates []TargetFramework) (int, error) {
	pick, err := nearest(target, candidates)
	if err != nil || pick < 0 {
		return pick, err
	}
	return pick, nil
}

// NearestWithFallback is Nearest as restore picks a package's dependency
// group: when no group is compatible with the target, the SDK's implicit
// AssetTargetFallback frameworks are tried in order.
func NearestWithFallback(target TargetFramework, candidates []TargetFramework) (int, error) {
	pick, err := nearest(target, candidates)
	if err != nil || pick >= 0 || !target.usesImplicitAssetTargetFallback() {
		return pick, err
	}
	for _, fallback := range implicitAssetTargetFallback {
		pick, err = nearest(fallback, candidates)
		if err != nil || pick >= 0 {
			return pick, err
		}
	}
	return -1, nil
}

func nearest(target TargetFramework, candidates []TargetFramework) (int, error) {
	possible := make([]int, 0, len(candidates))
	supported := false
	for _, c := range candidates {
		if !c.IsUnsupported() {
			supported = true
		}
	}
	for i, c := range candidates {
		if supported && c.IsUnsupported() {
			continue
		}
		possible = append(possible, i)
	}
	for _, i := range possible {
		if SameFramework(target, candidates[i]) {
			return i, nil
		}
	}
	var compatible []int
	for _, i := range possible {
		if target.IsCompatibleWith(candidates[i]) {
			compatible = append(compatible, i)
		}
	}
	reduced := reduceUpwards(candidates, compatible)
	if len(reduced) == 0 {
		return -1, nil
	}
	sameName := func(f TargetFramework) bool { return strings.EqualFold(f.Framework, target.Framework) }
	net6Era := target.isNet5Era() && target.Version[0] >= 6
	mobile := func(f TargetFramework) bool {
		return strings.EqualFold(f.Framework, fwMonoAndroid) || strings.EqualFold(f.Framework, fwTizen)
	}
	if net6Era && target.hasPlatform() && anyOf(candidates, reduced, mobile) {
		return -1, ErrNearestUnsure
	}
	if len(reduced) > 1 && anyOf(candidates, reduced, sameName) {
		reduced = filter(candidates, reduced, sameName)
	}
	if len(reduced) > 1 && anyOf(candidates, reduced, TargetFramework.isPCL) {
		return -1, ErrNearestUnsure
	}
	if len(reduced) > 1 && !target.isPackageBased() &&
		anyOf(candidates, reduced, TargetFramework.isPackageBased) &&
		anyOf(candidates, reduced, func(f TargetFramework) bool { return !f.isPackageBased() }) {
		reduced = filter(candidates, reduced, func(f TargetFramework) bool { return !f.isPackageBased() })
	}
	if len(reduced) > 1 && (target.hasProfile() || anyOf(candidates, reduced, TargetFramework.hasProfile)) {
		return -1, ErrNearestUnsure
	}
	if len(reduced) > 1 && target.hasPlatform() {
		if net6Era && !anyOf(candidates, reduced, func(f TargetFramework) bool { return sameName(f) && f.Version[0] >= 6 }) {
			return -1, ErrNearestUnsure
		}
		reduced = filter(candidates, reduced, sameName)
		highest := fwVersion{}
		for _, i := range reduced {
			if candidates[i].Version.compare(highest) > 0 {
				highest = candidates[i].Version
			}
		}
		reduced = filter(candidates, reduced, func(f TargetFramework) bool { return f.Version == highest })
	}
	if len(reduced) == 1 {
		return reduced[0], nil
	}
	return -1, ErrNearestUnsure
}

// isPackageBased is NuGetFramework.IsPackageBased.
func (tf TargetFramework) isPackageBased() bool {
	for _, name := range []string{fwDnxCore, fwNetPlatform, fwNetStandard, fwNetStandardApp, fwNetCoreApp, fwUAP, fwTizen} {
		if strings.EqualFold(tf.Framework, name) {
			return true
		}
	}
	return strings.EqualFold(tf.Framework, ".NETCore") && tf.Version[0] >= 5
}

// reduceUpwards is FrameworkReducer.ReduceUpwards over candidates[at]: it
// drops "any" when something else is left, then each framework another one
// left can use without the reverse, keeping the most specific ones.
func reduceUpwards(candidates []TargetFramework, at []int) []int {
	var specific []int
	for _, i := range at {
		if !candidates[i].isAny() {
			specific = append(specific, i)
		}
	}
	if len(specific) > 0 {
		at = specific
	}
	var distinct []int
	for _, i := range at {
		dupe := false
		for _, j := range distinct {
			if SameFramework(candidates[i], candidates[j]) {
				dupe = true
				break
			}
		}
		if !dupe {
			distinct = append(distinct, i)
		}
	}
	var out []int
	for _, i := range distinct {
		x := candidates[i]
		drop := false
		for _, j := range distinct {
			if i == j {
				continue
			}
			y := candidates[j]
			if !y.IsCompatibleWith(x) {
				continue
			}
			reverse := x.IsCompatibleWith(y)
			drop = !reverse
			if reverse && strings.EqualFold(x.Framework, y.Framework) {
				drop = x.Version.isZero() && !y.Version.isZero()
			}
			if drop {
				break
			}
		}
		if !drop {
			out = append(out, i)
		}
	}
	return out
}

func anyOf(candidates []TargetFramework, at []int, f func(TargetFramework) bool) bool {
	for _, i := range at {
		if f(candidates[i]) {
			return true
		}
	}
	return false
}

func filter(candidates []TargetFramework, at []int, f func(TargetFramework) bool) []int {
	var out []int
	for _, i := range at {
		if f(candidates[i]) {
			out = append(out, i)
		}
	}
	return out
}

// Restored is the framework restore sees for a project's TargetFramework:
// a Windows platform without a version is windows7.0.
func (tf TargetFramework) Restored() TargetFramework { return tf.restoreFramework() }

// IsNetCoreApp reports whether tf is .NETCoreApp at major version at
// least major.
func (tf TargetFramework) IsNetCoreApp(major int) bool {
	return strings.EqualFold(tf.Framework, fwNetCoreApp) && tf.Version[0] >= major
}
