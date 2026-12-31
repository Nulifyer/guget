package npm

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// Deno reads npm ranges in a way of its own: each part between "||" is one
// span from a lower to an upper bound, and deno.lock has the span written
// again, "^1.0.0" as "1". What a span allows differs from npm's reading at
// prereleases, so the deno.lock writer uses these types and not npmsemver.

// denoVersion is a version as deno compares it.
type denoVersion struct {
	major, minor, patch uint64
	pre, build          []string
}

func (v denoVersion) String() string {
	var b strings.Builder
	b.WriteString(strconv.FormatUint(v.major, 10) + "." + strconv.FormatUint(v.minor, 10) + "." + strconv.FormatUint(v.patch, 10))
	if len(v.pre) > 0 {
		b.WriteString("-" + strings.Join(v.pre, "."))
	}
	if len(v.build) > 0 {
		b.WriteString("+" + strings.Join(v.build, "."))
	}
	return b.String()
}

func (v denoVersion) sameTriple(o denoVersion) bool {
	return v.major == o.major && v.minor == o.minor && v.patch == o.patch
}

func (v denoVersion) zero() bool {
	return v.major == 0 && v.minor == 0 && v.patch == 0 && len(v.pre) == 0 && len(v.build) == 0
}

func (v denoVersion) compare(o denoVersion) int {
	if c := cmp.Or(cmp.Compare(v.major, o.major), cmp.Compare(v.minor, o.minor), cmp.Compare(v.patch, o.patch)); c != 0 {
		return c
	}
	switch {
	case len(v.pre) == 0 && len(o.pre) == 0:
		return 0
	case len(o.pre) == 0:
		return -1
	case len(v.pre) == 0:
		return 1
	}
	for i := 0; ; i++ {
		switch {
		case i == len(v.pre) && i == len(o.pre):
			return 0
		case i == len(v.pre):
			return -1
		case i == len(o.pre):
			return 1
		}
		a, b := v.pre[i], o.pre[i]
		an, aErr := strconv.ParseUint(a, 10, 64)
		bn, bErr := strconv.ParseUint(b, 10, 64)
		c := 0
		switch {
		case aErr == nil && bErr == nil:
			c = cmp.Compare(an, bn)
		case aErr == nil:
			return -1
		case bErr == nil:
			return 1
		}
		if c = cmp.Or(c, strings.Compare(a, b)); c != 0 {
			return c
		}
	}
}

// denoBound is one end of a span; one that is not set allows everything.
type denoBound struct {
	set, exclusive bool
	v              denoVersion
}

type denoSpan struct{ start, end denoBound }

// none reports a span nothing is in, which deno drops from a range.
func (s denoSpan) none() bool {
	e := s.end
	return e.set && e.exclusive && e.v.major == 0 && e.v.minor == 0 && e.v.patch == 0
}

// holds reports whether v is between the span's ends, a pre-release too.
func (s denoSpan) holds(v denoVersion) bool {
	if s.start.set {
		if c := v.compare(s.start.v); c < 0 || c == 0 && s.start.exclusive {
			return false
		}
	}
	if s.end.set {
		if c := v.compare(s.end.v); c > 0 || c == 0 && s.end.exclusive {
			return false
		}
	}
	return true
}

func (s denoSpan) allows(v denoVersion) bool {
	if !s.holds(v) {
		return false
	}
	if len(v.pre) == 0 {
		return true
	}
	names := func(b denoBound) bool { return b.set && len(b.v.pre) > 0 && b.v.sameTriple(v) }
	return names(s.start) || names(s.end)
}

func denoClampStart(a, b denoBound) denoBound {
	if !a.set || !b.set {
		if a.set {
			return a
		}
		return b
	}
	if c := a.v.compare(b.v); c > 0 || c == 0 && a.exclusive {
		return a
	}
	return b
}

func denoClampEnd(a, b denoBound) denoBound {
	if !a.set || !b.set {
		if a.set {
			return a
		}
		return b
	}
	if c := a.v.compare(b.v); c < 0 || c == 0 && a.exclusive {
		return a
	}
	return b
}

