package remediation

import (
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// Fixes reports whether moving from current to target leaves the advisory
// behind. versions are the package's published versions; when they list
// advisories per version (NuGet), those decide. Otherwise the advisory's
// vulnerable range does, and when it has none that can be read, its fixed
// version. What cannot be told is not a fix.
func Fixes(v ecosystem.Versioning, current, target string, adv ecosystem.Advisory, versions []ecosystem.PublishedVersion) bool {
	if c, ok := v.Compare(target, current); target == "" || !ok || c <= 0 {
		return false
	}
	if at, ok := published(v, versions, current); ok && slices.ContainsFunc(at.Advisories, adv.Same) {
		to, ok := published(v, versions, target)
		return ok && !slices.ContainsFunc(to.Advisories, adv.Same)
	}
	if in, ok := inRange(v, adv.Range, target); ok {
		return !in
	}
	if adv.Fixed == "" {
		return false
	}
	c, ok := v.Compare(target, adv.Fixed)
	return ok && c >= 0
}

// LowestFixing is the lowest version above current that fixes every
// vulnerability among advisories and that a project can install: listed,
// usable on its platforms, and not a prerelease unless current is one.
// Empty when there is none.
func LowestFixing(v ecosystem.Versioning, current string, advisories []ecosystem.Advisory, versions []ecosystem.PublishedVersion) string {
	best := ""
	for _, pv := range versions {
		if pv.Unlisted || pv.Compat == ecosystem.Incompatible || pv.Prerelease && !v.Prerelease(current) ||
			!ecosystem.Newer(v, pv.Version, current) || best != "" && !ecosystem.Newer(v, best, pv.Version) {
			continue
		}
		if !slices.ContainsFunc(advisories, func(a ecosystem.Advisory) bool {
			return a.Vulnerability() && !Fixes(v, current, pv.Version, a, versions)
		}) {
			best = pv.Version
		}
	}
	return best
}

func published(v ecosystem.Versioning, versions []ecosystem.PublishedVersion, version string) (ecosystem.PublishedVersion, bool) {
	for _, pv := range versions {
		if pv.Version == version {
			return pv, true
		}
	}
	for _, pv := range versions {
		if c, ok := v.Compare(pv.Version, version); ok && c == 0 {
			return pv, true
		}
	}
	return ecosystem.PublishedVersion{}, false
}

// inRange reports whether version is in an advisory's range: comparators
// separated by spaces or commas, all of which must hold, in alternatives
// separated by "||". ok is false for a range written any other way.
func inRange(v ecosystem.Versioning, text, version string) (in, ok bool) {
	if strings.TrimSpace(text) == "" {
		return false, false
	}
	for _, alternative := range strings.Split(text, "||") {
		fields := strings.FieldsFunc(alternative, func(r rune) bool { return r == ' ' || r == ',' })
		if len(fields) == 0 {
			return false, false
		}
		holds, operator := true, ""
		for _, field := range fields {
			if field == "*" {
				continue
			}
			bound := strings.TrimLeft(field, "<>=")
			operator += field[:len(field)-len(bound)]
			if bound == "" {
				continue // ">= 1.0": the version is the next field
			}
			c, comparable := v.Compare(version, bound)
			if !comparable {
				c, comparable = v.Compare(version, "v"+bound) // Go, whose ranges leave the v out
			}
			if !comparable {
				return false, false
			}
			switch operator {
			case "<":
				holds = holds && c < 0
			case "<=":
				holds = holds && c <= 0
			case ">":
				holds = holds && c > 0
			case ">=":
				holds = holds && c >= 0
			case "=", "==":
				holds = holds && c == 0
			default:
				return false, false // a bare version, or ^ or ~
			}
			operator = ""
		}
		if operator != "" {
			return false, false
		}
		in = in || holds
	}
	return in, true
}
