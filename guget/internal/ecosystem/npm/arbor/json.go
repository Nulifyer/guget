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
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Object is a JSON object that keeps its keys in the order they were read.
// Values are nil, bool, json.Number, string, []any, or *Object.
type Object struct {
	keys []string
	vals map[string]any
}

// NewObject is an empty Object.
func NewObject() *Object { return &Object{vals: map[string]any{}} }

// Get returns key's value, or nil.
func (o *Object) Get(key string) any {
	if o == nil {
		return nil
	}
	return o.vals[key]
}

// Has reports whether o has key.
func (o *Object) Has(key string) bool {
	if o == nil {
		return false
	}
	_, ok := o.vals[key]
	return ok
}

// Set sets key, keeping its place when o has it already.
func (o *Object) Set(key string, v any) {
	if _, ok := o.vals[key]; !ok {
		o.keys = append(o.keys, key)
	}
	o.vals[key] = v
}

// Delete removes key.
func (o *Object) Delete(key string) {
	if _, ok := o.vals[key]; !ok {
		return
	}
	delete(o.vals, key)
	o.keys = slices.DeleteFunc(o.keys, func(k string) bool { return k == key })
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
	for _, k := range obj.keys {
		if s, ok := obj.vals[k].(string); ok {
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
	c := &Object{keys: slices.Clone(o.keys), vals: make(map[string]any, len(o.vals))}
	for k, v := range o.vals {
		c.vals[k] = cloneValue(v)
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
		ao, bo := isObj(o.vals[a]), isObj(o.vals[b])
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
			writeValue(b, v.vals[k], pref, f, inner)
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
	ar, br := []rune(a), []rune(b)
	for i := 0; i < len(ar) && i < len(br); i++ {
		if wa, wb := weight(ar[i]), weight(br[i]); wa != wb {
			return wa - wb
		}
	}
	if len(ar) != len(br) {
		return len(ar) - len(br)
	}
	for i := range ar {
		ua, ub := ar[i] >= 'A' && ar[i] <= 'Z', br[i] >= 'A' && br[i] <= 'Z'
		if ua != ub {
			if ua {
				return 1
			}
			return -1
		}
	}
	return strings.Compare(a, b)
}