func (s denoSpan) clamp(o denoSpan) denoSpan {
	start, end := denoClampStart(s.start, o.start), denoClampEnd(s.end, o.end)
	if start.set {
		start = denoClampEnd(start, end)
	}
	return denoSpan{start, end}
}

func (s denoSpan) String() string {
	lo, hi := s.start, s.end
	switch {
	case !lo.set && !hi.set:
		return "*"
	case !lo.set && hi.exclusive:
		return "<" + hi.v.String()
	case !lo.set:
		return "<=" + hi.v.String()
	case !hi.set && lo.exclusive:
		return ">" + lo.v.String()
	case !hi.set:
		return ">=" + lo.v.String()
	case lo.exclusive && hi.exclusive:
		return ">" + lo.v.String() + " <" + hi.v.String()
	case lo.exclusive:
		return ">" + lo.v.String() + " <=" + hi.v.String()
	case !hi.exclusive:
		switch {
		case lo.v.String() == hi.v.String():
			return lo.v.String()
		case lo.v.zero():
			return "<=" + hi.v.String()
		}
		return ">=" + lo.v.String() + " <=" + hi.v.String()
	}
	a, b := lo.v, hi.v
	plain := len(b.pre) == 0 && len(b.build) == 0
	if plain && a.patch == 0 && b.patch == 0 && len(a.pre) == 0 && len(a.build) == 0 {
		if a.minor == 0 && b.minor == 0 {
			if b.major == a.major+1 {
				return strconv.FormatUint(a.major, 10)
			}
		} else if a.major == b.major && b.minor == a.minor+1 {
			return strconv.FormatUint(a.major, 10) + "." + strconv.FormatUint(a.minor, 10)
		}
	}
	tilde := plain && a.major == b.major &&
		(a.minor == b.minor && a.patch == b.patch && len(a.pre) > 0 || b.minor == a.minor+1 && b.patch == 0)
	caret := plain && (a.major == 0 && a.minor == 0 && b.minor == 0 && b.patch == a.patch+1 ||
		a.major != 0 && b.major == a.major+1 && b.minor == 0 && b.patch == 0)
	switch {
	case tilde:
		return "~" + a.String()
	case caret:
		return "^" + a.String()
	case a.zero():
		return "<" + b.String()
	}
	return ">=" + a.String() + " <" + b.String()
}

// denoReq is a range or a dist-tag as deno reads it.
type denoReq struct {
	raw   string // as written, which deno sorts by
	tag   string // a dist-tag, else ""
	spans []denoSpan
	key   string // the same for two that deno takes as equal
}

// compareDenoReqs is the order deno puts two ranges of a package from
// deno.json in: tags, then the higher start, then the lower end.
func compareDenoReqs(a, b *denoReq) int {
	if a.tag != "" || b.tag != "" {
		return strings.Compare(b.tag, a.tag)
	}
	kind := func(a, b denoBound) int {
		switch {
		case a.exclusive == b.exclusive:
			return 0
		case a.exclusive:
			return -1
		}
		return 1
	}
	bound := func(a, b denoBound, by func() int) int {
		switch {
		case a.set && b.set:
			return by()
		case a.set:
			return -1
		case b.set:
			return 1
		}
		return 0
	}
	for i := range min(len(a.spans), len(b.spans)) {
		x, y := a.spans[i], b.spans[i]
		c := bound(x.start, y.start, func() int { return cmp.Or(y.start.v.compare(x.start.v), kind(x.start, y.start)) })
		c = cmp.Or(c, bound(x.end, y.end, func() int { return cmp.Or(x.end.v.compare(y.end.v), kind(y.end, x.end)) }))
		if c != 0 {
			return c
		}
	}
	return cmp.Compare(len(a.spans), len(b.spans))
}

func (r *denoReq) allows(v denoVersion) bool {
	return slices.ContainsFunc(r.spans, func(s denoSpan) bool { return s.allows(v) })
}

func (r *denoReq) String() string {
	if r.tag != "" {
		return r.tag
	}
	if len(r.spans) == 0 {
		return "*"
	}
	parts := make([]string, len(r.spans))
	for i, s := range r.spans {
		parts[i] = s.String()
	}
	return strings.Join(parts, " || ")
}

