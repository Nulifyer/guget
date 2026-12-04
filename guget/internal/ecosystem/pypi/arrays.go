package pypi

import (
	"errors"
	"strings"
	"unicode"
)

// Dependency arrays are edited the way the tool that owns the project edits
// them. uv uses toml_edit and reformats the whole array into one item per
// line (reformat_array_multiline in uv's crates/uv-project-edit); Poetry
// uses tomlkit, which splices one item in or out and leaves the rest. Both
// are ported here from their sources so that guget writes the same bytes.

// arrTok is one token inside an array literal.
type arrTok struct {
	kind byte // 'w' whitespace and newlines, 'c' comment, 'v' value, ',' comma
	text string
}

// lexArray splits an array literal, brackets included, into tokens.
func lexArray(raw string) ([]arrTok, error) {
	if !strings.HasPrefix(raw, "[") || !strings.HasSuffix(raw, "]") {
		return nil, errors.New("not an array")
	}
	data := []byte(raw)
	var out []arrTok
	i := 1
	for i < len(data)-1 {
		switch c := data[i]; {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			j := i
			for j < len(data)-1 && strings.IndexByte(" \t\r\n", data[j]) >= 0 {
				j++
			}
			out = append(out, arrTok{'w', raw[i:j]})
			i = j
		case c == '#':
			j := i
			for j < len(data)-1 && data[j] != '\n' && data[j] != '\r' {
				j++
			}
			out = append(out, arrTok{'c', raw[i:j]})
			i = j
		case c == ',':
			out = append(out, arrTok{',', ","})
			i++
		default:
			s := &scanner{data: data, i: i}
			if err := s.value(); err != nil {
				return nil, err
			}
			if s.i <= i || s.i > len(data)-1 {
				return nil, errors.New("unreadable array")
			}
			out = append(out, arrTok{'v', raw[i:s.i]})
			i = s.i
		}
	}
	return out, nil
}

// --- toml_edit -----------------------------------------------------------

// teItem is an array value with toml_edit's decor: the whitespace and
// comments before it (after the previous comma) and after it (before its
// comma).
type teItem struct {
	prefix, raw, suffix string
}

// teArray is an array as toml_edit holds it.
type teArray struct {
	items []teItem
	// trailing is what follows the last comma; trailingComma says whether
	// the last value has one.
	trailing      string
	trailingComma bool
}

func parseTEArray(raw string) (*teArray, error) {
	toks, err := lexArray(raw)
	if err != nil {
		return nil, err
	}
	a := &teArray{}
	acc := ""
	var cur *teItem
	for _, t := range toks {
		switch t.kind {
		case 'w', 'c':
			acc += t.text
		case 'v':
			cur = &teItem{prefix: acc, raw: t.text}
			acc = ""
		case ',':
			cur.suffix = acc
			a.items = append(a.items, *cur)
			cur, acc = nil, ""
		}
	}
	if cur != nil {
		cur.suffix = acc
		a.items = append(a.items, *cur)
	} else {
		a.trailing = acc
		a.trailingComma = len(a.items) > 0
	}
	return a, nil
}

func (a *teArray) render() string {
	var b strings.Builder
	b.WriteByte('[')
	for i, it := range a.items {
		b.WriteString(it.prefix)
		b.WriteString(it.raw)
		b.WriteString(it.suffix)
		if i < len(a.items)-1 || a.trailingComma {
			b.WriteByte(',')
		}
	}
	b.WriteString(a.trailing)
	b.WriteByte(']')
	return b.String()
}

// strValue is an item's string value, if it is a string.
func (it teItem) strValue() (string, bool) { return decodeTOMLString(it.raw) }

// uvSplitSpecifiers is uv's split_specifiers: the name (with extras) and
// the rest of a requirement string.
func uvSplitSpecifiers(req string) (string, string) {
	if i := strings.IndexAny(req, "><=~!@"); i >= 0 {
		return strings.TrimSpace(req[:i]), strings.TrimSpace(req[i:])
	}
	return strings.TrimSpace(req), ""
}

type pair struct{ a, b string }

func pairLess(x, y pair) bool { return x.a < y.a || x.a == y.a && x.b < y.b }

