package pypi

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	"github.com/nulifyer/guget/internal/toml"
)

// This file locates the statements of a pyproject.toml byte by byte, so that
// adding or removing a dependency can splice the file the way uv's
// toml_edit and Poetry's tomlkit do, leaving every other byte as written.
// The document has already passed toml.Parse, so the scanner can assume it
// is well formed.

// stmtKind is what a top-level statement is.
type stmtKind int

const (
	stmtTable      stmtKind = iota + 1 // [table]
	stmtArrayTable                     // [[array.of.tables]]
	stmtKV                             // key = value
)

// stmt is one top-level statement: a table header or a key-value pair.
type stmt struct {
	kind stmtKind
	// path is the header's key for a table, or the full key of a key-value
	// pair: its table's header followed by its dotted key.
	path []string
	// table is the header path a key-value pair sits under.
	table []string
	// start is the offset of the statement's first byte; lineStart is the
	// start of its line, and prev the end of the statement before it (or
	// 0): the blank lines and comments in between belong to it as
	// toml_edit's decor.
	start, lineStart, prev int
	// end is just past the line terminator that ends the statement, or the
	// end of the file.
	end int
	// valStart and valEnd locate a key-value pair's value.
	valStart, valEnd int
}

// tomlDoc is a scanned document.
type tomlDoc struct {
	data  []byte
	stmts []stmt
	// nl is the document's line ending.
	nl string
}

func scanTOML(data []byte) (*tomlDoc, error) {
	if _, err := toml.Parse(data); err != nil {
		return nil, err
	}
	d := &tomlDoc{data: data, nl: "\n"}
	if i := bytes.IndexByte(data, '\n'); i > 0 && data[i-1] == '\r' {
		d.nl = "\r\n"
	}
	s := &scanner{data: data}
	var table []string
	prev := 0
	for s.i < len(data) {
		lineStart := s.i
		s.spaces()
		if s.i >= len(data) {
			break
		}
		switch c := data[s.i]; {
		case c == '\n' || c == '\r':
			s.newline()
			continue
		case c == '#':
			s.toEOL()
			s.newline()
			continue
		case c == '[':
			st := stmt{kind: stmtTable, start: s.i, lineStart: lineStart, prev: prev}
			s.i++
			if s.peek('[') {
				st.kind = stmtArrayTable
				s.i++
			}
			key, err := s.key()
			if err != nil {
				return nil, err
			}
			s.i++ // ]
			if st.kind == stmtArrayTable {
				s.i++
			}
			st.path, table = key, key
			s.endLine()
			st.end = s.i
			prev = s.i
			d.stmts = append(d.stmts, st)
		default:
			st := stmt{kind: stmtKV, start: s.i, lineStart: lineStart, prev: prev, table: table}
			key, err := s.key()
			if err != nil {
				return nil, err
			}
			s.spaces()
			s.i++ // =
			s.spaces()
			st.valStart = s.i
			if err := s.value(); err != nil {
				return nil, err
			}
			st.valEnd = s.i
			st.path = append(append([]string(nil), table...), key...)
			s.endLine()
			st.end = s.i
			prev = s.i
			d.stmts = append(d.stmts, st)
		}
	}
	return d, nil
}

type scanner struct {
	data []byte
	i    int
}

func (s *scanner) peek(c byte) bool { return s.i < len(s.data) && s.data[s.i] == c }

func (s *scanner) spaces() {
	for s.i < len(s.data) && (s.data[s.i] == ' ' || s.data[s.i] == '\t') {
		s.i++
	}
}

func (s *scanner) toEOL() {
	for s.i < len(s.data) && s.data[s.i] != '\n' && s.data[s.i] != '\r' {
		s.i++
	}
}

func (s *scanner) newline() {
	if s.peek('\r') {
		s.i++
	}
	if s.peek('\n') {
		s.i++
	}
}

// endLine consumes the rest of a statement's line: spaces, a comment, and
// the line terminator.
func (s *scanner) endLine() {
	s.spaces()
	if s.peek('#') {
		s.toEOL()
	}
	s.newline()
}