func (r *denoReq) setKey() {
	if r.tag != "" {
		r.key = "tag " + r.tag
		return
	}
	var b strings.Builder
	bound := func(x denoBound) {
		switch {
		case !x.set:
			b.WriteByte('-')
		case x.exclusive:
			b.WriteString("x" + x.v.String())
		default:
			b.WriteString("i" + x.v.String())
		}
	}
	for _, s := range r.spans {
		bound(s.start)
		b.WriteByte(' ')
		bound(s.end)
		b.WriteByte('|')
	}
	r.key = b.String()
}

// parseDenoReq reads a range or a dist-tag from a package.json; ok is
// false for text deno takes as neither.
func parseDenoReq(text string) (*denoReq, bool) {
	text = strings.TrimSpace(text)
	r := &denoReq{raw: text}
	if text == "" {
		r.spans = []denoSpan{{}}
		r.setKey()
		return r, true
	}
	type item struct {
		span denoSpan
		bad  string // text that is no range
		ok   bool
	}
	var items []item
	rest := text
	for rest != "" {
		after, span := denoParseSpan(rest)
		if tail := trimSpaceLeft(after); tail == "" || strings.HasPrefix(tail, "||") {
			items = append(items, item{span: span, ok: true})
		} else {
			end := strings.Index(rest, "||")
			if end < 0 {
				end = len(rest)
			}
			items = append(items, item{bad: strings.TrimSpace(rest[:end])})
			after = rest[end:]
		}
		rest = after
		tail := trimSpaceLeft(rest)
		if !strings.HasPrefix(tail, "||") {
			break
		}
		rest = trimSpaceLeft(tail[2:])
	}
	if rest != "" {
		return nil, false
	}
	if len(items) == 1 && !items[0].ok {
		for _, c := range items[0].bad {
			if !unicode.IsLetter(c) && !unicode.IsNumber(c) && !strings.ContainsRune("-_.~", c) {
				return nil, false
			}
		}
		r.tag = items[0].bad
		r.setKey()
		return r, r.tag != ""
	}
	for _, it := range items {
		if it.ok && !it.span.none() {
			r.spans = append(r.spans, it.span)
		}
	}
	r.setKey()
	return r, true
}

func trimSpaceLeft(s string) string { return strings.TrimLeftFunc(s, unicode.IsSpace) }

// denoPartial is a version some of whose parts may be left out or be
// wildcards.
type denoPartial struct {
	major, minor, patch          uint64
	anyMajor, anyMinor, anyPatch bool
	pre, build                   []string
}

func denoNumber(s string) (string, uint64, bool) {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	n, err := strconv.ParseUint(s[:i], 10, 64)
	return s[i:], n, err == nil
}

func denoParts(s string) (string, []string) {
	var parts []string
	for {
		i := 0
		for i < len(s) && (s[i] == '-' || s[i] >= '0' && s[i] <= '9' || s[i] >= 'a' && s[i] <= 'z' || s[i] >= 'A' && s[i] <= 'Z') {
			i++
		}
		if i == 0 {
			return s, parts
		}
		parts = append(parts, s[:i])
		if s = s[i:]; !strings.HasPrefix(s, ".") {
			return s, parts
		}
		s = s[1:]
	}
}

func denoQualifier(s string) (rest string, pre, build []string) {
	if after, parts := denoParts(strings.TrimPrefix(s, "-")); len(parts) > 0 {
		s, pre = after, parts
	}
	if after, ok := strings.CutPrefix(s, "+"); ok {
		if after, parts := denoParts(after); len(parts) > 0 {
			s, build = after, parts
		}
	}
	return s, pre, build
}

func denoParsePartial(s string) (string, denoPartial, bool) {
	s = strings.TrimPrefix(s, "v")
	x := func(s string) (rest string, n uint64, wild, ok bool) {
		if s != "" && strings.ContainsRune("xX*", rune(s[0])) {
			return s[1:], 0, true, true
		}
		rest, n, ok = denoNumber(s)
		return rest, n, false, ok
	}
	p := denoPartial{anyMinor: true, anyPatch: true}
	var ok bool
	if s, p.major, p.anyMajor, ok = x(s); !ok {
		return s, p, false
	}
	if !strings.HasPrefix(s, ".") {
		return s, p, true
	}
	rest, n, wild, ok := x(s[1:])
	if !ok {
		return s, p, true
	}
	s, p.minor, p.anyMinor = rest, n, wild
	if !strings.HasPrefix(s, ".") {
		return s, p, true
	}
	if rest, n, wild, ok = x(s[1:]); !ok {
		return s, p, true
	}
	p.patch, p.anyPatch = n, wild
	s, p.pre, p.build = denoQualifier(rest)
	return s, p, true
}