// uvAdd inserts req (a requirement string without a version) the way uv
// add does: in sorted position when the array is sorted, else after the
// last string, then reformats the array. It returns the new item's index.
func (a *teArray) uvAdd(req string) int {
	var reqs []string
	for _, it := range a.items {
		if s, ok := it.strValue(); ok {
			reqs = append(reqs, s)
		}
	}
	sortedBy := func(key func(string) pair) bool {
		for i := 1; i < len(reqs); i++ {
			if pairLess(key(reqs[i]), key(reqs[i-1])) {
				return false
			}
		}
		return true
	}
	split := func(s string) pair { n, r := uvSplitSpecifiers(s); return pair{n, r} }
	lowerSplit := func(s string) pair { return split(strings.ToLower(s)) }
	lower := func(s string) pair { return pair{strings.ToLower(s), ""} }
	plain := func(s string) pair { return pair{s, ""} }
	var key func(string) pair
	switch {
	case sortedBy(lowerSplit):
		key = lowerSplit
	case sortedBy(split):
		key = split
	case sortedBy(lower):
		key = lower
	case sortedBy(plain):
		key = plain
	}
	index := -1
	if key != nil {
		for i, it := range a.items {
			if s, ok := it.strValue(); ok && pairLess(key(req), key(s)) {
				index = i
				break
			}
		}
	}
	if index < 0 {
		// After the last string, ahead of any include-group tables.
		index = len(a.items)
		for i := len(a.items) - 1; i >= 0; i-- {
			if _, ok := a.items[i].strValue(); ok {
				index = i + 1
				break
			}
		}
	}
	item := teItem{raw: quoteTOML(req)}
	switch {
	case index == len(a.items):
		item.prefix = a.trailing
		a.trailing = ""
	case index == 0:
	default:
		item.prefix = a.items[index].prefix
		a.items[index].prefix = ""
	}
	a.items = append(a.items, teItem{})
	copy(a.items[index+1:], a.items[index:])
	a.items[index] = item
	if len(a.items) > 1 && index == 0 {
		prefix := a.items[1].prefix
		if cut := strings.IndexAny(prefix, "\r\n"); cut >= 0 {
			first, rest := prefix[:cut], prefix[cut+1:]
			nl := "\n"
			if prefix[cut] == '\r' {
				nl = "\r"
				if cut+1 < len(prefix) && prefix[cut+1] == '\n' {
					nl, rest = "\r\n", prefix[cut+2:]
				}
			}
			last := ""
			if lines := rustLines(rest); len(lines) > 0 {
				last = lines[len(lines)-1]
			}
			a.items[0].prefix = first + nl + last
			a.items[1].prefix = nl + rest
		} else {
			a.items[0].prefix = prefix
		}
	}
	a.reformat()
	return index
}

// uvRemove removes item index the way uv remove does, moving its leading
// comments to the next item, then reformats the array.
func (a *teArray) uvRemove(index int) {
	if prefix := a.items[index].prefix; prefix != "" {
		if index+1 < len(a.items) {
			a.items[index+1].prefix = prefix + a.items[index+1].prefix
		} else {
			a.trailing = prefix + a.trailing
		}
	}
	a.items = append(a.items[:index], a.items[index+1:]...)
	a.reformat()
}

// rustLines is Rust's str::lines: split on \n, drop a \r before it, and
// no empty line after a final newline.
func rustLines(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, "\n")
	if parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	for i, p := range parts {
		parts[i] = strings.TrimSuffix(p, "\r")
	}
	return parts
}

type uvComment struct {
	text    string
	ownLine bool
	leading string
}

// uvFindComments is find_comments in uv's reformat_array_multiline.
func uvFindComments(s string) []uvComment {
	var out []uvComment
	prevEmpty, prevComment := false, false
	for _, line := range rustLines(s) {
		trimmed := strings.TrimSpace(line)
		if before, comment, ok := strings.Cut(line, "#"); ok {
			c := uvComment{text: "#" + strings.TrimRightFunc(comment, unicode.IsSpace)}
			if prevEmpty || prevComment {
				c.ownLine = true
			} else {
				c.leading = before[len(strings.TrimRightFunc(before, unicode.IsSpace)):]
			}
			prevEmpty, prevComment = trimmed == "", true
			out = append(out, c)
			continue
		}
		prevEmpty, prevComment = trimmed == "", false
	}
	return out
}

