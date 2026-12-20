package pnpmlock

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Kind is the type of a YAML value.
type Kind int

const (
	Null Kind = iota
	Str
	Bool
	Num
	Map
	Seq
)

// Node is a YAML value in the subset pnpm writes: mappings keep their
// key order, scalars their type (a number keeps its text).
type Node struct {
	Kind  Kind
	S     string // Str: the text; Num: the number as written; Bool: true or false
	Keys  []string
	Vals  []*Node
	Items []*Node
}

func NewMap() *Node         { return &Node{Kind: Map} }
func NewStr(s string) *Node { return &Node{Kind: Str, S: s} }
func NewBool(b bool) *Node {
	if b {
		return &Node{Kind: Bool, S: "true"}
	}
	return &Node{Kind: Bool, S: "false"}
}

// Get returns the value at key of a mapping, or nil.
func (n *Node) Get(key string) *Node {
	if n == nil || n.Kind != Map {
		return nil
	}
	for i, k := range n.Keys {
		if k == key {
			return n.Vals[i]
		}
	}
	return nil
}

// Path follows keys through nested mappings.
func (n *Node) Path(keys ...string) *Node {
	for _, k := range keys {
		n = n.Get(k)
	}
	return n
}

// Str returns the text of a string value at key, or "".
func (n *Node) Str(key string) string {
	if v := n.Get(key); v != nil && v.Kind == Str {
		return v.S
	}
	return ""
}

// Set sets key of a mapping, appending it when it is new.
func (n *Node) Set(key string, v *Node) {
	for i, k := range n.Keys {
		if k == key {
			n.Vals[i] = v
			return
		}
	}
	n.Keys = append(n.Keys, key)
	n.Vals = append(n.Vals, v)
}

// Delete removes key from a mapping.
func (n *Node) Delete(key string) {
	for i, k := range n.Keys {
		if k == key {
			n.Keys = append(n.Keys[:i:i], n.Keys[i+1:]...)
			n.Vals = append(n.Vals[:i:i], n.Vals[i+1:]...)
			return
		}
	}
}

// Len is the number of entries of a mapping or items of a sequence.
func (n *Node) Len() int {
	if n == nil {
		return 0
	}
	if n.Kind == Seq {
		return len(n.Items)
	}
	return len(n.Keys)
}

// Clone copies n deeply.
func (n *Node) Clone() *Node {
	if n == nil {
		return nil
	}
	c := &Node{Kind: n.Kind, S: n.S, Keys: append([]string(nil), n.Keys...)}
	for _, v := range n.Vals {
		c.Vals = append(c.Vals, v.Clone())
	}
	for _, v := range n.Items {
		c.Items = append(c.Items, v.Clone())
	}
	return c
}

// Equal reports whether a and b are the same value, key order included.
func Equal(a, b *Node) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.Kind != b.Kind || a.S != b.S || len(a.Keys) != len(b.Keys) || len(a.Items) != len(b.Items) {
		return false
	}
	for i := range a.Keys {
		if a.Keys[i] != b.Keys[i] || !Equal(a.Vals[i], b.Vals[i]) {
			return false
		}
	}
	for i := range a.Items {
		if !Equal(a.Items[i], b.Items[i]) {
			return false
		}
	}
	return true
}

// errSyntax reports YAML this parser does not read.
var errSyntax = errors.New("not YAML as pnpm writes it")

type line struct {
	no     int
	indent int
	text   string // without indent; "" for a blank line
}

// Parse reads a YAML document as pnpm writes its lockfile. What pnpm does
// not write (anchors, tags, comments, several documents, explicit keys)
// is an error.
func Parse(data []byte) (*Node, error) {
	text := string(data)
	if strings.Contains(text, "\r") {
		return nil, fmt.Errorf("%w: carriage returns", errSyntax)
	}
	var lines []line
	for i, raw := range strings.Split(text, "\n") {
		t := strings.TrimLeft(raw, " ")
		if strings.HasPrefix(t, "\t") {
			return nil, fmt.Errorf("%w: line %d is indented with a tab", errSyntax, i+1)
		}
		lines = append(lines, line{no: i + 1, indent: len(raw) - len(t), text: t})
	}
	p := &parser{lines: lines}
	p.skipBlank()
	if p.i < len(p.lines) && (p.lines[p.i].text == "---" || strings.HasPrefix(p.lines[p.i].text, "--- ")) {
		return nil, fmt.Errorf("%w: a document marker", errSyntax)
	}
	n, err := p.block(-1)
	if err != nil {
		return nil, err
	}
	p.skipBlank()
	if p.i < len(p.lines) {
		return nil, fmt.Errorf("%w: line %d", errSyntax, p.lines[p.i].no)
	}
	if n == nil {
		n = NewMap()
	}
	return n, nil
}

