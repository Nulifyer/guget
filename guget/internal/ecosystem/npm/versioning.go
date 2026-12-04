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
