package pnpmlock

import (
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// spec kinds, as pnpm's version-selector-type names them.
const (
	kindVersion = "version"
	kindRange   = "range"
	kindTag     = "tag"
)

// selectorKind is what pnpm takes spec for, and the spec as pnpm
// normalizes it: a version, a range, a dist-tag, or "" for none of them
// (workspace:, catalog:, npm:, a URL).
func selectorKind(spec string) (kind, normalized string) {
	if v, err := npmsemver.Parse(spec); err == nil && validVersionText(spec) {
		return kindVersion, v.String()
	}
	if r, err := npmsemver.ParseRangeLoose(spec); err == nil {
		s := r.String()
		if s == "" {
			s = "*"
		}
		return kindRange, s
	}
	if uriSafe(spec) {
		return kindTag, spec
	}
	return "", ""
}

// validVersionText rejects what node-semver's valid would not take as a
// version even loosely: surrounding text other than spaces, "v", and "=".
func validVersionText(spec string) bool {
	s := strings.TrimSpace(spec)
	s = strings.TrimLeft(s, "=v ")
	return s != "" && s[0] >= '0' && s[0] <= '9'
}

// uriSafe reports whether encodeURIComponent leaves s as it is.
func uriSafe(s string) bool {
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.ContainsRune("-_.!~*'()", c):
		default:
			return false
		}
	}
	return s != ""
}

func parseVersion(s string) (npmsemver.Version, bool) {
	v, err := npmsemver.Parse(s)
	return v, err == nil
}

// satisfies is node-semver's satisfies(version, range, loose).
func satisfies(version, rng string) bool {
	v, ok := parseVersion(version)
	if !ok {
		return false
	}
	r, err := npmsemver.ParseRangeLoose(rng)
	if err != nil {
		return false
	}
	return r.Satisfies(v)
}

// maxSatisfying is node-semver's maxSatisfying(versions, range, loose).
func maxSatisfying(versions []string, rng string) string {
	r, err := npmsemver.ParseRangeLoose(rng)
	if err != nil {
		return ""
	}
	best := ""
	var bestV npmsemver.Version
	for _, s := range versions {
		v, ok := parseVersion(s)
		if !ok || !r.Satisfies(v) {
			continue
		}
		if best == "" || npmsemver.Compare(bestV, v) < 0 {
			best, bestV = s, v
		}
	}
	return best
}