type parser struct {
	lines []line
	i     int
}

func (p *parser) skipBlank() {
	for p.i < len(p.lines) && p.lines[p.i].text == "" {
		p.i++
	}
}

// block parses the block collection starting at the next line indented
// deeper than parent, or nil when there is none.
func (p *parser) block(parent int) (*Node, error) {
	p.skipBlank()
	if p.i >= len(p.lines) || p.lines[p.i].indent <= parent {
		return nil, nil
	}
	ind := p.lines[p.i].indent
	if isSeqLine(p.lines[p.i].text) {
		return p.seq(ind)
	}
	return p.mapping(ind)
}

func isSeqLine(t string) bool { return t == "-" || strings.HasPrefix(t, "- ") }

func (p *parser) seq(ind int) (*Node, error) {
	n := &Node{Kind: Seq}
	for {
		p.skipBlank()
		if p.i >= len(p.lines) || p.lines[p.i].indent != ind || !isSeqLine(p.lines[p.i].text) {
			return n, nil
		}
		l := p.lines[p.i]
		rest := strings.TrimPrefix(strings.TrimPrefix(l.text, "-"), " ")
		if rest == "" || strings.HasPrefix(rest, "- ") || isKeyLine(rest) {
			return nil, fmt.Errorf("%w: line %d has a nested sequence item", errSyntax, l.no)
		}
		p.i++
		v, err := p.value(rest, l, ind)
		if err != nil {
			return nil, err
		}
		n.Items = append(n.Items, v)
	}
}

// isKeyLine reports whether t starts a "key: value" pair.
func isKeyLine(t string) bool {
	_, _, ok, _ := splitKey(t)
	return ok
}

func (p *parser) mapping(ind int) (*Node, error) {
	n := NewMap()
	for {
		p.skipBlank()
		if p.i >= len(p.lines) || p.lines[p.i].indent != ind {
			if p.i < len(p.lines) && p.lines[p.i].indent > ind {
				return nil, fmt.Errorf("%w: line %d is indented too far", errSyntax, p.lines[p.i].no)
			}
			return n, nil
		}
		l := p.lines[p.i]
		if isSeqLine(l.text) {
			return nil, fmt.Errorf("%w: line %d", errSyntax, l.no)
		}
		key, rest, ok, err := splitKey(l.text)
		if err != nil || !ok {
			return nil, fmt.Errorf("%w: line %d", errSyntax, l.no)
		}
		if n.Get(key) != nil {
			return nil, fmt.Errorf("%w: line %d repeats key %q", errSyntax, l.no, key)
		}
		p.i++
		var v *Node
		if rest == "" {
			v, err = p.block(ind)
			if err != nil {
				return nil, err
			}
			if v == nil {
				// A sequence may sit at its key's own indent.
				p.skipBlank()
				if p.i < len(p.lines) && p.lines[p.i].indent == ind && isSeqLine(p.lines[p.i].text) {
					return nil, fmt.Errorf("%w: line %d has an unindented sequence", errSyntax, p.lines[p.i].no)
				}
				v = &Node{Kind: Null}
			}
		} else {
			v, err = p.value(rest, l, ind)
			if err != nil {
				return nil, err
			}
		}
		n.Keys = append(n.Keys, key)
		n.Vals = append(n.Vals, v)
	}
}

