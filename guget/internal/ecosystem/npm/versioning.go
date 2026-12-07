package npm

import (
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// Versioning is node-semver's version rules. Specs guget can rewrite are a
// single version with an optional operator, "1.2.3", "^1.2.3", "~1.2.3",
// ">=1.2.3", and the partial forms of a hold, "1.2.x", "1.x", "18", "~1.2".
type Versioning struct{}

func (a *Adapter) Versioning() ecosystem.Versioning { return Versioning{} }

func (Versioning) Compare(a, b string) (int, bool) {
	va, err1 := npmsemver.Parse(a)
	vb, err2 := npmsemver.Parse(b)
	if err1 != nil || err2 != nil {
		return 0, false
	}
	return npmsemver.Compare(va, vb), true
}

// Floor is the version spec is written at: the version after the
// operator of a single-version spec ("5.4.2" for "~5.4.2"), else, for a
// hold ("18.x", ">=3.0.0 <3.3.0"), the lowest version it allows, as
// node-semver's minVersion gives it. It is empty for any other spec, and
// for a hold that allows 0.0.0 ("<4"), which has no floor of its own.
func (Versioning) Floor(spec string) string {
	if prefix, ok := npmsemver.RangeStyle(spec); ok {
		return strings.TrimPrefix(spec, prefix)
	}
	if holdOf(spec) == noHold {
		return ""
	}
	r, err := npmsemver.ParseRangeLoose(spec)
	if err != nil {
		return ""
	}
	if v, ok := r.MinVersion(); ok && v.String() != "0.0.0" && !v.IsPrerelease() {
		return v.String()
	}
	return ""
}

// Rewrite keeps the spec's operator, or a partial spec's form: "^1.2.3" to
// 2.0.0 is "^2.0.0", "5.4.x" to 7.0.2 is "7.0.x", "18" is "19". A range
// with an explicit upper bound (">=3.0.0 <3.3.0") has no form to keep.
func (Versioning) Rewrite(spec, version string) (string, bool) {
	if prefix, ok := npmsemver.RangeStyle(spec); ok {
		return prefix + version, true
	}
	return rewriteHold(spec, version)
}

// ExactVersioning is node-semver's ordering for specs that are always one
// exact version, as LibMan writes them: the spec is its own floor and a
// rewrite is the new version.
type ExactVersioning struct{}

func (ExactVersioning) Compare(a, b string) (int, bool) { return Versioning{}.Compare(a, b) }

func (ExactVersioning) Floor(spec string) string {
	if _, err := npmsemver.Parse(spec); err != nil {
		return ""
	}
	return spec
}

func (ExactVersioning) Rewrite(_, version string) (string, bool) { return version, true }

// Matches reads spec loosely and tests version with includePrerelease off,
// as npm does when it installs a dependency: "^1.2.0" does not match
// 1.3.0-beta.1, but "^1.3.0-beta.0" does. ok is false for a spec that is not
// a semver range (a dist-tag, workspace:, catalog:, an npm: alias, file:, a
// git URL) or a version that is not semver.
func (Versioning) Matches(spec, version string) (bool, bool) {
	r, err := npmsemver.ParseRangeLoose(spec)
	if err != nil {
		return false, false
	}
	v, err := npmsemver.Parse(version)
	if err != nil {
		return false, false
	}
	return r.Satisfies(v), true
}

func (Versioning) Prerelease(version string) bool {
	v, err := npmsemver.Parse(version)
	return err == nil && v.IsPrerelease()
}

func (Versioning) Release(version string) (int, int, int, bool) {
	return release(version)
}

// release is version's major, minor, and patch under node-semver.
func release(version string) (int, int, int, bool) {
	v, err := npmsemver.Parse(version)
	if err != nil {
		return 0, 0, 0, false
	}
	return int(v.Major), int(v.Minor), int(v.Patch), true
}

// Matches is true only for the spec's own version: a LibMan spec names
// exactly one version, and libman restore installs that one. ok is false
// when either is not a semver version.
func (ExactVersioning) Matches(spec, version string) (bool, bool) {
	s, err1 := npmsemver.Parse(spec)
	v, err2 := npmsemver.Parse(version)
	if err1 != nil || err2 != nil {
		return false, false
	}
	return npmsemver.Compare(s, v) == 0, true
}

func (ExactVersioning) Prerelease(version string) bool { return Versioning{}.Prerelease(version) }

func (ExactVersioning) Release(version string) (int, int, int, bool) { return release(version) }
