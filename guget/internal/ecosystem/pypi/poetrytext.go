package pypi

import (
	"slices"
	"strings"
)

type textKind int

const (
	textAny textKind = iota
	textEmpty
	textOne
	textMulti
	textUnion
)

// poetryText is what a marker allows of a value that is no version, as
// Poetry computes with it: value or not value, all of parts, or one of them.
type poetryText struct {
	kind  textKind
	not   bool
	value string
	parts []*poetryText
	// extra is set for the extras, which can have several values at once.
	extra bool
	key   string
}

var (
	anyText   = &poetryText{kind: textAny, key: "*"}
	emptyText = &poetryText{kind: textEmpty}
)

func oneText(value string, not, extra bool) *poetryText {
	key := value
	if not {
		key = "!=" + value
	}
	return &poetryText{kind: textOne, value: value, not: not, extra: extra, key: key}
}

func manyText(kind textKind, extra bool, parts ...*poetryText) *poetryText {
	keys := make([]string, len(parts))
	for i, p := range parts {
		keys[i] = p.key
	}
	sep := ", "
	if kind == textUnion {
		sep = " || "
	}
	return &poetryText{kind: kind, extra: extra, parts: parts, key: strings.Join(keys, sep)}
}

func (t *poetryText) equal(o *poetryText) bool { return t.kind == o.kind && t.key == o.key }

func (t *poetryText) String() string { return t.key }

func hasText(list []*poetryText, t *poetryText) bool { return slices.ContainsFunc(list, t.equal) }

func withoutTexts(list, out []*poetryText) []*poetryText {
	return slices.DeleteFunc(slices.Clone(list), func(t *poetryText) bool { return hasText(out, t) })
}

func subsetText(a, b []*poetryText) bool { return len(withoutTexts(a, b)) == 0 }

// allowsAll is for two single comparisons.
func (t *poetryText) allowsAll(o *poetryText) bool {
	if !o.not {
		return t.not != (t.value == o.value)
	}
	return t.equal(o)
}

func (t *poetryText) and(o *poetryText) *poetryText {
	switch {
	case t.kind == textAny || o.kind == textEmpty:
		return o
	case o.kind == textAny || t.kind == textEmpty:
		return t
	case t.kind == textOne && o.kind == textOne:
		switch {
		case t.equal(o):
			return t
		case t.extra && t.value == o.value:
			return emptyText
		case t.extra:
			return manyText(textMulti, true, t, o)
		case t.allowsAll(o):
			return o
		case o.allowsAll(t):
			return t
		case !t.not || !o.not:
			return emptyText
		}
		return manyText(textMulti, false, t, o)
	case t.kind == textOne:
		return o.and(t)
	case t.kind == textMulti && o.kind == textMulti:
		if t.extra {
			for _, a := range slices.Concat(t.parts, o.parts) {
				if hasText(t.parts, oneText(a.value, !a.not, true)) || hasText(o.parts, oneText(a.value, !a.not, true)) {
					return emptyText
				}
			}
		}
		return manyText(textMulti, t.extra, slices.Concat(t.parts, withoutTexts(o.parts, t.parts))...)
	case t.kind == textMulti && o.kind == textOne:
		switch {
		case hasText(t.parts, o):
			return t
		case t.names(o.value):
			return emptyText
		case !o.not && !t.extra:
			return o
		}
		return manyText(textMulti, t.extra, append(slices.Clip(t.parts), o)...)
	case t.kind == textMulti:
		return o.and(t)
	}
	if o.kind == textUnion && subsetText(t.parts, o.parts) && subsetText(o.parts, t.parts) {
		return t
	}
	if o.extra && o.kind == textOne && hasText(t.parts, o) {
		return o
	}
	if o.kind == textOne {
		o = manyText(textUnion, o.extra, o)
	}
	var out []*poetryText
	add := func(c *poetryText) {
		same := func(p *poetryText) bool {
			return p.equal(c) || p.kind == textMulti && c.kind == textMulti && subsetText(p.parts, c.parts) && subsetText(c.parts, p.parts)
		}
		if c.kind != textEmpty && !slices.ContainsFunc(out, same) {
			out = append(out, c)
		}
	}
	if o.kind == textUnion {
		if subsetText(t.parts, o.parts) {
			return t
		}
		if subsetText(o.parts, t.parts) {
			if len(o.parts) == 1 {
				return o.parts[0]
			}
			return o
		}
		for _, a := range t.parts {
			for _, b := range o.parts {
				add(a.and(b))
			}
		}
	} else {
		for _, a := range t.parts {
			for _, b := range o.parts {
				a = a.and(b)
			}
			add(a)
		}
	}
	return unionText(t.extra, out)
}