// value parses the inline value text on line l, whose block sits at ind:
// a flow collection, a quoted or plain scalar, or a literal block.
func (p *parser) value(text string, l line, ind int) (*Node, error) {
	switch text[0] {
	case '{', '[':
		f := &flow{s: text}
		v, err := f.value()
		if err != nil {
			return nil, fmt.Errorf("%w: line %d: %v", errSyntax, l.no, err)
		}
		f.space()
		if f.i != len(f.s) {
			return nil, fmt.Errorf("%w: line %d", errSyntax, l.no)
		}
		return v, nil
	case '|':
		return p.literal(text, l, ind)
	case '>', '&', '*', '!', '%', '@', '`', '#', '?':
		return nil, fmt.Errorf("%w: line %d", errSyntax, l.no)
	case '\'', '"':
		s, n, err := quoted(text)
		if err != nil || n != len(text) {
			return nil, fmt.Errorf("%w: line %d", errSyntax, l.no)
		}
		return NewStr(s), nil
	}
	if strings.Contains(text, " #") || strings.Contains(text, ": ") || strings.HasSuffix(text, ":") {
		return nil, fmt.Errorf("%w: line %d", errSyntax, l.no)
	}
	// A plain scalar that continues on the next line is not written by pnpm.
	if p.i < len(p.lines) && p.lines[p.i].text != "" && p.lines[p.i].indent > ind {
		return nil, fmt.Errorf("%w: line %d continues", errSyntax, l.no)
	}
	return plain(text), nil
}

// plain types a plain scalar as YAML's core schema does.
func plain(text string) *Node {
	switch {
	case nullValues[text]:
		return &Node{Kind: Null}
	case text == "true" || text == "True" || text == "TRUE":
		return &Node{Kind: Bool, S: "true"}
	case text == "false" || text == "False" || text == "FALSE":
		return &Node{Kind: Bool, S: "false"}
	case intPattern.MatchString(text) || floatPattern.MatchString(text):
		return &Node{Kind: Num, S: text}
	}
	return NewStr(text)
}

func (p *parser) literal(header string, l line, ind int) (*Node, error) {
	chomp := byte(0)
	h := header[1:]
	if h != "" && (h[0] == '-' || h[0] == '+') {
		chomp, h = h[0], h[1:]
	}
	explicit := 0
	if h != "" && h[0] >= '1' && h[0] <= '9' {
		explicit, h = int(h[0]-'0'), h[1:]
	}
	if h != "" {
		return nil, fmt.Errorf("%w: line %d", errSyntax, l.no)
	}
	// The content is indented deeper than ind; its indent is that of the
	// first non-blank line, or ind+explicit.
	start := p.i
	contentIndent := -1
	if explicit > 0 {
		contentIndent = ind + explicit
		if ind < 0 {
			contentIndent = explicit
		}
	}
	var body []string
	for p.i < len(p.lines) {
		ln := p.lines[p.i]
		if ln.text == "" {
			body = append(body, "")
			p.i++
			continue
		}
		if contentIndent < 0 {
			if ln.indent <= ind {
				break
			}
			contentIndent = ln.indent
		}
		if ln.indent < contentIndent {
			break
		}
		body = append(body, strings.Repeat(" ", ln.indent-contentIndent)+ln.text)
		p.i++
	}
	_ = start
	// Trailing blank lines belong to the chomping.
	trail := 0
	for len(body) > 0 && body[len(body)-1] == "" {
		body = body[:len(body)-1]
		trail++
	}
	if trail > 0 {
		// Blank lines after the block belong to the document, not to it,
		// unless kept with +.
		if chomp != '+' {
			p.i -= trail
		}
	}
	s := strings.Join(body, "\n")
	switch chomp {
	case '-':
	case '+':
		s += "\n" + strings.Repeat("\n", trail)
	default:
		if len(body) > 0 {
			s += "\n"
		}
	}
	return NewStr(s), nil
}

// splitKey splits "key: value" or "key:", where key may be quoted.
func splitKey(t string) (key, rest string, ok bool, err error) {
	if t == "" {
		return "", "", false, nil
	}
	if t[0] == '\'' || t[0] == '"' {
		s, n, err := quoted(t)
		if err != nil {
			return "", "", false, err
		}
		after := t[n:]
		switch {
		case after == ":":
			return s, "", true, nil
		case strings.HasPrefix(after, ": "):
			return s, strings.TrimLeft(after[2:], " "), true, nil
		}
		return "", "", false, nil
	}
	if t[0] == '?' && (len(t) == 1 || t[1] == ' ') {
		return "", "", false, errSyntax
	}
	if i := strings.Index(t, ": "); i >= 0 {
		return t[:i], strings.TrimLeft(t[i+2:], " "), true, nil
	}
	if strings.HasSuffix(t, ":") {
		return t[:len(t)-1], "", true, nil
	}
	return "", "", false, nil
}