// parseDenoVersion reads a published version.
func parseDenoVersion(s string) (denoVersion, bool) {
	s = trimSpaceLeft(strings.TrimPrefix(strings.TrimSpace(s), "="))
	s = trimSpaceLeft(strings.TrimPrefix(s, "v"))
	var v denoVersion
	for i, n := range []*uint64{&v.major, &v.minor, &v.patch} {
		if i > 0 {
			if !strings.HasPrefix(s, ".") {
				return v, false
			}
			s = s[1:]
		}
		var ok bool
		if s, *n, ok = denoNumber(s); !ok {
			return v, false
		}
	}
	s, v.pre, v.build = denoQualifier(s)
	return v, s == ""
}

func atLeast(v denoVersion) denoBound { return denoBound{set: true, v: v} }
func below(v denoVersion) denoBound   { return denoBound{set: true, exclusive: true, v: v} }

func (p denoPartial) lower() denoBound {
	return atLeast(denoVersion{major: p.major, minor: p.minor, patch: p.patch, pre: p.pre, build: p.build})
}

func (p denoPartial) upper() denoBound {
	switch {
	case p.anyMajor:
		return denoBound{}
	case p.anyMinor:
		return below(denoVersion{major: p.major + 1, patch: p.patch})
	case p.anyPatch:
		return below(denoVersion{major: p.major, minor: p.minor + 1})
	}
	return atLeast(denoVersion{major: p.major, minor: p.minor, patch: p.patch, pre: p.pre})
}

func (p denoPartial) tilde() denoSpan {
	switch {
	case p.anyMajor:
		return denoSpan{}
	case p.anyMinor:
		return denoSpan{p.lower(), below(denoVersion{major: p.major + 1})}
	}
	return denoSpan{p.lower(), below(denoVersion{major: p.major, minor: p.minor + 1})}
}

func (p denoPartial) caret() denoSpan {
	switch {
	case p.anyMajor:
		return denoSpan{}
	case p.major > 0 || p.anyMinor:
		return denoSpan{p.lower(), below(denoVersion{major: p.major + 1})}
	case p.minor > 0 || p.anyPatch:
		return denoSpan{p.lower(), below(denoVersion{minor: p.minor + 1})}
	}
	return denoSpan{p.lower(), below(denoVersion{patch: p.patch + 1})}
}

func (p denoPartial) equal() denoSpan {
	switch {
	case p.anyMajor:
		return denoSpan{}
	case p.anyMinor || p.anyPatch:
		start, end := denoVersion{major: p.major}, denoVersion{major: p.major}
		if p.anyPatch {
			if !p.anyMinor {
				end.minor++
			}
		} else {
			start.patch, end.patch = p.patch, p.patch
		}
		if p.anyMinor {
			end.major++
		} else {
			start.minor = p.minor
			end.minor += p.minor
		}
		return denoSpan{atLeast(start), below(end)}
	}
	v := denoVersion{major: p.major, minor: p.minor, patch: p.patch, pre: p.pre, build: p.build}
	return denoSpan{atLeast(v), atLeast(v)}
}

var denoNoSpan = denoSpan{atLeast(denoVersion{}), below(denoVersion{})}

func (p denoPartial) above(exclusive bool) denoSpan {
	if p.anyMajor {
		if exclusive {
			return denoNoSpan
		}
		return denoSpan{}
	}
	v := denoVersion{major: p.major}
	if !exclusive {
		v.pre = p.pre
	}
	if !p.anyMinor {
		v.minor = p.minor
	} else if exclusive {
		exclusive = false
		v.major++
	}
	if !p.anyPatch {
		v.patch = p.patch
		if len(p.pre) > 0 && exclusive {
			v.pre = p.pre
		}
	} else if exclusive {
		exclusive = false
		v.minor++
	}
	return denoSpan{start: denoBound{set: true, exclusive: exclusive, v: v}}
}

