package npm

import (
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// Versioning is node-semver's version rules. Specs guget can rewrite are a
// single version with an optional operator: "1.2.3", "^1.2.3", "~1.2.3",
// ">=1.2.3".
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

func (Versioning) Floor(spec string) string {
	prefix, ok := npmsemver.RangeStyle(spec)
	if !ok {
		return ""
	}
	return strings.TrimPrefix(spec, prefix)
}

func (Versioning) Rewrite(spec, version string) (string, bool) {
	prefix, ok := npmsemver.RangeStyle(spec)
	if !ok {
		return "", false
	}
	return prefix + version, true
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
