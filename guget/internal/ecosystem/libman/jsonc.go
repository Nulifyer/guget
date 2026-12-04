package libman

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

// LibMan reads libman.json with Json.NET, which accepts // and /* */
// comments and a trailing comma before a closing bracket. The helpers here
// read that dialect: stripJSONC for decoding, and a scanner that finds the
// byte spans guget edits without disturbing anything else.

// stripJSONC returns data with comments and trailing commas removed, so
// encoding/json accepts what LibMan accepts.
func stripJSONC(data []byte) []byte {
	data = bytes.TrimPrefix(data, []byte("\xEF\xBB\xBF"))
	out := make([]byte, 0, len(data))
	for i := 0; i < len(data); {
		c := data[i]
		switch {
		case c == '"':
			end := scanString(data, i)
			out = append(out, data[i:end]...)
			i = end
		case c == '/' && i+1 < len(data) && (data[i+1] == '/' || data[i+1] == '*'):
			i = skipComment(data, i)
			out = append(out, ' ')
		case c == ',':
			next := skipSpace(data, i+1)
			if next < len(data) && (data[next] == ']' || data[next] == '}') {
				i++ // a trailing comma
				continue
			}
			out = append(out, c)
			i++
		default:
			out = append(out, c)
			i++
		}
	}
	return out
}

// scanString returns the offset just past the string starting at data[i].
func scanString(data []byte, i int) int {
	for j := i + 1; j < len(data); j++ {
		switch data[j] {
		case '\\':
			j++
		case '"':
			return j + 1
		}
	}
	return len(data)
}

// skipComment returns the offset just past the comment starting at data[i].
func skipComment(data []byte, i int) int {
	if data[i+1] == '/' {
		if nl := bytes.IndexByte(data[i:], '\n'); nl >= 0 {
			return i + nl
		}
		return len(data)
	}
	if end := bytes.Index(data[i+2:], []byte("*/")); end >= 0 {
		return i + 2 + end + 2
	}
	return len(data)
}

// skipSpace returns the offset of the next byte at or after i that is not
// whitespace or part of a comment.
func skipSpace(data []byte, i int) int {
	for i < len(data) {
		switch data[i] {
		case ' ', '\t', '\r', '\n', 0xEF, 0xBB, 0xBF: // and a UTF-8 BOM
			i++
		case '/':
			if i+1 < len(data) && (data[i+1] == '/' || data[i+1] == '*') {
				i = skipComment(data, i)
				continue
			}
			return i
		default:
			return i
		}
	}
	return i
}

// span is the bytes [start, end) of one JSON value.
type span struct{ start, end int }

// member is one property of a JSON object.
type member struct {
	key      string
	keyStart int // the opening quote of the key
	keyEnd   int // just past the closing quote of the key
	value    span
}

// object is a JSON object's members and the offsets of its braces.
type object struct {
	open, close int
	members     []member
}

func (o object) get(key string) (member, bool) {
	for _, m := range o.members {
		if m.key == key {
			return m, true
		}
	}
	return member{}, false
}

// array is a JSON array's elements and the offsets of its brackets.
type array struct {
	open, close int
	elems       []span
}

var errSyntax = errors.New("not valid JSON")

// scanValue returns the end of the value starting at data[i].
func scanValue(data []byte, i int) (int, error) {
	if i >= len(data) {
		return 0, errSyntax
	}
	switch data[i] {
	case '"':
		end := scanString(data, i)
		if end > len(data) || data[end-1] != '"' || end == i+1 {
			return 0, errSyntax
		}
		return end, nil
	case '{':
		o, err := scanObject(data, i)
		return o.close + 1, err
	case '[':
		a, err := scanArray(data, i)
		return a.close + 1, err
	}
	j := i
	for j < len(data) && bytes.IndexByte([]byte(" \t\r\n,]}/"), data[j]) < 0 {
		j++
	}
	if j == i {
		return 0, errSyntax
	}
	return j, nil
}

