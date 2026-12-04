// Package toml is guget's one way to read and edit TOML: Cargo manifests
// and lockfiles, pyproject.toml, uv and Poetry files, bunfig.toml, and
// Gradle version catalogs all go through it.
//
// Decode fills a Go value, for files guget only reads. Parse lists every
// value with its key path and where it sits in the file, so an adapter can
// rewrite one string with ReplaceString and leave the rest of the file as
// written. Both hold a document to the TOML 1.0 rules, duplicate keys and
// redefined tables included, as the package managers that read these files
// do.
package toml

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"

	gotoml "github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"
)

// Kind is the type of a Value.
type Kind int

const (
	String Kind = iota + 1
	Bool
	Integer
	Float
	Datetime // offset or local date-time, local date, or local time
	Array
)

func (k Kind) String() string {
	switch k {
	case String:
		return "string"
	case Bool:
		return "bool"
	case Integer:
		return "integer"
	case Float:
		return "float"
	case Datetime:
		return "datetime"
	case Array:
		return "array"
	}
	return "invalid"
}

// Value is one value of a document.
//
// Path is the full key: the table header, then the dotted key, then the
// keys of any inline tables it sits in, so `serde = { version = "1" }`,
// `serde.version = "1"`, and `[serde]` + `version = "1"` all have the path
// serde, version. Each element of an array, and each table of an array of
// tables, adds an index segment such as "[0]" (see Index).
//
// An array is listed once as a whole, with Strings, and then element by
// element. Inline tables are not listed themselves, only their values.
type Value struct {
	Path []string
	Kind Kind
	// Text is a string's decoded value, or the literal as written for
	// the other scalars. It is empty for an array.
	Text string
	// Strings are the string elements of an array, in order.
	Strings []string
	// Start and End are the byte range of a scalar's literal, quotes
	// included. Both are -1 for an array.
	Start, End int
	// Body is the offset where Text appears verbatim inside a string
	// literal, or -1 when the literal uses escapes or a line-ending
	// backslash and its text differs from the value.
	Body int
	// Multiline reports a """ or ''' string.
	Multiline bool
}

// Bool reports whether v is the boolean true.
func (v Value) Bool() bool { return v.Kind == Bool && v.Text == "true" }

// Verbatim reports whether v is a string whose text appears in the file
// exactly as its value, so a range inside it can be rewritten in place.
func (v Value) Verbatim() bool { return v.Kind == String && v.Body >= 0 }

// Doc is a parsed document.
type Doc struct {
	Data   []byte
	Values []Value
	// Tables are the [table] and [[array.of.tables]] headers in document
	// order, each [[...]] with its index segment.
	Tables [][]string

	index map[string]int
}

// Parse reads a TOML document. On an error it still returns the values
// before the point where reading stopped, with the error.
func Parse(data []byte) (doc *Doc, err error) {
	doc = &Doc{Data: data}
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("malformed TOML: %v", r)
		}
	}()
	var p unstable.Parser
	p.Reset(data)
	var table []string
	// arrayTables counts the tables of each array of tables, keyed by its
	// path with the indexes of any arrays it sits in.
	arrayTables := map[string]int{}
	// resolve gives a header's key the index of each array of tables it
	// passes through: after [[package]], [package.extras] is a table of
	// the last package.
	resolve := func(key []string) []string {
		var out []string
		for _, segment := range key {
			out = append(out, segment)
			if n, ok := arrayTables[strings.Join(out, "\x00")]; ok {
				out = append(out, Index(n-1))
			}
		}
		return out
	}
	for p.NextExpression() {
		e := p.Expression()
		switch e.Kind {
		case unstable.Table:
			table = resolve(keyOf(e.Key()))
			doc.Tables = append(doc.Tables, table)
		case unstable.ArrayTable:
			key := keyOf(e.Key())
			table = append(resolve(key[:len(key)-1]), key[len(key)-1])
			id := strings.Join(table, "\x00")
			table = append(table, Index(arrayTables[id]))
			arrayTables[id]++
			doc.Tables = append(doc.Tables, table)
		case unstable.KeyValue:
			doc.add(&p, join(table, keyOf(e.Key())), e.Value())
		}
	}
	if err := check(data); err != nil {
		return doc, err
	}
	if err := p.Error(); err != nil {
		return doc, describe(data, err)
	}
	return doc, nil
}

