package cargo

import (
	"bytes"
	"sort"
	"strings"

	"github.com/nulifyer/guget/internal/toml"
)

// This file maps a Cargo.toml's statements to byte ranges, so that guget can
// add and remove whole declarations the way cargo add and cargo remove do.
// Cargo edits manifests with toml_edit, which attaches the blank lines and
// comments above a statement to that statement: removing a dependency takes
// its leading comments with it, and a new table goes before the comments
// that end the file. The layout below follows the same rules.

// stmtKind classifies one top-level statement of a TOML document.
type stmtKind int

const (
	stmtTrivia     stmtKind = iota // a blank or comment-only line
	stmtTable                      // [a.b]
	stmtArrayTable                 // [[a.b]]
	stmtKeyValue                   // a.b = value, which may span lines
)

// stmt is one statement: its kind, its decoded key, and its byte range from
// the start of its first line to just after the newline that ends it.
type stmt struct {
	kind       stmtKind
	key        []string
	start, end int
	// valueAt is where a key/value's value starts.
	valueAt int
}

// scanStatements splits a valid TOML document into statements.
func scanStatements(data []byte) []stmt {
	var out []stmt
	for pos := 0; pos < len(data); {
		i := skipSpace(data, pos)
		s := stmt{start: pos}
		switch {
		case i >= len(data) || data[i] == '\n' || data[i] == '\r' || data[i] == '#':
			s.kind = stmtTrivia
			s.end = lineEnd(data, i)
		case data[i] == '[':
			s.kind = stmtTable
			i++
			if i < len(data) && data[i] == '[' {
				s.kind = stmtArrayTable
				i++
			}
			s.key, i = scanKey(data, i)
			s.end = lineEnd(data, i)
		default:
			s.kind = stmtKeyValue
			s.key, i = scanKey(data, i)
			i = skipSpace(data, i)
			if i < len(data) && data[i] == '=' {
				i++
			}
			s.valueAt = skipSpace(data, i)
			s.end = valueEnd(data, s.valueAt)
		}
		if s.end <= pos { // never loop on input the scanner does not understand
			s.end = lineEnd(data, pos)
		}
		out = append(out, s)
		pos = s.end
	}
	return out
}

func skipSpace(data []byte, i int) int {
	for i < len(data) && (data[i] == ' ' || data[i] == '\t') {
		i++
	}
	return i
}

// lineEnd is the offset just after the newline at or after i, or the end of
// data.
func lineEnd(data []byte, i int) int {
	if n := bytes.IndexByte(data[min(i, len(data)):], '\n'); n >= 0 {
		return i + n + 1
	}
	return len(data)
}

// scanKey reads a dotted key at i, stopping at '=', ']', or the end of the
// line, and returns its decoded segments and where it stopped.
func scanKey(data []byte, i int) ([]string, int) {
	var key []string
	for {
		i = skipSpace(data, i)
		if i >= len(data) {
			return key, i
		}
		switch c := data[i]; {
		case c == '"' || c == '\'':
			value, n, err := toml.ReadString(string(data[i:lineEnd(data, i)]))
			if err != nil {
				return key, lineEnd(data, i)
			}
			key = append(key, value)
			i += n
		case isBareKeyByte(c):
			start := i
			for i < len(data) && isBareKeyByte(data[i]) {
				i++
			}
			key = append(key, string(data[start:i]))
		default:
			return key, i
		}
		i = skipSpace(data, i)
		if i < len(data) && data[i] == '.' {
			i++
			continue
		}
		return key, i
	}
}

func isBareKeyByte(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-'
}

// valueEnd is the end of the statement whose value starts at i: just after
// the first newline outside a string, an array, or an inline table.
func valueEnd(data []byte, i int) int {
	depth := 0
	for i < len(data) {
		switch c := data[i]; c {
		case '"', '\'':
			i = stringEnd(data, i)
			continue
		case '[', '{':
			depth++
		case ']', '}':
			depth--
		case '#':
			i = lineEnd(data, i) - 1
			if data[i] != '\n' {
				return len(data)
			}
			continue
		case '\n':
			if depth <= 0 {
				return i + 1
			}
		}
		i++
	}
	return len(data)
}

