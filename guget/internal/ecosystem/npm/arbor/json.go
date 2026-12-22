// Package arbor writes package-lock.json as npm does: it loads the lockfile
// into npm's node_modules tree, resolves what the manifests no longer match
// (or what an update names) the way npm's Arborist builds its ideal tree,
// and writes the tree back in npm's own format. It asks a Registry for
// package documents and runs no npm.
package arbor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Object is a JSON object that keeps its keys in the order they were read.
// Values are nil, bool, json.Number, string, []any, or *Object.
type Object struct {
	keys []string
	vals []any // vals[i] is keys[i]'s
	// index maps each key to its place once the object is large enough
	// for a search of keys to cost more.
	index map[string]int
}

// indexAbove is the number of keys past which an Object keeps an index.
const indexAbove = 8

// NewObject is an empty Object.
func NewObject() *Object { return &Object{} }

// find is key's place, or -1.
func (o *Object) find(key string) int {
	if o.index != nil {
		if i, ok := o.index[key]; ok {
			return i
		}
		return -1
	}
	for i, k := range o.keys {
		if k == key {
			return i
		}
	}
	return -1
}

// Get returns key's value, or nil.
func (o *Object) Get(key string) any {
	if o == nil {
		return nil
	}
	if i := o.find(key); i >= 0 {
		return o.vals[i]
	}
	return nil
}

// Has reports whether o has key.
func (o *Object) Has(key string) bool {
	if o == nil {
		return false
	}
	return o.find(key) >= 0
}

// Set sets key, keeping its place when o has it already.
func (o *Object) Set(key string, v any) {
	if i := o.find(key); i >= 0 {
		o.vals[i] = v
		return
	}
	o.keys = append(o.keys, key)
	o.vals = append(o.vals, v)
	switch {
	case o.index != nil:
		o.index[key] = len(o.keys) - 1
	case len(o.keys) > indexAbove:
		o.reindex()
	}
}

func (o *Object) reindex() {
	o.index = make(map[string]int, len(o.keys))
	for i, k := range o.keys {
		o.index[k] = i
	}
}

// Delete removes key.
func (o *Object) Delete(key string) {
	i := o.find(key)
	if i < 0 {
		return
	}
	o.keys = slices.Delete(o.keys, i, i+1)
	o.vals = slices.Delete(o.vals, i, i+1)
	if o.index != nil {
		delete(o.index, key)
		for j := i; j < len(o.keys); j++ {
			o.index[o.keys[j]] = j
		}
	}
}

// Keys are o's keys in order.
func (o *Object) Keys() []string {
	if o == nil {
		return nil
	}
	return o.keys
}

// Len is the number of keys.
func (o *Object) Len() int {
	if o == nil {
		return 0
	}
	return len(o.keys)
}

// String returns key's value when it is a string.
func (o *Object) String(key string) string {
	s, _ := o.Get(key).(string)
	return s
}

// Bool returns key's value when it is true.
func (o *Object) Bool(key string) bool {
	b, _ := o.Get(key).(bool)
	return b
}

// Obj returns key's value when it is an object.
func (o *Object) Obj(key string) *Object {
	v, _ := o.Get(key).(*Object)
	return v
}

// Strings returns key's value as a map of strings, when it is an object;
// values that are not strings are left out.
func (o *Object) Strings(key string) (keys []string, vals map[string]string) {
	obj := o.Obj(key)
	if obj == nil {
		return nil, nil
	}
	vals = map[string]string{}
	for i, k := range obj.keys {
		if s, ok := obj.vals[i].(string); ok {
			keys = append(keys, k)
			vals[k] = s
		}
	}
	return keys, vals
}

// Clone is a deep copy of o.
func (o *Object) Clone() *Object {
	if o == nil {
		return nil
	}
	c := &Object{keys: slices.Clone(o.keys), vals: make([]any, len(o.vals))}
	for i, v := range o.vals {
		c.vals[i] = cloneValue(v)
	}
	if o.index != nil {
		c.index = maps.Clone(o.index)
	}
	return c
}

func cloneValue(v any) any {
	switch v := v.(type) {
	case *Object:
		return v.Clone()
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = cloneValue(x)
		}
		return out
	}
	return v
}