// Decode reads a TOML document into v, as encoding/json does: a struct
// with `toml:"name"` tags, or a map[string]any whose tables are
// map[string]any, arrays []any, integers int64, and floats float64.
func Decode(data []byte, v any) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("malformed TOML: %v", r)
		}
	}()
	return describe(data, gotoml.Unmarshal(data, v))
}

// check applies the rules the expression walk does not: duplicate keys,
// redefined tables, and the like.
func check(data []byte) error {
	var m map[string]any
	return Decode(data, &m)
}

// describe gives an error its line and column.
func describe(data []byte, err error) error {
	var de *gotoml.DecodeError
	if errors.As(err, &de) {
		row, col := de.Position()
		return fmt.Errorf("line %d, column %d: %s", row, col, de.Error())
	}
	var pe *unstable.ParserError
	if errors.As(err, &pe) && len(pe.Highlight) > 0 {
		if off := subsliceOffset(data, pe.Highlight); off >= 0 {
			row := 1 + bytes.Count(data[:off], []byte("\n"))
			col := 1 + off - (bytes.LastIndexByte(data[:off], '\n') + 1)
			return fmt.Errorf("line %d, column %d: %s", row, col, pe.Message)
		}
	}
	return err
}

// subsliceOffset is where sub starts in data, or -1 if sub is not a
// subslice of data.
func subsliceOffset(data, sub []byte) int {
	off := cap(data) - cap(sub)
	if off < 0 || off > len(data) || len(sub) > len(data)-off {
		return -1
	}
	if len(sub) > 0 && &data[off] != &sub[0] {
		return -1
	}
	return off
}

func (d *Doc) add(p *unstable.Parser, path []string, n *unstable.Node) {
	switch n.Kind {
	case unstable.InlineTable:
		for it := n.Children(); it.Next(); {
			if kv := it.Node(); kv.Kind == unstable.KeyValue {
				d.add(p, join(path, keyOf(kv.Key())), kv.Value())
			}
		}
	case unstable.Array:
		arr := Value{Path: path, Kind: Array, Strings: []string{}, Start: -1, End: -1, Body: -1}
		at := len(d.Values)
		d.Values = append(d.Values, arr)
		i := 0
		for it := n.Children(); it.Next(); {
			child := it.Node()
			if child.Kind == unstable.Comment {
				continue
			}
			if child.Kind == unstable.String {
				d.Values[at].Strings = append(d.Values[at].Strings, string(child.Data))
			}
			d.add(p, join(path, []string{Index(i)}), child)
			i++
		}
	default:
		kind := kindOf(n.Kind)
		if kind == 0 {
			return
		}
		raw := p.Raw(n.Raw)
		start := int(n.Raw.Offset)
		v := Value{Path: path, Kind: kind, Text: string(raw), Start: start, End: start + len(raw), Body: -1}
		if kind == String {
			v.Text = string(n.Data)
			v.Multiline = bytes.HasPrefix(raw, []byte(`"""`)) || bytes.HasPrefix(raw, []byte("'''"))
			v.Body = verbatimBody(raw, v.Text, start)
		}
		d.Values = append(d.Values, v)
	}
}

func kindOf(k unstable.Kind) Kind {
	switch k {
	case unstable.String:
		return String
	case unstable.Bool:
		return Bool
	case unstable.Integer:
		return Integer
	case unstable.Float:
		return Float
	case unstable.DateTime, unstable.LocalDateTime, unstable.LocalDate, unstable.LocalTime:
		return Datetime
	}
	return 0
}

// verbatimBody is the file offset where value appears unescaped inside the
// string literal raw, which starts at offset, or -1.
func verbatimBody(raw []byte, value string, offset int) int {
	text := string(raw)
	quote := 1
	if strings.HasPrefix(text, `"""`) || strings.HasPrefix(text, "'''") {
		quote = 3
	}
	if len(text) < 2*quote {
		return -1
	}
	body := text[quote : len(text)-quote]
	skip := 0
	if quote == 3 {
		// A newline right after the opening quotes is not part of the value.
		if strings.HasPrefix(body, "\r\n") {
			skip = 2
		} else if strings.HasPrefix(body, "\n") {
			skip = 1
		}
	}
	if body[skip:] != value {
		return -1
	}
	return offset + quote + skip
}

// Get returns the value at exactly path. A document that sets a key twice
// does not parse, so there is at most one.
func (d *Doc) Get(path ...string) (Value, bool) {
	if d.index == nil {
		d.index = make(map[string]int, len(d.Values))
		for i, v := range d.Values {
			d.index[strings.Join(v.Path, "\x00")] = i
		}
	}
	i, ok := d.index[strings.Join(path, "\x00")]
	if !ok {
		return Value{}, false
	}
	return d.Values[i], true
}

