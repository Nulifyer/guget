package pnpmlock

import "github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"

// A release-age gate (minimumReleaseAge) hides the versions published too
// recently from everything pnpm picks. A dist-tag that names one of those
// then stands for an older version. Which one changed in 11.20.0 and
// 11.28.5.

// tagRule is how a release moves a tag off a version the gate holds back.
type tagRule int

const (
	tagAny    tagRule = iota // latest: any version of the same kind (stable or prerelease)
	tagBelow                 // latest: one below the version it names
	tagNearby                // the version's own major first, one of its prereleases next
)

// tagRules are the rules the pnpm that writes the lockfile may follow: two
// for a release between those compared with.
func (in Input) tagRules() []tagRule {
	switch {
	case in.Major < 11:
		return []tagRule{tagAny}
	case in.Major > 11 || in.since(11, "11.28.5"):
		return []tagRule{tagNearby}
	case in.since(11, "11.28.2"):
		return []tagRule{tagBelow, tagNearby}
	case in.since(11, "11.20.0"):
		return []tagRule{tagBelow}
	case in.since(11, "11.18.1"):
		return []tagRule{tagAny, tagBelow}
	}
	return []tagRule{tagAny}
}

// tagged is the version of doc that tag names for a pick, "" when none.
func (b *builder) tagged(doc *Packument, name, tag string) (string, error) {
	named := doc.DistTags[tag]
	hidden := false
	for _, v := range doc.Versions {
		if v.Version == named {
			hidden = v.Hidden
			break
		}
	}
	if !hidden {
		return named, nil
	}
	rules := b.in.tagRules()
	best := tagUnderGate(doc, tag, named, rules[0], false)
	for _, r := range rules {
		// A version whose deprecation was taken back is marked with an empty
		// message, which only some releases read as deprecated.
		for _, marked := range []bool{false, true} {
			if tagUnderGate(doc, tag, named, r, marked) != best {
				return "", unsupported("the release-age gate holds back %s's %s version", name, tag)
			}
		}
	}
	return best, nil
}

// tagUnderGate is the version tag stands for while the gate holds back
// named: the highest one rule allows, a version that is not deprecated
// first.
func tagUnderGate(doc *Packument, tag, named string, rule tagRule, marked bool) string {
	target, ok := parseVersion(named)
	if !ok {
		return ""
	}
	best, bestTier, bestDeprecated := "", 0, false
	var bestV npmsemver.Version
	for _, pv := range doc.Versions {
		v, ok := parseVersion(pv.Version)
		if pv.Hidden || !ok {
			continue
		}
		below := npmsemver.Compare(v, target) <= 0
		alike, near := v.IsPrerelease() == target.IsPrerelease(), v.Major == target.Major
		tier := 0
		switch {
		case rule == tagNearby && !below, rule == tagBelow && tag == "latest" && !below:
			continue
		case alike && near:
			tier = 2
		case alike && tag == "latest":
		case !alike && rule == tagNearby && v.IsPrerelease() && near:
			tier = 1
		default:
			continue
		}
		if rule != tagNearby {
			tier = 0
		}
		deprecated := pv.Deprecated || marked && pv.Undeprecated
		better := best == "" || bestDeprecated && !deprecated
		if best != "" && deprecated == bestDeprecated {
			better = tier > bestTier || tier == bestTier && npmsemver.Compare(v, bestV) > 0
		}
		if better {
			best, bestTier, bestDeprecated, bestV = pv.Version, tier, deprecated, v
		}
	}
	return best
}