// quoted reads a quoted scalar at the start of s and how many bytes it
// takes.
func quoted(s string) (string, int, error) {
	q := s[0]
	var b strings.Builder
	for i := 1; i < len(s); i++ {
		c := s[i]
		if q == '\'' {
			if c == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					b.WriteByte('\'')
					i++
					continue
				}
				return b.String(), i + 1, nil
			}
			b.WriteByte(c)
			continue
		}
		switch c {
		case '"':
			return b.String(), i + 1, nil
		case '\\':
			if i+1 >= len(s) {
				return "", 0, errSyntax
			}
			i++
			e := s[i]
			if r, ok := unescapes[e]; ok {
				b.WriteString(r)
				continue
			}
			width := map[byte]int{'x': 2, 'u': 4, 'U': 8}[e]
			if width == 0 || i+width >= len(s) {
				return "", 0, errSyntax
			}
			code, err := strconv.ParseUint(s[i+1:i+1+width], 16, 32)
			if err != nil {
				return "", 0, errSyntax
			}
			b.WriteRune(rune(code))
			i += width
		default:
			b.WriteByte(c)
		}
	}
	return "", 0, errSyntax
}

var unescapes = map[byte]string{
	'0': "\x00", 'a': "\a", 'b': "\b", 't': "\t", 'n': "\n", 'v': "\v", 'f': "\f", 'r': "\r", 'e': "\x1b",
	'"': `"`, '\\': `\`, '/': "/", ' ': " ", 'N': "\u0085", '_': "\u00a0", 'L': "\u2028", 'P': "\u2029",
}

// flow parses a one-line flow collection.
type flow struct {
	s string
	i int
}

func (f *flow) space() {
	for f.i < len(f.s) && f.s[f.i] == ' ' {
		f.i++
	}
}

func (f *flow) value() (*Node, error) {
	f.space()
	if f.i >= len(f.s) {
		return nil, errSyntax
	}
	switch f.s[f.i] {
	case '{':
		f.i++
		n := NewMap()
		f.space()
		if f.i < len(f.s) && f.s[f.i] == '}' {
			f.i++
			return n, nil
		}
		for {
			f.space()
			key, err := f.scalar(true)
			if err != nil || key.Kind == Null && key.S == "" && false {
				return nil, errSyntax
			}
			f.space()
			if f.i >= len(f.s) || f.s[f.i] != ':' {
				return nil, errSyntax
			}
			f.i++
			v, err := f.value()
			if err != nil {
				return nil, err
			}
			k := key.S
			if key.Kind == Null {
				k = "null"
			}
			n.Keys = append(n.Keys, k)
			n.Vals = append(n.Vals, v)
			f.space()
			if f.i >= len(f.s) {
				return nil, errSyntax
			}
			if f.s[f.i] == '}' {
				f.i++
				return n, nil
			}
			if f.s[f.i] != ',' {
				return nil, errSyntax
			}
			f.i++
		}
	case '[':
		f.i++
		n := &Node{Kind: Seq}
		f.space()
		if f.i < len(f.s) && f.s[f.i] == ']' {
			f.i++
			return n, nil
		}
		for {
			v, err := f.value()
			if err != nil {
				return nil, err
			}
			n.Items = append(n.Items, v)
			f.space()
			if f.i >= len(f.s) {
				return nil, errSyntax
			}
			if f.s[f.i] == ']' {
				f.i++
				return n, nil
			}
			if f.s[f.i] != ',' {
				return nil, errSyntax
			}
			f.i++
		}
	}
	return f.scalar(false)
}

// scalar reads a quoted or plain scalar inside a flow collection; a key
// ends at ": ", a value at a comma or closing bracket.
func (f *flow) scalar(key bool) (*Node, error) {
	if f.s[f.i] == '\'' || f.s[f.i] == '"' {
		s, n, err := quoted(f.s[f.i:])
		if err != nil {
			return nil, err
		}
		f.i += n
		return NewStr(s), nil
	}
	start := f.i
	for f.i < len(f.s) {
		c := f.s[f.i]
		if c == ',' || c == '}' || c == ']' || c == '{' || c == '[' {
			break
		}
		if c == ':' && (f.i+1 == len(f.s) || f.s[f.i+1] == ' ' || key) {
			break
		}
		f.i++
	}
	text := strings.TrimRight(f.s[start:f.i], " ")
	if text == "" {
		return nil, errSyntax
	}
	return plain(text), nil
}

// The implicit types of YAML's core schema, as pnpm's writer tests a
// string against them before writing it unquoted.
var (
	intPattern       = regexp.MustCompile(`^[-+]?(?:0b[01]+|0o[0-7]+|0x[\dA-Fa-f]+|\d+)$`)
	floatPattern     = regexp.MustCompile(`^(?:[-+]?\d+(?:\.\d*)?(?:[eE][-+]?\d+)?|[-+]?\.\d+(?:[eE][-+]?\d+)?|[-+]?\.(?:inf|Inf|INF)|\.(?:nan|NaN|NAN))$`)
	datePattern      = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	timestampPattern = regexp.MustCompile(`^\d{4}-\d{1,2}-\d{1,2}(?:[Tt]|[ \t]+)\d{1,2}:\d{2}:\d{2}(?:\.\d*)?(?:[ \t]*(?:Z|[-+]\d{1,2}(?::\d{2})?))?$`)
	nullValues       = map[string]bool{"~": true, "null": true, "Null": true, "NULL": true}
	boolValues       = map[string]bool{"true": true, "True": true, "TRUE": true, "false": true, "False": true, "FALSE": true}
)

func ambiguous(s string) bool {
	return nullValues[s] || boolValues[s] || intPattern.MatchString(s) || floatPattern.MatchString(s) ||
		datePattern.MatchString(s) || timestampPattern.MatchString(s) || s == "<<"
}

// The writer: pnpm's lockfile layout over a YAML dump with a two-space
// indent, no line folding, and single quotes where a plain scalar would
// not read back as the same string.

const indent = "  "

var (
	inlineKeys     = map[string]bool{"cpu": true, "engines": true, "os": true, "libc": true}
	spacedSections = map[string]bool{"importers": true, "packages": true, "snapshots": true}
)

// errUnwritable reports a value the writer does not write as pnpm would
// (a string that needs double quotes).
var errUnwritable = errors.New("a value pnpm's writer escapes")

// Write writes a lockfile as pnpm lays it out. Its keys must already be
// in pnpm's order (Sort).
func Write(lf *Node) ([]byte, error) {
	w := &writer{}
	s := w.mapping(lf, "\n\n")
	if w.err != nil {
		return nil, w.err
	}
	return []byte(s + "\n"), nil
}

type writer struct{ err error }

func (w *writer) mapping(m *Node, sep string) string {
	chunks := w.chunks(m, sep == "\n")
	if len(chunks) == 0 {
		return "{}"
	}
	if sep == "\n" {
		return strings.Join(chunks, "\n")
	}
	out := chunks[0]
	for i := 1; i < len(chunks); i++ {
		if strings.HasSuffix(chunks[i-1], "\n") {
			out += "\n"
		} else {
			out += "\n\n"
		}
		out += chunks[i]
	}
	return out
}

func (w *writer) chunks(m *Node, batch bool) []string {
	var chunks []string
	ordinary := NewMap()
	flush := func() {
		if len(ordinary.Keys) > 0 {
			chunks = append(chunks, strings.TrimSuffix(w.dump(ordinary, -1), "\n"))
			ordinary = NewMap()
		}
	}
	for i, k := range m.Keys {
		v := m.Vals[i]
		custom := customLayout(k, v)
		if !custom && batch {
			ordinary.Keys = append(ordinary.Keys, k)
			ordinary.Vals = append(ordinary.Vals, v)
			continue
		}
		flush()
		if custom {
			chunks = append(chunks, w.custom(k, v))
		} else {
			chunks = append(chunks, strings.TrimSuffix(w.dump(&Node{Kind: Map, Keys: []string{k}, Vals: []*Node{v}}, -1), "\n"))
		}
	}
	flush()
	return chunks
}

func (w *writer) custom(k string, v *Node) string {
	if flowStyle(k, v) {
		return strings.TrimSuffix(w.dump(&Node{Kind: Map, Keys: []string{k}, Vals: []*Node{v}}, 1), "\n")
	}
	key := strings.TrimSuffix(w.dump(&Node{Kind: Map, Keys: []string{k}, Vals: []*Node{{Kind: Null}}}, -1), " null\n")
	return w.blockEntry(k, key, v)
}

func customLayout(k string, v *Node) bool {
	switch v.Kind {
	case Seq:
		if len(v.Items) == 0 {
			return false
		}
		if inlineKeys[k] {
			return true
		}
		for _, item := range v.Items {
			if nestedLayout(item) {
				return true
			}
		}
		return false
	case Map:
		if len(v.Keys) == 0 {
			return false
		}
		if spacedSections[k] || flowStyle(k, v) {
			return true
		}
		for i, k2 := range v.Keys {
			if customLayout(k2, v.Vals[i]) {
				return true
			}
		}
	}
	return false
}

func nestedLayout(v *Node) bool {
	switch v.Kind {
	case Seq:
		for _, item := range v.Items {
			if nestedLayout(item) {
				return true
			}
		}
	case Map:
		for i, k := range v.Keys {
			if customLayout(k, v.Vals[i]) {
				return true
			}
		}
	}
	return false
}

func flowStyle(k string, v *Node) bool {
	if inlineKeys[k] {
		return true
	}
	if k != "resolution" || v.Kind == Seq {
		return false
	}
	t := v.Str("type")
	return t != "variations" && t != "binary"
}

func (w *writer) blockEntry(k, key string, v *Node) string {
	mapping := v.Kind != Seq
	sep := "\n"
	if mapping && spacedSections[k] {
		sep = "\n\n"
	}
	var coll string
	if mapping {
		coll = w.mapping(v, sep)
	} else {
		coll = w.sequence(v)
	}
	if coll == "{}" || strings.HasPrefix(key, "? ") {
		return key + " " + continuation(coll)
	}
	return key + sep + indent + continuation(coll)
}

func (w *writer) sequence(s *Node) string {
	parts := make([]string, len(s.Items))
	for i, item := range s.Items {
		if !nestedLayout(item) {
			parts[i] = strings.TrimSuffix(w.dump(&Node{Kind: Seq, Items: []*Node{item}}, -1), "\n")
			continue
		}
		var coll string
		if item.Kind == Seq {
			coll = w.sequence(item)
		} else {
			coll = w.mapping(item, "\n")
		}
		parts[i] = "- " + continuation(coll)
	}
	return strings.Join(parts, "\n")
}

// continuation indents every line after the first that is not blank.
func continuation(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		b.WriteByte(s[i])
		if s[i] == '\n' && i+1 < len(s) && s[i+1] != '\n' {
			b.WriteString(indent)
		}
	}
	return b.String()
}

// dump is a YAML dump of v with flow collections from flowLevel on (-1:
// none), ending in a newline.
func (w *writer) dump(v *Node, flowLevel int) string {
	return w.node(v, flowLevel, 0, true, true, false) + "\n"
}

func (w *writer) node(v *Node, flowLevel, level int, block, compact, isKey bool) string {
	switch v.Kind {
	case Null:
		return "null"
	case Bool, Num:
		return v.S
	case Str:
		return w.scalar(v.S, level, isKey || flowLevel > -1 && level >= flowLevel, block)
	}
	isBlock := block && (flowLevel < 0 || flowLevel > level)
	if v.Kind == Seq {
		if isBlock && len(v.Items) > 0 {
			out := ""
			for _, item := range v.Items {
				r := w.node(item, flowLevel, level+1, true, true, false)
				if !compact || out != "" {
					out += nextLine(level)
				}
				if strings.HasPrefix(r, "\n") {
					out += "-"
				} else {
					out += "- "
				}
				out += r
			}
			return out
		}
		items := make([]string, len(v.Items))
		for i, item := range v.Items {
			items[i] = w.node(item, flowLevel, level, false, false, false)
		}
		return "[" + strings.Join(items, ", ") + "]"
	}
	if isBlock && len(v.Keys) > 0 {
		out := ""
		for i, k := range v.Keys {
			key := w.scalar(k, level+1, true, true)
			explicit := len(key) > 1024
			val := w.node(v.Vals[i], flowLevel, level+1, true, explicit, false)
			if !compact || out != "" {
				out += nextLine(level)
			}
			if explicit {
				out += "? " + key + nextLine(level)
			} else {
				out += key
			}
			if strings.HasPrefix(val, "\n") {
				out += ":"
			} else {
				out += ": "
			}
			out += val
		}
		return out
	}
	pairs := make([]string, len(v.Keys))
	for i, k := range v.Keys {
		key := w.scalar(k, level, flowLevel > -1 && level >= flowLevel, false)
		marker := ""
		if len(key) > 1024 {
			marker = "? "
		}
		pairs[i] = marker + key + ": " + w.node(v.Vals[i], flowLevel, level, false, false, false)
	}
	return "{" + strings.Join(pairs, ", ") + "}"
}

func nextLine(level int) string { return "\n" + strings.Repeat(" ", 2*level) }

// scalar writes a string: plain when it reads back as the same string,
// else single-quoted, or a literal block when it spans lines.
func (w *writer) scalar(s string, level int, singleLine, inBlock bool) string {
	if s == "" {
		return "''"
	}
	first, _ := utf8.DecodeRuneInString(s)
	plainOK := plainSafeFirst(first) && plainSafeLast(rune(s[len(s)-1]))
	lineBreak := false
	prev := rune(-1)
	for _, c := range s {
		if c == '\n' && !singleLine {
			lineBreak = true
		} else if !printable(c) {
			if w.err == nil {
				w.err = errUnwritable
			}
			return "''"
		}
		plainOK = plainOK && plainSafe(c, prev, inBlock)
		prev = c
	}
	if lineBreak {
		return "|" + blockHeader(s) + strings.TrimSuffix(indentLines(s, 2*max(1, level)), "\n")
	}
	if plainOK && !ambiguous(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func blockHeader(s string) string {
	h := ""
	if strings.HasPrefix(strings.TrimLeft(s, "\n"), " ") {
		h = "2"
	}
	clip := strings.HasSuffix(s, "\n")
	keep := clip && (strings.HasSuffix(s, "\n\n") || s == "\n")
	switch {
	case keep:
		h += "+"
	case !clip:
		h += "-"
	}
	return h + "\n"
}

func indentLines(s string, n int) string {
	pad := strings.Repeat(" ", n)
	var b strings.Builder
	for _, ln := range strings.SplitAfter(s, "\n") {
		if ln != "" && ln != "\n" {
			b.WriteString(pad)
		}
		b.WriteString(ln)
	}
	return b.String()
}

func printable(c rune) bool {
	return c >= 32 && c <= 126 || c >= 161 && c <= 0xD7FF && c != 0x2028 && c != 0x2029 ||
		c >= 0xE000 && c <= 0xFFFD && c != 0xFEFF || c >= 0x10000 && c <= 0x10FFFF
}

func whitespace(c rune) bool { return c == ' ' || c == '\t' }

func nsCharOrWhitespace(c rune) bool {
	return c >= 0 && printable(c) && c != 0xFEFF && c != '\r' && c != '\n'
}

func nsChar(c rune) bool { return nsCharOrWhitespace(c) && !whitespace(c) }

func plainSafeFirst(c rune) bool {
	return printable(c) && c != 0xFEFF && !whitespace(c) && !strings.ContainsRune("-?:,[]{}#&*!|=>'\"%@`", c)
}

func plainSafeLast(c rune) bool { return !whitespace(c) && c != ':' }

func plainSafe(c, prev rune, inBlock bool) bool {
	if c == '#' {
		return nsChar(prev)
	}
	if prev == ':' {
		return nsChar(c)
	}
	return nsCharOrWhitespace(c) && (inBlock || !strings.ContainsRune(",[]{}", c))
}

// KeyList is a mapping's keys; nil for nil.
func (n *Node) KeyList() []string {
	if n == nil {
		return nil
	}
	return n.Keys
}