// Parse reads one JSON value, keeping object key order. A repeated key
// takes the last value at the place of the first, as JSON.parse does.
func Parse(data []byte) (any, error) {
	if json.Valid(data) {
		p := &parser{data: data}
		p.space()
		return p.value(), nil
	}
	return parseTokens(data)
}

// parseTokens is Parse with json.Decoder's tokens, which also words the
// errors.
func parseTokens(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := parseValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("unexpected data after the JSON value")
	}
	return v, nil
}

// ParseObject is Parse for a document that must be an object.
func ParseObject(data []byte) (*Object, error) {
	v, err := Parse(data)
	if err != nil {
		return nil, err
	}
	o, ok := v.(*Object)
	if !ok {
		return nil, fmt.Errorf("not a JSON object")
	}
	return o, nil
}

func parseValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			o := NewObject()
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				key, _ := kt.(string)
				v, err := parseValue(dec)
				if err != nil {
					return nil, err
				}
				o.Set(key, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return o, nil
		case '[':
			out := []any{}
			for dec.More() {
				v, err := parseValue(dec)
				if err != nil {
					return nil, err
				}
				out = append(out, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return out, nil
		}
		return nil, fmt.Errorf("unexpected %v", t)
	default:
		return t, nil
	}
}

// Format is how a JSON file is laid out: the indent of one level and the
// line ending. npm writes package-lock.json in the layout of package.json.
type Format struct {
	Indent  string
	Newline string
}

// DetectFormat reads the layout of a JSON file as npm does
// (json-parse-even-better-errors): the line ending and the indent of the
// line after the opening brace. A file on one line gets npm's default of
// two spaces.
func DetectFormat(data []byte) Format {
	f := Format{Indent: "  ", Newline: "\n"}
	s := string(data)
	s = strings.TrimLeft(s, " \t\r\n\ufeff")
	if !strings.HasPrefix(s, "{") && !strings.HasPrefix(s, "[") {
		return f
	}
	s = s[1:]
	switch {
	case strings.HasPrefix(s, "\r\n"):
		f.Newline, s = "\r\n", s[2:]
	case strings.HasPrefix(s, "\n"):
		s = s[1:]
	default:
		return f
	}
	end := strings.IndexFunc(s, func(r rune) bool { return r != ' ' && r != '\t' })
	if end > 0 {
		f.Indent = s[:end]
	}
	return f
}

// isObj is json-stringify-nice's test: an object that is not an array.
func isObj(v any) bool {
	_, ok := v.(*Object)
	return ok
}

// Stringify writes v as npm writes its lockfile (json-stringify-nice under
// JSON.stringify): in every object, values that are not objects come
// first, then objects; within each group the keys in pref come first in
// that order, and the rest follow in localeCompare order. It ends with a
// newline.
func Stringify(v any, pref []string, f Format) []byte {
	var b strings.Builder
	writeValue(&b, v, pref, f, "")
	b.WriteString("\n")
	out := b.String()
	if f.Newline != "\n" {
		out = strings.ReplaceAll(out, "\n", f.Newline)
	}
	return []byte(out)
}

// SortedKeys are o's keys in json-stringify-nice's order.
func SortedKeys(o *Object, pref []string) []string {
	keys := slices.Clone(o.keys)
	rank := func(k string) int {
		if i := slices.Index(pref, k); i >= 0 {
			return i
		}
		return -1
	}
	slices.SortStableFunc(keys, func(a, b string) int {
		ao, bo := isObj(o.Get(a)), isObj(o.Get(b))
		if ao != bo {
			if ao {
				return 1
			}
			return -1
		}
		ra, rb := rank(a), rank(b)
		switch {
		case ra >= 0 && rb < 0:
			return -1
		case rb >= 0 && ra < 0:
			return 1
		case ra >= 0 && rb >= 0:
			return ra - rb
		}
		return LocaleCompare(a, b)
	})
	return keys
}

