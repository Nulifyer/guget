package cargo

import (
	"strconv"
	"strings"
)

// heldSpec reports whether spec is a requirement someone narrowed on
// purpose (ecosystem.Dependency.Held): a tilde ("~1.2.3", "~1.2"), a
// wildcard ("1.2.*", "1.*"), or comparators with an explicit upper bound
// (">=1.2, <1.5", "<2"). Cargo's default bare "1.2.3", a caret, ">=1.2",
// "*", and an exact pin "=1.2.3" (Dependency.Pinned) are not.
func heldSpec(spec string) bool {
	r, err := parseReq(spec)
	if err != nil || r.star || len(r.comparators) == 0 || exactPin(spec) {
		return false
	}
	for _, c := range r.comparators {
		switch c.op {
		case opTilde, opWildcard, opLess, opLessEq:
			return true
		}
	}
	return false
}

// rewriteWildcard writes version in a wildcard requirement's form, keeping
// how many numbers it names: "1.2.*" to 2.1.0 is "2.1.*", "1.*" is "2.*".
func rewriteWildcard(c comparator, version string) (string, bool) {
	v, err := parseVersion(version)
	if err != nil {
		return "", false
	}
	nums := []uint64{v.major, v.minor, v.patch}
	parts := strings.Split(c.text, ".")
	out := make([]string, len(parts))
	for i, part := range parts {
		if isWild(part) {
			out[i] = part
			continue
		}
		out[i] = strconv.FormatUint(nums[i], 10)
	}
	return c.prefix + strings.Join(out, "."), true
}