// gap skips whitespace, newlines, and comments inside an array or inline
// table.
func (s *scanner) gap() {
	for s.i < len(s.data) {
		switch s.data[s.i] {
		case ' ', '\t', '\r', '\n':
			s.i++
		case '#':
			s.toEOL()
		default:
			return
		}
	}
}

// key reads a dotted key up to the = or ] that follows it.
func (s *scanner) key() ([]string, error) {
	var out []string
	for {
		s.spaces()
		if s.i >= len(s.data) {
			return nil, errors.New("unexpected end of file in a key")
		}
		switch c := s.data[s.i]; c {
		case '"', '\'':
			start := s.i
			if err := s.str(); err != nil {
				return nil, err
			}
			v, ok := decodeTOMLString(string(s.data[start:s.i]))
			if !ok {
				return nil, fmt.Errorf("unreadable key at byte %d", start)
			}
			out = append(out, v)
		default:
			start := s.i
			for s.i < len(s.data) && isBareKeyChar(s.data[s.i]) {
				s.i++
			}
			if s.i == start {
				return nil, fmt.Errorf("unexpected %q at byte %d", c, s.i)
			}
			out = append(out, string(s.data[start:s.i]))
		}
		s.spaces()
		if !s.peek('.') {
			return out, nil
		}
		s.i++
	}
}

func isBareKeyChar(c byte) bool { return isAlnum(c) || c == '_' || c == '-' }

// str skips a string literal of any of TOML's four kinds.
func (s *scanner) str() error {
	q := s.data[s.i]
	if bytes.HasPrefix(s.data[s.i:], []byte{q, q, q}) {
		s.i += 3
		for s.i < len(s.data) {
			if q == '"' && s.data[s.i] == '\\' {
				s.i += 2
				continue
			}
			if bytes.HasPrefix(s.data[s.i:], []byte{q, q, q}) {
				s.i += 3
				// Up to two more quotes belong to the string.
				for n := 0; n < 2 && s.peek(q); n++ {
					s.i++
				}
				return nil
			}
			s.i++
		}
		return errors.New("unterminated multi-line string")
	}
	s.i++
	for s.i < len(s.data) && s.data[s.i] != '\n' {
		if q == '"' && s.data[s.i] == '\\' {
			s.i += 2
			continue
		}
		if s.data[s.i] == q {
			s.i++
			return nil
		}
		s.i++
	}
	return errors.New("unterminated string")
}

// value skips one value.
func (s *scanner) value() error {
	if s.i >= len(s.data) {
		return errors.New("missing value")
	}
	switch s.data[s.i] {
	case '"', '\'':
		return s.str()
	case '[':
		s.i++
		for {
			s.gap()
			if s.i >= len(s.data) {
				return errors.New("unterminated array")
			}
			if s.data[s.i] == ']' {
				s.i++
				return nil
			}
			if err := s.value(); err != nil {
				return err
			}
			s.gap()
			if s.peek(',') {
				s.i++
			}
		}
	case '{':
		s.i++
		for {
			s.gap()
			if s.i >= len(s.data) {
				return errors.New("unterminated inline table")
			}
			if s.data[s.i] == '}' {
				s.i++
				return nil
			}
			if _, err := s.key(); err != nil {
				return err
			}
			s.spaces()
			s.i++ // =
			s.spaces()
			if err := s.value(); err != nil {
				return err
			}
			s.gap()
			if s.peek(',') {
				s.i++
			}
		}
	}
	// A number, boolean, or date: up to a delimiter. A date and time may be
	// separated by one space.
	for s.i < len(s.data) {
		c := s.data[s.i]
		if c == ' ' && s.i+1 < len(s.data) && s.data[s.i+1] >= '0' && s.data[s.i+1] <= '9' && s.i > 0 && s.data[s.i-1] >= '0' && s.data[s.i-1] <= '9' {
			s.i++
			continue
		}
		if strings.IndexByte(",]}# \t\r\n", c) >= 0 {
			break
		}
		s.i++
	}
	return nil
}