func unionText(extra bool, parts []*poetryText) *poetryText {
	switch len(parts) {
	case 0:
		return emptyText
	case 1:
		return parts[0]
	}
	return manyText(textUnion, extra, parts...)
}

func (t *poetryText) names(value string) bool {
	return slices.ContainsFunc(t.parts, func(p *poetryText) bool { return p.value == value })
}

func (t *poetryText) or(o *poetryText) *poetryText {
	switch {
	case t.kind == textAny || o.kind == textEmpty:
		return t
	case o.kind == textAny || t.kind == textEmpty:
		return o
	case t.kind == textOne && o.kind == textOne:
		switch {
		case t.equal(o):
			return t
		case t.value == o.value:
			return anyText
		case t.extra:
			return manyText(textUnion, true, t, o)
		case t.allowsAll(o):
			return t
		case o.allowsAll(t):
			return o
		case t.not && o.not:
			return anyText
		}
		return manyText(textUnion, false, t, o)
	case t.kind == textOne && o.kind == textUnion:
		return manyText(textUnion, t.extra, t).or(o)
	case t.kind == textOne:
		return o.or(t)
	case t.kind == textMulti:
		return t.orMulti(o)
	}
	if t.equal(o) {
		return t
	}
	if o.kind == textOne {
		o = manyText(textUnion, o.extra, o)
	}
	var out []*poetryText
	if o.kind == textUnion {
		var ours, theirs, merged []*poetryText
		add := func(list *[]*poetryText, c *poetryText) {
			if !hasText(*list, c) {
				*list = append(*list, c)
			}
		}
		for _, b := range o.parts {
			for _, a := range t.parts {
				switch u := a.or(b); {
				case u.kind == textAny:
					return anyText
				case u.kind != textOne:
					add(&ours, a)
					add(&theirs, b)
				case u.equal(a):
					add(&ours, a)
				case u.equal(b):
					add(&theirs, b)
				default:
					add(&merged, u)
				}
			}
		}
		out = ours
		for _, c := range slices.Concat(theirs, merged) {
			add(&out, c)
		}
	} else {
		if slices.ContainsFunc(t.parts, func(c *poetryText) bool { return hasText(o.parts, c) }) {
			return t
		}
		rest := slices.DeleteFunc(slices.Clone(o.parts), func(b *poetryText) bool {
			return slices.ContainsFunc(t.parts, func(a *poetryText) bool { return a.kind == textOne && a.or(b).kind == textAny })
		})
		switch {
		case len(rest) == 0:
			return anyText
		case len(rest) < len(o.parts):
			return t.or(manyText(textUnion, t.extra, rest...))
		}
		out = append(slices.Clip(t.parts), o)
	}
	return unionText(t.extra, out)
}

func (t *poetryText) orMulti(o *poetryText) *poetryText {
	switch {
	case o.kind == textUnion:
		return o.or(t)
	case t.extra && o.kind == textMulti:
		switch {
		case subsetText(t.parts, o.parts):
			return t
		case subsetText(o.parts, t.parts):
			return o
		}
		return manyText(textUnion, true, t, o)
	case o.kind == textMulti:
		common := slices.DeleteFunc(slices.Clone(t.parts), func(c *poetryText) bool { return !hasText(o.parts, c) })
		switch len(common) {
		case 0:
			return anyText
		case 1:
			return common[0]
		}
		return manyText(textMulti, false, common...)
	case hasText(t.parts, o):
		return o
	}
	others := slices.DeleteFunc(slices.Clone(t.parts), func(c *poetryText) bool { return c.value == o.value })
	switch {
	case t.extra && len(t.parts) == 2 && t.names(o.value):
		return manyText(textUnion, true, append(others, o)...)
	case t.extra:
		return manyText(textUnion, true, t, o)
	case !t.names(o.value) && o.not:
		return anyText
	case !t.names(o.value):
		return t
	case len(others) == 1:
		return others[0]
	}
	return manyText(textMulti, false, others...)
}
