package version

import "github.com/nulifyer/guget/internal/ecosystem"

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

// Rewrite keeps the two styles guget writes: a bare version stays bare and
// an exact pin "[1.2.3]" stays a pin. Other ranges and floats have no
// single version to move.
func (Versioning) Rewrite(spec, version string) (string, bool) {
	if !ParseSemVer(version).IsValid() {
		return "", false
	}
	r, ok := ParseVersionRange(spec)
	if !ok || r.IsFloating() {
		return "", false
	}
	if ParseSemVer(spec).IsValid() {
		return version, true
	}
	if r.HasMin && r.HasMax && r.IncludeMin && r.IncludeMax && r.Min.Equal(r.Max) {
		return "[" + version + "]", true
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