// Has reports whether the document defines anything at or under path: a
// table header, as an empty [workspace] table is, or a value.
func (d *Doc) Has(path ...string) bool {
	for _, t := range d.Tables {
		if HasPrefix(t, path...) {
			return true
		}
	}
	for _, v := range d.Values {
		if HasPrefix(v.Path, path...) {
			return true
		}
	}
	return false
}

// Index is the path segment of the i-th element of an array.
func Index(i int) string { return "[" + strconv.Itoa(i) + "]" }

// IsIndex reports whether a path segment is an array index rather than a
// key. A key spelled "[0]" must be quoted in TOML and is read as an index.
func IsIndex(segment string) bool {
	return len(segment) >= 3 && segment[0] == '[' && segment[len(segment)-1] == ']'
}

// HasPrefix reports whether path starts with prefix.
func HasPrefix(path []string, prefix ...string) bool {
	if len(path) < len(prefix) {
		return false
	}
	for i, p := range prefix {
		if path[i] != p {
			return false
		}
	}
	return true
}

// ReplaceString returns data with the string value v rewritten to s. The
// literal keeps its quotes when its text is its value verbatim and s can
// be written the same way; otherwise it becomes a basic string.
func ReplaceString(data []byte, v Value, s string) ([]byte, error) {
	if v.Kind != String {
		return nil, fmt.Errorf("%s is a %s, not a string", strings.Join(v.Path, "."), v.Kind)
	}
	if v.Start < 0 || v.End > len(data) || v.Start > v.End {
		return nil, fmt.Errorf("%s is outside the file", strings.Join(v.Path, "."))
	}
	if v.Verbatim() && v.Body+len(v.Text) <= v.End && fitsVerbatim(data[v.Start], v.Multiline, s) {
		return splice(data, v.Body, v.Body+len(v.Text), s), nil
	}
	return splice(data, v.Start, v.End, Quote(s)), nil
}

// fitsVerbatim reports whether s can sit unescaped in a literal opened by
// quote.
func fitsVerbatim(quote byte, multiline bool, s string) bool {
	for _, r := range s {
		switch {
		case r == '\t':
		case r == '\n' && multiline:
		case r < 0x20 || r == 0x7f:
			return false
		case quote == '"' && (r == '"' || r == '\\'):
			return false
		case quote == '\'' && r == '\'':
			return false
		}
	}
	return true
}

// ReadString reads the one-line basic ("...") or literal ('...') string at
// the start of s, for a reader that takes a file line by line. It returns
// the string's value and the length of its literal. The error names the
// problem without a position.
func ReadString(s string) (value string, n int, err error) {
	if s == "" || (s[0] != '"' && s[0] != '\'') {
		return "", 0, errors.New("expected a quoted string")
	}
	if strings.HasPrefix(s, `"""`) || strings.HasPrefix(s, "'''") {
		return "", 0, errors.New("multi-line strings are not supported")
	}
	end := -1
	for i := 1; i < len(s) && s[i] != '\n'; i++ {
		if s[i] == '\\' && s[0] == '"' {
			i++
			continue
		}
		if s[i] == s[0] {
			end = i + 1
			break
		}
	}
	if end < 0 {
		return "", 0, errors.New("unterminated string")
	}
	var doc struct {
		V string `toml:"v"`
	}
	if err := gotoml.Unmarshal([]byte("v = "+s[:end]), &doc); err != nil {
		var de *gotoml.DecodeError
		if errors.As(err, &de) {
			err = errors.New(strings.TrimPrefix(de.Error(), "toml: "))
		}
		return "", 0, err
	}
	return doc.V, end, nil
}

// Quote writes s as a TOML basic string.
func Quote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\f':
			b.WriteString(`\f`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04X`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

func splice(data []byte, start, end int, s string) []byte {
	out := make([]byte, 0, len(data)-(end-start)+len(s))
	out = append(out, data[:start]...)
	out = append(out, s...)
	return append(out, data[end:]...)
}

func keyOf(it unstable.Iterator) []string {
	var key []string
	for it.Next() {
		key = append(key, string(it.Node().Data))
	}
	return key
}

func join(a, b []string) []string {
	return append(append(make([]string, 0, len(a)+len(b)), a...), b...)
}