// reformat is uv's reformat_array_multiline.
func (a *teArray) reformat() {
	if !a.trailingComma && len(a.items) > 0 {
		last := &a.items[len(a.items)-1]
		if strings.Contains(last.suffix, "#") {
			a.trailing = last.suffix + a.trailing
			last.suffix = ""
		}
	}
	indent := ""
	if len(a.items) > 0 {
		if lines := rustLines(a.items[0].prefix); len(lines) > 0 {
			indent = lines[len(lines)-1]
		}
		if before, _, ok := strings.Cut(indent, "#"); ok {
			indent = before
		}
	}
	if indent == "" {
		indent = "    "
	}
	nlIndent := "\n" + indent
	for i := range a.items {
		it := &a.items[i]
		var b strings.Builder
		for _, c := range append(uvFindComments(it.prefix), uvFindComments(it.suffix)...) {
			if c.ownLine {
				b.WriteString(nlIndent)
			} else {
				b.WriteString(c.leading)
			}
			b.WriteString(c.text)
		}
		b.WriteString(nlIndent)
		it.prefix, it.suffix = b.String(), ""
	}
	var b strings.Builder
	for _, c := range uvFindComments(a.trailing) {
		if c.ownLine {
			b.WriteString(nlIndent)
		} else {
			b.WriteString(c.leading)
		}
		b.WriteString(c.text)
	}
	if b.Len() > 0 || len(a.items) > 0 {
		b.WriteByte('\n')
	}
	a.trailing = b.String()
	a.trailingComma = true
}

// --- tomlkit -------------------------------------------------------------

// tkGroup is one of tomlkit's array item groups: an indent, a value (or a
// placeholder for a comment line), a comma, and a comment.
type tkGroup struct {
	indent, comma, comment *string
	value                  *string // nil: none; "" with null set: a placeholder
	null                   bool
}

func (g *tkGroup) isWhitespace() bool { return g.value == nil && g.comment == nil }
func (g *tkGroup) hasValue() bool     { return g.value != nil && !g.null }
func (g *tkGroup) empty() bool {
	return g.indent == nil && g.value == nil && g.comma == nil && g.comment == nil
}

type tkArray struct{ groups []*tkGroup }

func sp(s string) *string { return &s }

func parseTKArray(raw string) (*tkArray, error) {
	toks, err := lexArray(raw)
	if err != nil {
		return nil, err
	}
	// tomlkit's flat elements: whitespace (a run with a newline stands
	// alone; a comma joins the whitespace before it), comments (with the
	// spaces before them on their line), and values.
	type elem struct {
		kind byte // 'w', 'c', 'v'
		text string
	}
	var elems []elem
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		switch t.kind {
		case 'w':
			if !strings.ContainsAny(t.text, "\r\n") && i+1 < len(toks) && toks[i+1].kind == 'c' {
				elems = append(elems, elem{'c', t.text + toks[i+1].text})
				i++
				continue
			}
			elems = append(elems, elem{'w', t.text})
		case 'c':
			elems = append(elems, elem{'c', t.text})
		case 'v':
			elems = append(elems, elem{'v', t.text})
		case ',':
			if n := len(elems); n > 0 && elems[n-1].kind == 'w' {
				elems[n-1].text += ","
			} else {
				elems = append(elems, elem{'w', ","})
			}
		}
	}
	var groups []*tkGroup
	this := &tkGroup{}
	startNew := false
	for _, e := range elems {
		switch e.kind {
		case 'w':
			if !strings.Contains(e.text, ",") || startNew {
				groups = append(groups, this)
				this = &tkGroup{indent: sp(e.text)}
				startNew = false
			} else {
				if this.value == nil {
					this.value, this.null = sp(""), true
				}
				this.comma = sp(e.text)
			}
		case 'c':
			if this.value == nil {
				this.value, this.null = sp(""), true
			}
			this.comment = sp(e.text)
			startNew = true
		case 'v':
			if this.value == nil {
				this.value = sp(e.text)
			} else {
				groups = append(groups, this)
				this = &tkGroup{value: sp(e.text)}
			}
		}
	}
	groups = append(groups, this)
	a := &tkArray{}
	for _, g := range groups {
		if !g.empty() {
			a.groups = append(a.groups, g)
		}
	}
	return a, nil
}

