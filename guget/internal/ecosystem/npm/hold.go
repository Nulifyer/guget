package npm

import (
	"regexp"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// holdForm is how a spec narrows the versions it allows, when someone
// narrowed it on purpose (ecosystem.Dependency.Held).
type holdForm int

const (
	noHold holdForm = iota
	// tildeHold is "~1.2.3", "~1.2", or "~1": a minor (or major) held by
	// the tilde, which npm writes by default under save-prefix "~".
	tildeHold
	// partialHold is an x-range or a partial version: "1.2.x", "1.x",
	// "1.2.*", "1.2", "1".
	partialHold
	// boundedHold is a range with an explicit upper bound in every part:
	// ">=3.0.0 <3.3.0", "1.2 - 1.4", "<4". It has no form a rewrite keeps.
	boundedHold
)

// partialRe is a partial version or x-range with an optional "~", "~>",
// or "=", and nothing else: each part after the first is a number or a
// wildcard, and a wildcard is followed only by wildcards.
var partialRe = regexp.MustCompile(`^(~>|~|=)?v?(\d+)(?:\.(\d+|[xX*]))?(?:\.(\d+|[xX*]))?$`)

// holdOf classifies spec. "^1.2.3", an exact "1.2.3", ">=1.2.3", "*", a
// dist-tag, or a protocol spec is no hold.
func holdOf(spec string) holdForm {
	spec = strings.TrimSpace(spec)
	if form, ok := singleHold(spec); ok {
		return form
	}
	if bounded(spec) {
		return boundedHold
	}
	return noHold
}

// singleHold classifies a spec of one version with an operator, or a
// partial version; ok is false for any other spec.
func singleHold(spec string) (holdForm, bool) {
	if prefix, ok := npmsemver.RangeStyle(spec); ok {
		if prefix == "~" || prefix == "~>" {
			return tildeHold, true
		}
		return noHold, true
	}
	if parts, ok := partialParts(spec); ok {
		switch {
		case parts.prefix == "~" || parts.prefix == "~>":
			return tildeHold, true
		case parts.wild || len(parts.nums) < 3:
			return partialHold, true
		}
		return noHold, true
	}
	return noHold, false
}

// held reports whether spec is a hold under the tool's save-prefix: a
// tilde is none when the tool writes it by default.
func held(spec, savePrefix string) bool {
	switch holdOf(spec) {
	case tildeHold:
		return savePrefix != "~" && savePrefix != "~>"
	case partialHold, boundedHold:
		return true
	}
	return false
}

type partial struct {
	prefix string
	// nums are the numbers written before the first wildcard, and seps
	// the text of each part after them ("x", "*").
	nums  []string
	seps  []string
	wild  bool
	vFlag bool
}

func partialParts(spec string) (partial, bool) {
	m := partialRe.FindStringSubmatch(spec)
	if m == nil {
		return partial{}, false
	}
	p := partial{prefix: m[1], vFlag: strings.Contains(spec, "v")}
	for _, part := range m[2:] {
		switch {
		case part == "":
		case part == "x" || part == "X" || part == "*":
			p.wild = true
			p.seps = append(p.seps, part)
		case p.wild:
			return partial{}, false // 1.x.3
		default:
			p.nums = append(p.nums, part)
		}
	}
	return p, true
}

// rewriteHold writes version in spec's partial form, keeping how many
// numbers it names and its wildcards: "5.4.x" to 7.0.2 is "7.0.x", "18"
// is "19", "~1.2" is "~7.0". ok is false for a spec of another form.
func rewriteHold(spec, version string) (string, bool) {
	p, ok := partialParts(strings.TrimSpace(spec))
	if !ok {
		return "", false
	}
	v, err := npmsemver.Parse(version)
	if err != nil {
		return "", false
	}
	nums := []uint64{v.Major, v.Minor, v.Patch}
	var b strings.Builder
	b.WriteString(p.prefix)
	if p.vFlag {
		b.WriteString("v")
	}
	for i := range p.nums {
		if i > 0 {
			b.WriteByte('.')
		}
		b.WriteString(uitoa(nums[i]))
	}
	for _, sep := range p.seps {
		b.WriteString("." + sep)
	}
	return b.String(), true
}

func uitoa(n uint64) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// bounded reports whether every part of a union has an explicit upper
// bound: a "<" or "<=" comparator, a hyphen range, or a tilde or partial
// hold. A union with a caret or open part is no hold.
func bounded(spec string) bool {
	if _, err := npmsemver.ParseRangeLoose(spec); err != nil {
		return false
	}
	for _, part := range strings.Split(spec, "||") {
		part = strings.TrimSpace(part)
		if part == "" {
			return false
		}
		if strings.Contains(part, " - ") {
			continue
		}
		if form, _ := singleHold(part); form == tildeHold || form == partialHold {
			continue
		}
		upper := false
		for _, c := range strings.Fields(part) {
			if strings.HasPrefix(c, "<") {
				upper = true
			}
		}
		if !upper {
			return false
		}
	}
	return true
}