// scanObject reads the object whose opening brace is data[i].
func scanObject(data []byte, i int) (object, error) {
	o := object{open: i}
	j := skipSpace(data, i+1)
	for {
		if j >= len(data) {
			return o, errSyntax
		}
		if data[j] == '}' {
			o.close = j
			return o, nil
		}
		if data[j] != '"' {
			return o, errSyntax
		}
		keyEnd := scanString(data, j)
		var key string
		if err := json.Unmarshal(data[j:keyEnd], &key); err != nil {
			return o, errSyntax
		}
		k := skipSpace(data, keyEnd)
		if k >= len(data) || data[k] != ':' {
			return o, errSyntax
		}
		start := skipSpace(data, k+1)
		end, err := scanValue(data, start)
		if err != nil {
			return o, err
		}
		o.members = append(o.members, member{key: key, keyStart: j, keyEnd: keyEnd, value: span{start, end}})
		j = skipSpace(data, end)
		if j < len(data) && data[j] == ',' {
			j = skipSpace(data, j+1)
		} else if j < len(data) && data[j] != '}' {
			return o, errSyntax
		}
	}
}

// scanArray reads the array whose opening bracket is data[i].
func scanArray(data []byte, i int) (array, error) {
	a := array{open: i}
	j := skipSpace(data, i+1)
	for {
		if j >= len(data) {
			return a, errSyntax
		}
		if data[j] == ']' {
			a.close = j
			return a, nil
		}
		end, err := scanValue(data, j)
		if err != nil {
			return a, err
		}
		a.elems = append(a.elems, span{j, end})
		j = skipSpace(data, end)
		if j < len(data) && data[j] == ',' {
			j = skipSpace(data, j+1)
		} else if j < len(data) && data[j] != ']' {
			return a, errSyntax
		}
	}
}

// manifestDoc is a libman.json read for editing: the top-level object and,
// when present, the libraries array with each library's object.
type manifestDoc struct {
	data      []byte
	root      object
	libraries *array
	libs      []object
}

func scanManifest(path string, data []byte) (*manifestDoc, error) {
	start := skipSpace(data, 0)
	if start >= len(data) || data[start] != '{' {
		return nil, fmt.Errorf("%s: %w", path, errSyntax)
	}
	root, err := scanObject(data, start)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	doc := &manifestDoc{data: data, root: root}
	if m, ok := root.get("libraries"); ok {
		if data[m.value.start] != '[' {
			return nil, fmt.Errorf("%s: libraries is not an array", path)
		}
		libraries, err := scanArray(data, m.value.start)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		doc.libraries = &libraries
		for _, elem := range libraries.elems {
			if data[elem.start] != '{' {
				return nil, fmt.Errorf("%s: a library is not an object", path)
			}
			lib, err := scanObject(data, elem.start)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", path, err)
			}
			doc.libs = append(doc.libs, lib)
		}
	}
	return doc, nil
}

// str decodes the string value of key in o, or "" when it is absent or not
// a string.
func (d *manifestDoc) str(o object, key string) string {
	m, ok := o.get(key)
	if !ok {
		return ""
	}
	var s string
	if json.Unmarshal(d.data[m.value.start:m.value.end], &s) != nil {
		return ""
	}
	return s
}

// quoteJSON writes s as a JSON string the way Json.NET does: no HTML
// escaping.
func quoteJSON(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return string(bytes.TrimSuffix(buf.Bytes(), []byte("\n")))
}

// lineIndent is the whitespace between the start of the line holding
// data[pos] and pos, or "" when anything else precedes pos on its line.
func lineIndent(data []byte, pos int) string {
	i := pos
	for i > 0 && (data[i-1] == ' ' || data[i-1] == '\t') {
		i--
	}
	if i > 0 && data[i-1] != '\n' {
		return ""
	}
	return string(data[i:pos])
}

// newline is the line ending data uses.
func newline(data []byte) string {
	if bytes.Contains(data, []byte("\r\n")) {
		return "\r\n"
	}
	return "\n"
}