func (a *tkArray) render() string {
	var b strings.Builder
	b.WriteByte('[')
	for _, g := range a.groups {
		for _, p := range []*string{g.indent, g.value, g.comma, g.comment} {
			if p != nil {
				b.WriteString(*p)
			}
		}
	}
	b.WriteByte(']')
	return b.String()
}

// values lists the groups that hold a value, in order.
func (a *tkArray) values() []int {
	var out []int
	for i, g := range a.groups {
		if g.hasValue() {
			out = append(out, i)
		}
	}
	return out
}

// tkAppend is tomlkit's Array.insert at the end (Array.append).
func (a *tkArray) tkAppend(raw string) {
	idx := len(a.groups)
	defaultIndent := " "
	if idx >= 1 && a.groups[idx-1].isWhitespace() {
		idx--
		if ind := a.groups[idx].indent; ind != nil && strings.Contains(*ind, "\n") {
			defaultIndent = "\n    "
		}
	}
	var indent, comma *string
	if idx < len(a.groups) && !a.groups[idx].isWhitespace() {
		indent = a.groups[idx].indent
	}
	if idx > 0 {
		last := a.groups[idx-1]
		if indent == nil {
			indent = last.indent
		}
		if !last.null && strings.Contains(defaultIndent, "\n") {
			comma = last.comma
		}
		commaInIndent := indent != nil && strings.Contains(*indent, ",")
		if last.comma == nil && !last.null && !commaInIndent {
			last.comma = sp(",")
		}
	}
	if indent != nil && strings.Contains(*indent, ",") {
		comma = nil
	}
	if indent == nil && (idx > 0 || strings.Contains(defaultIndent, "\n")) {
		indent = sp(defaultIndent)
	}
	g := &tkGroup{value: sp(raw)}
	if indent != nil {
		g.indent = sp(*indent)
	}
	if comma != nil {
		g.comma = sp(*comma)
	}
	a.groups = append(a.groups, nil)
	copy(a.groups[idx+1:], a.groups[idx:])
	a.groups[idx] = g
}

// tkDelete is tomlkit's Array.__delitem__ for the value at index n.
func (a *tkArray) tkDelete(n int) {
	vals := a.values()
	idx := vals[n]
	rm := a.groups[idx]
	a.groups = append(a.groups[:idx], a.groups[idx+1:]...)
	if idx == 0 && len(a.groups) > 0 {
		if ind := a.groups[0].indent; ind != nil && !strings.Contains(*ind, "\n") {
			a.groups[0].indent = nil
		}
	}
	commaInIndent := rm.indent != nil && strings.Contains(*rm.indent, ",")
	commaInComma := rm.comma != nil && strings.Contains(*rm.comma, ",")
	switch {
	case commaInIndent && commaInComma:
		if idx < len(a.groups) {
			g := a.groups[idx]
			switch {
			case g.indent == nil:
				g.indent = sp(",")
			case !strings.Contains(*g.indent, ","):
				if nl := strings.Index(*g.indent, "\n"); nl >= 0 {
					g.indent = sp((*g.indent)[:nl+1] + "," + (*g.indent)[nl+1:])
				} else {
					g.indent = sp("," + *g.indent)
				}
			}
		}
	case !commaInIndent && !commaInComma:
		for _, g := range a.groups[idx:] {
			if g.indent != nil && strings.Contains(*g.indent, ",") {
				g.indent = sp(strings.Replace(*g.indent, ",", "", 1))
				break
			}
		}
	}
	if rm.indent != nil && strings.Contains(*rm.indent, "\n") && idx < len(a.groups) {
		if g := a.groups[idx]; g.indent == nil || !strings.Contains(*g.indent, "\n") {
			g.indent = rm.indent
		}
	}
	if len(a.groups) > 0 {
		if v := a.groups[len(a.groups)-1]; !v.isWhitespace() {
			v.comma = nil
		}
	}
}

// tkStrings lists the string values of the array, with their value index.
func (a *tkArray) strings() []string {
	var out []string
	for _, i := range a.values() {
		s, _ := decodeTOMLString(*a.groups[i].value)
		out = append(out, s)
	}
	return out
}