func (p denoPartial) under(exclusive bool) denoSpan {
	if p.anyMajor {
		if exclusive {
			return denoNoSpan
		}
		return denoSpan{}
	}
	v := denoVersion{major: p.major}
	if !p.anyMinor {
		v.minor = p.minor
	} else {
		if !exclusive {
			v.major++
		}
		exclusive = true
	}
	if !p.anyPatch {
		v.patch = p.patch
		if len(p.pre) > 0 && exclusive {
			v.pre = p.pre
		}
	} else {
		if !exclusive {
			v.minor++
		}
		exclusive = true
	}
	if !exclusive {
		v.pre = p.pre
	}
	return denoSpan{atLeast(denoVersion{}), denoBound{set: true, exclusive: exclusive, v: v}}
}

// denoParseSpan reads one part of a range, and returns what follows it.
func denoParseSpan(s string) (string, denoSpan) {
	if rest, lo, ok := denoParsePartial(s); ok {
		if dash := trimSpaceLeft(rest); dash != rest && strings.HasPrefix(dash, "-") {
			if hi := trimSpaceLeft(dash[1:]); hi != dash[1:] {
				if rest, hi, ok := denoParsePartial(hi); ok {
					return rest, denoSpan{lo.lower(), hi.upper()}
				}
			}
		}
	}
	var span denoSpan
	for s != "" {
		rest, one, ok := denoParseSimple(s)
		if !ok {
			break
		}
		span = span.clamp(one)
		s = rest
		tail := trimSpaceLeft(s)
		switch {
		case strings.HasPrefix(tail, "&&"):
			s = trimSpaceLeft(tail[2:])
		case strings.HasPrefix(tail, ","):
			s = trimSpaceLeft(tail[1:])
		case tail != s:
			s = tail
		default:
			return s, span
		}
	}
	return s, span
}

// denoOperator cuts a comparison operator from s.
func denoOperator(s string) (rest, op string, ok bool) {
	for _, op := range []string{">=", "<=", "<", ">", "="} {
		if rest, ok := strings.CutPrefix(s, op); ok {
			return rest, op, true
		}
	}
	return s, "", false
}

func denoParseSimple(s string) (string, denoSpan, bool) {
	// ~ or ^, which an operator and a space may stand before.
	sign := func(s string, signs ...string) (string, bool) {
		cut := func(s string) (string, bool) {
			for _, sign := range signs {
				if rest, ok := strings.CutPrefix(s, sign); ok {
					rest = trimSpaceLeft(strings.TrimLeft(rest, "="))
					return trimSpaceLeft(strings.TrimPrefix(rest, "v")), true
				}
			}
			return s, false
		}
		if rest, _, ok := denoOperator(s); ok {
			if after := trimSpaceLeft(rest); after != rest {
				if rest, ok := cut(after); ok {
					return rest, true
				}
			}
		}
		return cut(s)
	}
	if rest, ok := sign(s, "~>", "~"); ok {
		if rest, p, ok := denoParsePartial(rest); ok {
			return rest, p.tilde(), true
		}
	}
	if rest, ok := sign(s, "^"); ok {
		if rest, p, ok := denoParsePartial(rest); ok {
			return rest, p.caret(), true
		}
	}
	if rest, op, ok := denoOperator(s); ok {
		rest, p, ok := denoParsePartial(trimSpaceLeft(rest))
		if !ok {
			return s, denoSpan{}, false
		}
		switch op {
		case ">=", ">":
			return rest, p.above(op == ">"), true
		case "<=", "<":
			return rest, p.under(op == "<"), true
		}
		return rest, p.equal(), true
	}
	rest, p, ok := denoParsePartial(s)
	return rest, p.equal(), ok
}

// denoRange is a package.json range as deno writes it in deno.lock. ok is
// false for one deno does not read, or does not read back from the lockfile
// as the same range.
func denoRange(rng string) (string, bool) {
	r, ok := parseDenoReq(rng)
	if !ok {
		return "", false
	}
	text := r.String()
	again, ok := parseDenoReq(text)
	return text, ok && again.key == r.key
}
