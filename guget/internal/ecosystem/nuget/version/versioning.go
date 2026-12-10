package version

import (
	"strconv"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// Versioning is NuGet's version rules for the shared update code: NuGet
// version ordering, and a spec's floor and match under NuGet's
// VersionRange.
type Versioning struct{}

var _ ecosystem.Versioning = Versioning{}

func (Versioning) Compare(a, b string) (int, bool) {
	va, vb := ParseSemVer(a), ParseSemVer(b)
	if !va.IsValid() || !vb.IsValid() {
		return 0, false
	}
	return va.Compare(vb), true
}

// Floor is the range's lower bound (NuGet's MinVersion), inclusive or not:
// "1.2.3" and "[1.2.3, 2.0)" give 1.2.3, "1.*" gives 1.0. It is empty for
// a range with no lower bound, such as "(,2.0)", or an expression NuGet
// rejects.
func (Versioning) Floor(spec string) string {
	r, ok := ParseVersionRange(spec)
	if !ok || !r.HasMin || !r.Min.IsValid() {
		return ""
	}
	if s := r.Min.String(); ParseSemVer(s).Equal(r.Min) {
		return s
	}
	return r.Min.Normalized()
}

// Rewrite keeps the styles guget writes: a bare version stays bare, an
// exact pin "[1.2.3]" stays a pin, a held float keeps how many numbers
// it names ("1.2.*" to 2.1.0 is "2.1.*"), and a bounded range moves its
// lower bound to a version inside it. Other ranges and floats, and a
// bounded range to a version past it, have no form to keep.
func (Versioning) Rewrite(spec, version string) (string, bool) {
	v := ParseSemVer(version)
	if !v.IsValid() {
		return "", false
	}
	r, ok := ParseVersionRange(spec)
	if ok && heldFloat(r) {
		// The float keeps its form: "1.2.*" and "1.2.*-*" move to
		// "2.1.*" and "2.1.*-*".
		release, label, _ := strings.Cut(strings.TrimSpace(spec), "-")
		n := strings.Count(strings.TrimSuffix(release, "*"), ".")
		nums := []int{v.Major, v.Minor, v.Patch, v.Revision}
		parts := make([]string, n)
		for i := range parts {
			parts[i] = strconv.Itoa(nums[i])
		}
		rewritten := strings.Join(parts, ".") + ".*"
		if label != "" {
			rewritten += "-" + label
		}
		return rewritten, true
	}
	if !ok || r.IsFloating() {
		return "", false
	}
	if ParseSemVer(spec).IsValid() {
		return version, true
	}
	if r.HasMin && r.HasMax && r.IncludeMin && r.IncludeMax && r.Min.Equal(r.Max) {
		return "[" + version + "]", true
	}
	if r.HasMax && r.Satisfies(v) {
		// Restore takes a range's lowest version, so a move inside a
		// bounded range raises its lower bound and keeps its upper one:
		// "[1.0,2.0)" to 1.5.0 is "[1.5.0,2.0)".
		text := strings.TrimSpace(spec)
		if comma := strings.Index(text, ","); comma > 0 {
			return "[" + version + text[comma:], true
		}
	}
	return "", false
}

// Matches is VersionRange.Satisfies. ok is false when spec is not a NuGet
// version range or version not a NuGet version.
func (Versioning) Matches(spec, version string) (bool, bool) {
	r, ok := ParseVersionRange(spec)
	v := ParseSemVer(version)
	if !ok || !v.IsValid() {
		return false, false
	}
	if r.IsFloating() {
		return r.Float.Satisfies(v) && r.Satisfies(v), true
	}
	return r.Satisfies(v), true
}

func (Versioning) Prerelease(version string) bool { return ParseSemVer(version).IsPreRelease() }

func (Versioning) Release(version string) (int, int, int, bool) {
	v := ParseSemVer(version)
	if !v.IsValid() {
		return 0, 0, 0, false
	}
	return v.Major, v.Minor, v.Patch, true
}

// Held reports whether spec is a version someone narrowed on purpose
// (ecosystem.Dependency.Held): a float of the release, "1.2.*", "1.*", or
// "1.2.3.*", with or without prereleases ("1.2.*-*", "1.2.*-beta*"), or a
// range with an upper bound, "[1.0,2.0)" or "(,2.0)". A bare version (a
// minimum), "*", "*-*", a float of the prerelease label only, "1.2.3-*",
// an open range "[1.0,)", and an exact pin "[1.2.3]" are not.
func Held(spec string) bool {
	r, ok := ParseVersionRange(spec)
	if !ok {
		return false
	}
	if r.HasFloat {
		return heldFloat(r)
	}
	exact := r.HasMin && r.HasMax && r.IncludeMin && r.IncludeMax && r.Min.Equal(r.Max)
	return r.HasMax && !exact
}

// heldFloat reports whether r is a plain float of the release: "1.2.*",
// with no brackets, or the same with a floating prerelease label,
// "1.2.*-*" or "1.2.*-beta*".
func heldFloat(r VersionRange) bool {
	if !r.HasFloat || r.HasMax {
		return false
	}
	text := strings.TrimSpace(r.Original)
	release, label, prerelease := strings.Cut(text, "-")
	if strings.ContainsAny(text, "[](),") || !strings.HasSuffix(release, ".*") ||
		(prerelease && !strings.HasSuffix(label, "*")) {
		return false
	}
	switch r.Float.Behavior {
	case FloatMinor, FloatPatch, FloatRevision:
		return !prerelease
	case FloatPrereleaseMinor, FloatPrereleasePatch, FloatPrereleaseRevision:
		return prerelease
	}
	return false
}