// stringEnd is the offset just after the string literal that starts at i.
func stringEnd(data []byte, i int) int {
	q := data[i]
	escapes := q == '"'
	if i+2 < len(data) && data[i+1] == q && data[i+2] == q {
		for j := i + 3; j < len(data); j++ {
			if escapes && data[j] == '\\' {
				j++
				continue
			}
			if j+2 < len(data) && data[j] == q && data[j+1] == q && data[j+2] == q {
				end := j + 3
				for k := 0; k < 2 && end < len(data) && data[end] == q; k++ {
					end++ // up to two quotes may end the content
				}
				return end
			}
		}
		return len(data)
	}
	for j := i + 1; j < len(data); j++ {
		switch {
		case escapes && data[j] == '\\':
			j++
		case data[j] == q:
			return j + 1
		case data[j] == '\n':
			return j
		}
	}
	return len(data)
}

// layout groups a document's statements as toml_edit does: each key/value
// and each table header owns the blank and comment lines above it, and the
// ones that end the file belong to the document.
type layout struct {
	data   []byte
	blocks []*block
	// trailing is where the document's closing comments start.
	trailing int
	// crlf is true when the document's lines end in \r\n.
	crlf bool
}

// block is the root table or one [table] with the key/values under it.
type block struct {
	header *stmt // nil for the root table, before any header
	key    []string
	// start is where the header's leading comments start; end is where the
	// next block's start, or the document's trailing comments.
	start, end int
	items      []item
}

// item is one key/value of a block, with its leading comments.
type item struct {
	key        []string // relative to the block
	start, end int
	stmt       stmt
}

func newLayout(data []byte) *layout {
	l := &layout{data: data, crlf: bytes.Contains(data, []byte("\r\n"))}
	if nl := bytes.IndexByte(data, '\n'); nl > 0 {
		l.crlf = data[nl-1] == '\r'
	}
	root := &block{}
	l.blocks = []*block{root}
	pending := -1
	for _, s := range scanStatements(data) {
		switch s.kind {
		case stmtTrivia:
			if pending < 0 {
				pending = s.start
			}
			continue
		case stmtTable, stmtArrayTable:
			b := &block{header: &s, key: s.key, start: s.start}
			if pending >= 0 {
				b.start = pending
			}
			l.blocks = append(l.blocks, b)
		case stmtKeyValue:
			cur := l.blocks[len(l.blocks)-1]
			it := item{key: s.key, start: s.start, end: s.end, stmt: s}
			if pending >= 0 {
				it.start = pending
			}
			cur.items = append(cur.items, it)
		}
		pending = -1
	}
	l.trailing = len(data)
	if pending >= 0 {
		l.trailing = pending
	}
	for i, b := range l.blocks {
		if i+1 < len(l.blocks) {
			b.end = l.blocks[i+1].start
		} else {
			b.end = l.trailing
		}
	}
	return l
}

func (l *layout) newline() string {
	if l.crlf {
		return "\r\n"
	}
	return "\n"
}

// fullKey is an item's key from the document root.
func fullKey(b *block, it item) []string {
	return append(append([]string(nil), b.key...), it.key...)
}

// table finds the block whose header is exactly key.
func (l *layout) table(key ...string) *block {
	for _, b := range l.blocks {
		if b.header != nil && b.header.kind == stmtTable && equalKey(b.key, key) {
			return b
		}
	}
	return nil
}

func equalKey(a, b []string) bool {
	return len(a) == len(b) && toml.HasPrefix(a, b...)
}

// span is a byte range to delete.
type span struct{ start, end int }

// deleteSpans removes the ranges from data, merging overlaps.
func deleteSpans(data []byte, spans []span) []byte {
	if len(spans) == 0 {
		return data
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	out := make([]byte, 0, len(data))
	pos := 0
	for _, s := range spans {
		if s.start > pos {
			out = append(out, data[pos:s.start]...)
		}
		pos = max(pos, s.end)
	}
	return append(out, data[pos:]...)
}

// insertAt returns data with s inserted at offset i.
func insertAt(data []byte, i int, s string) []byte {
	out := make([]byte, 0, len(data)+len(s))
	out = append(out, data[:i]...)
	out = append(out, s...)
	return append(out, data[i:]...)
}

// keyText writes a key segment as TOML: bare when it can be, quoted
// otherwise.
func keyText(segment string) string {
	if segment == "" {
		return `""`
	}
	for i := 0; i < len(segment); i++ {
		if !isBareKeyByte(segment[i]) {
			return toml.Quote(segment)
		}
	}
	return segment
}

func joinKey(key []string) string {
	parts := make([]string, len(key))
	for i, k := range key {
		parts[i] = keyText(k)
	}
	return strings.Join(parts, ".")
}