func writeValue(b *strings.Builder, v any, pref []string, f Format, indent string) {
	switch v := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		b.WriteString(strconv.FormatBool(v))
	case json.Number:
		b.WriteString(jsNumber(v))
	case string:
		writeString(b, v)
	case []any:
		if len(v) == 0 {
			b.WriteString("[]")
			return
		}
		inner := indent + f.Indent
		b.WriteString("[")
		for i, x := range v {
			if i > 0 {
				b.WriteString(",")
			}
			b.WriteString("\n" + inner)
			writeValue(b, x, pref, f, inner)
		}
		b.WriteString("\n" + indent + "]")
	case *Object:
		if v.Len() == 0 {
			b.WriteString("{}")
			return
		}
		inner := indent + f.Indent
		b.WriteString("{")
		for i, k := range SortedKeys(v, pref) {
			if i > 0 {
				b.WriteString(",")
			}
			b.WriteString("\n" + inner)
			writeString(b, k)
			b.WriteString(": ")
			writeValue(b, v.Get(k), pref, f, inner)
		}
		b.WriteString("\n" + indent + "}")
	default:
		panic(fmt.Sprintf("arbor: cannot write %T", v))
	}
}

// jsNumber is a number as JSON.stringify writes it after JSON.parse read
// it: integers as they are, others through a float64.
func jsNumber(n json.Number) string {
	s := string(n)
	if _, err := strconv.ParseInt(s, 10, 54); err == nil {
		return s
	}
	f, err := n.Float64()
	if err != nil {
		return s
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

// writeString is JSON.stringify's quoting: only the quote, the backslash,
// and control characters are escaped.
func writeString(b *strings.Builder, s string) {
	b.WriteByte('"')
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\b':
			b.WriteString(`\b`)
		case r == '\f':
			b.WriteString(`\f`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20:
			fmt.Fprintf(b, `\u%04x`, r)
		default:
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	b.WriteByte('"')
}

// asciiOrder is the order localeCompare(_, 'en') puts the printable ASCII
// characters in at the first level (ICU's root collation), case aside.
const asciiOrder = " _-,;:!?.'\"()[]{}@*/\\&#%`^+<=>|~$0123456789abcdefghijklmnopqrstuvwxyz"

var primary = func() (w [128]int) {
	for i, c := range asciiOrder {
		w[c] = i + 1
	}
	for c := 'A'; c <= 'Z'; c++ {
		w[c] = w[c+'a'-'A']
	}
	return w
}()

func weight(r rune) int {
	if r < 128 && primary[r] != 0 {
		return primary[r]
	}
	return 1000 + int(r)
}

// LocaleCompare is String.prototype.localeCompare(b, 'en') for the
// characters package names and lockfile paths use: ICU's root order at
// the first level, then lower case before upper case. Characters outside
// printable ASCII sort after it by code point.
func LocaleCompare(a, b string) int {
	if a == b {
		return 0
	}
	i, j, n := 0, 0, 0
	for ; i < len(a) && j < len(b); n++ {
		ra, wa := nextRune(a, i)
		rb, wb := nextRune(b, j)
		if x, y := weight(ra), weight(rb); x != y {
			return x - y
		}
		i, j = i+wa, j+wb
	}
	if na, nb := n+utf8.RuneCountInString(a[i:]), n+utf8.RuneCountInString(b[j:]); na != nb {
		return na - nb
	}
	for i, j = 0, 0; i < len(a); {
		ra, wa := nextRune(a, i)
		rb, wb := nextRune(b, j)
		ua, ub := ra >= 'A' && ra <= 'Z', rb >= 'A' && rb <= 'Z'
		if ua != ub {
			if ua {
				return 1
			}
			return -1
		}
		i, j = i+wa, j+wb
	}
	return strings.Compare(a, b)
}

// nextRune is the rune at s[i:] and its width, as []rune(s) reads it.
func nextRune(s string, i int) (rune, int) {
	if c := s[i]; c < utf8.RuneSelf {
		return rune(c), 1
	}
	return utf8.DecodeRuneInString(s[i:])
}

// Pick names the parts of a document to keep: each key of an object to
// keep, "*" standing for any other, with what to keep of its value; nil
// keeps a value whole.
type Pick map[string]Pick

// ParseObjectPick is ParseObject keeping only what pick names, for a
// reader that reads nothing else of a large document. Values that are
// not objects are kept whole.
func ParseObjectPick(data []byte, pick Pick) (*Object, error) {
	if !json.Valid(data) {
		return ParseObject(data)
	}
	p := &parser{data: data}
	p.space()
	o, ok := p.picked(pick).(*Object)
	if !ok {
		return nil, fmt.Errorf("not a JSON object")
	}
	return o, nil
}

// parser reads a document json.Valid accepts as parseValue does, without
// the cost of json.Decoder's tokens.
type parser struct {
	data []byte
	i    int
}

func (p *parser) value() any { return p.picked(nil) }

// picked is the value at p.i, with only what pick names when it is an
// object.
func (p *parser) picked(pick Pick) any {
	switch p.data[p.i] {
	case '{':
		p.i++
		o := NewObject()
		for {
			p.space()
			switch p.data[p.i] {
			case '}':
				p.i++
				return o
			case ',':
				p.i++
				p.space()
			}
			key := p.str()
			p.space()
			p.i++ // :
			p.space()
			if pick == nil {
				o.Set(key, p.value())
				continue
			}
			sub, ok := pick[key]
			if !ok {
				sub, ok = pick["*"]
			}
			if !ok {
				p.skip()
				continue
			}
			o.Set(key, p.picked(sub))
		}
	case '[':
		p.i++
		out := []any{}
		for {
			p.space()
			switch p.data[p.i] {
			case ']':
				p.i++
				return out
			case ',':
				p.i++
				p.space()
			}
			out = append(out, p.value())
		}
	case '"':
		return p.str()
	case 't':
		p.i += len("true")
		return true
	case 'f':
		p.i += len("false")
		return false
	case 'n':
		p.i += len("null")
		return nil
	}
	start := p.i
	for p.i < len(p.data) {
		switch p.data[p.i] {
		case ',', '}', ']', ' ', '\t', '\n', '\r':
			return json.Number(p.data[start:p.i])
		}
		p.i++
	}
	return json.Number(p.data[start:p.i])
}

// str reads the string at p.i. Valid UTF-8 without escapes reads as it
// is, and with one-letter escapes is unescaped here; anything else is
// decoded by encoding/json.
func (p *parser) str() string {
	start := p.i
	p.skipString()
	i := p.i
	text := p.data[start+1 : i-1]
	if utf8.Valid(text) {
		if bytes.IndexByte(text, '\\') < 0 {
			return string(text)
		}
		if !bytes.Contains(text, []byte(`\u`)) {
			return unescape(text)
		}
	}
	var out string
	_ = json.Unmarshal(p.data[start:i], &out)
	return out
}

// unescape decodes the text of a valid string whose escapes are all one
// letter.
func unescape(text []byte) string {
	out := make([]byte, 0, len(text))
	for i := 0; i < len(text); i++ {
		c := text[i]
		if c != '\\' {
			out = append(out, c)
			continue
		}
		i++
		switch text[i] {
		case 'n':
			c = '\n'
		case 'r':
			c = '\r'
		case 't':
			c = '\t'
		case 'b':
			c = '\b'
		case 'f':
			c = '\f'
		default: // " \ /
			c = text[i]
		}
		out = append(out, c)
	}
	return string(out)
}

// skip moves past the value at p.i.
func (p *parser) skip() {
	switch p.data[p.i] {
	case '"':
		p.str()
		return
	case '{', '[':
	default:
		p.value()
		return
	}
	depth := 0
	for {
		switch p.data[p.i] {
		case '"':
			p.skipString()
			continue
		case '{', '[':
			depth++
		case '}', ']':
			depth--
			if depth == 0 {
				p.i++
				return
			}
		}
		p.i++
	}
}

// skipString moves past the string at p.i: to the first quote not
// escaped by an odd run of backslashes.
func (p *parser) skipString() {
	i := p.i + 1
	for {
		i += bytes.IndexByte(p.data[i:], '"')
		escapes := 0
		for k := i - 1; p.data[k] == '\\'; k-- {
			escapes++
		}
		i++
		if escapes%2 == 0 {
			p.i = i
			return
		}
	}
}

func (p *parser) space() {
	for p.i < len(p.data) {
		switch p.data[p.i] {
		case ' ', '\t', '\n', '\r':
			p.i++
		default:
			return
		}
	}
}