// decodeTOMLString is the value of a string literal.
func decodeTOMLString(raw string) (string, bool) {
	if raw == "" || (raw[0] != '"' && raw[0] != '\'') {
		return "", false
	}
	var doc struct {
		V string `toml:"v"`
	}
	if err := toml.Decode([]byte("v = "+raw), &doc); err != nil {
		return "", false
	}
	return doc.V, true
}

// quoteTOML writes s as toml_edit and tomlkit write a new string: a basic
// string, or a literal one when s holds a double quote but no single quote.
func quoteTOML(s string) string {
	if strings.Contains(s, `"`) && !strings.ContainsAny(s, "'\n\r\t") {
		return "'" + s + "'"
	}
	return toml.Quote(s)
}

// keyTOML writes one key segment: bare when it can be.
func keyTOML(k string) string {
	if k == "" {
		return `""`
	}
	for i := 0; i < len(k); i++ {
		if !isBareKeyChar(k[i]) {
			return toml.Quote(k)
		}
	}
	return k
}

func samePath(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// kv finds the key-value pair at exactly path.
func (d *tomlDoc) kv(path ...string) (stmt, bool) {
	for _, st := range d.stmts {
		if st.kind == stmtKV && samePath(st.path, path) {
			return st, true
		}
	}
	return stmt{}, false
}

// header finds the [table] header at exactly path.
func (d *tomlDoc) header(path ...string) (int, bool) {
	for i, st := range d.stmts {
		if st.kind == stmtTable && samePath(st.path, path) {
			return i, true
		}
	}
	return 0, false
}

// defines reports whether the document defines anything at or under path
// other than through a [table] header of its own: a dotted key or an
// inline table, which guget does not add keys to.
func (d *tomlDoc) definesInline(path ...string) bool {
	for _, st := range d.stmts {
		if st.kind == stmtKV && len(st.path) > len(path) && toml.HasPrefix(st.path, path...) && len(st.table) < len(path) {
			return true
		}
		if st.kind == stmtKV && samePath(st.path, path) {
			return true
		}
	}
	return false
}

// tableKeys lists the key-value pairs written directly under the [path]
// header, in order.
func (d *tomlDoc) tableKeys(path ...string) []stmt {
	var out []stmt
	for _, st := range d.stmts {
		if st.kind == stmtKV && samePath(st.table, path) {
			out = append(out, st)
		}
	}
	return out
}

// bodyEnd is where a table's own key-value pairs end: the end of its last
// pair, or of its header when it has none. A key added to the table goes
// here, before the blank lines and comments that lead to the next header.
func (d *tomlDoc) bodyEnd(h int) int {
	end := d.stmts[h].end
	for _, st := range d.stmts[h+1:] {
		if st.kind != stmtKV {
			break
		}
		end = st.end
	}
	return end
}

// nextHeader is the index of the first header after statement i, or -1.
func (d *tomlDoc) nextHeader(i int) int {
	for j := i + 1; j < len(d.stmts); j++ {
		if d.stmts[j].kind != stmtKV {
			return j
		}
	}
	return -1
}

// lastUnder is the index of the last header at or under path, or -1.
func (d *tomlDoc) lastUnder(path ...string) int {
	last := -1
	for i, st := range d.stmts {
		if st.kind != stmtKV && toml.HasPrefix(st.path, path...) {
			last = i
		}
	}
	return last
}

// splice replaces data[start:end] with s.
func splice(data []byte, start, end int, s string) []byte {
	out := make([]byte, 0, len(data)-(end-start)+len(s))
	out = append(out, data[:start]...)
	out = append(out, s...)
	return append(out, data[end:]...)
}

// withNL turns the \n line endings of s into the document's.
func (d *tomlDoc) withNL(s string) string {
	if d.nl == "\n" {
		return s
	}
	return strings.ReplaceAll(s, "\n", d.nl)
}

// endsWithNL reports whether the document ends with a line terminator, or
// is empty.
func (d *tomlDoc) endsWithNL() bool {
	return len(d.data) == 0 || d.data[len(d.data)-1] == '\n'
}
