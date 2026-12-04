package npm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// The functions in this file edit a package.json as text: each changes the
// bytes of one member and leaves every other byte as it was, so the file
// keeps its indentation, line endings, key order, and formatting.

// jsonObject is the position of one object in a JSON document and of its
// members.
type jsonObject struct {
	open, close int // offsets of { and }
	members     []jsonMember
}

type jsonMember struct {
	key        string
	keyStart   int // offset of the key's opening quote
	keyEnd     int // offset just past the key's closing quote
	valueStart int
	valueEnd   int
}

// parseJSONObject reads the object starting at data[at], which must be {.
func parseJSONObject(data []byte, at int) (jsonObject, error) {
	s := &jsonScanner{data: data, pos: at}
	if at >= len(data) || data[at] != '{' {
		return jsonObject{}, errors.New("not an object")
	}
	obj := jsonObject{open: at}
	s.pos++
	for {
		s.space()
		if s.pos >= len(data) {
			return jsonObject{}, errors.New("unterminated object")
		}
		if data[s.pos] == '}' {
			obj.close = s.pos
			return obj, nil
		}
		var m jsonMember
		m.keyStart = s.pos
		if err := s.str(); err != nil {
			return jsonObject{}, err
		}
		m.keyEnd = s.pos
		key, err := strconv.Unquote(string(data[m.keyStart:m.keyEnd]))
		if err != nil {
			if json.Unmarshal(data[m.keyStart:m.keyEnd], &key) != nil {
				return jsonObject{}, fmt.Errorf("bad key at %d", m.keyStart)
			}
		}
		m.key = key
		s.space()
		if s.pos >= len(data) || data[s.pos] != ':' {
			return jsonObject{}, errors.New("expected :")
		}
		s.pos++
		s.space()
		if m.valueStart, m.valueEnd, err = s.value(); err != nil {
			return jsonObject{}, err
		}
		obj.members = append(obj.members, m)
		s.space()
		if s.pos < len(data) && data[s.pos] == ',' {
			s.pos++
		}
	}
}

// member returns the index of the last member named key, as JSON.parse
// keeps the last of duplicate keys, or -1.
func (o jsonObject) member(key string) int {
	for i := len(o.members) - 1; i >= 0; i-- {
		if o.members[i].key == key {
			return i
		}
	}
	return -1
}

// jsonRoot reads the document's top-level object.
func jsonRoot(data []byte) (jsonObject, error) {
	s := &jsonScanner{data: data}
	s.space()
	return parseJSONObject(data, s.pos)
}

// jsonObjectAt finds the object at path (keys from the root). ok is false
// when a key is missing or names something other than an object.
func jsonObjectAt(data []byte, path ...string) (jsonObject, bool) {
	obj, err := jsonRoot(data)
	if err != nil {
		return jsonObject{}, false
	}
	for _, key := range path {
		i := obj.member(key)
		if i < 0 {
			return jsonObject{}, false
		}
		if obj, err = parseJSONObject(data, obj.members[i].valueStart); err != nil {
			return jsonObject{}, false
		}
	}
	return obj, true
}

// jsonStyle is how a document lays out its objects.
type jsonStyle struct {
	newline string // "\n" or "\r\n"
	unit    string // one level of indentation
	colon   string // between a key and its value, colon included
}

func detectJSONStyle(data []byte) jsonStyle {
	st := jsonStyle{newline: "\n", unit: "  ", colon: ": "}
	if bytes.Contains(data, []byte("\r\n")) {
		st.newline = "\r\n"
	}
	if root, err := jsonRoot(data); err == nil && len(root.members) > 0 {
		m := root.members[0]
		if indent, ok := lineIndent(data, root.open, m.keyStart); ok && indent != "" {
			st.unit = indent
		}
		st.colon = string(data[m.keyEnd:m.valueStart])
	}
	return st
}

// lineIndent is the whitespace between the last line break before pos and
// pos, when a line break lies between from and pos.
func lineIndent(data []byte, from, pos int) (string, bool) {
	gap := data[from+1 : pos]
	nl := bytes.LastIndexByte(gap, '\n')
	if nl < 0 {
		return "", false
	}
	return string(gap[nl+1:]), true
}

// indentOfLine is the leading whitespace of the line holding pos.
func indentOfLine(data []byte, pos int) string {
	start := bytes.LastIndexByte(data[:pos], '\n') + 1
	end := start
	for end < len(data) && (data[end] == ' ' || data[end] == '\t') {
		end++
	}
	return string(data[start:end])
}

func splice(data []byte, start, end int, text string) []byte {
	out := make([]byte, 0, len(data)-(end-start)+len(text))
	out = append(out, data[:start]...)
	out = append(out, text...)
	return append(out, data[end:]...)
}

// jsonQuote encodes s as a JSON string the way JSON.stringify does.
func jsonQuote(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimRight(b.String(), "\n")
}

// jsonDeleteMember removes member i of obj with its separator, keeping the
// layout of the members around it.
func jsonDeleteMember(data []byte, obj jsonObject, i int) []byte {
	m := obj.members[i]
	switch {
	case len(obj.members) == 1:
		// The object becomes empty: {}.
		return splice(data, obj.open+1, obj.close, "")
	case i < len(obj.members)-1:
		// Up to the next member, which takes over this member's indent.
		return splice(data, m.keyStart, obj.members[i+1].keyStart, "")
	default:
		// From the end of the previous member, taking its comma.
		return splice(data, obj.members[i-1].valueEnd, m.valueEnd, "")
	}
}

// jsonInsertMember adds "key": rawValue to obj, before the first member
// that sorts after key when before is set (the package manager's sort), or
// last otherwise. A member written into an empty object goes on its own
// line, indented one level deeper than the object.
func jsonInsertMember(data []byte, obj jsonObject, key, rawValue string, before func(existing string) bool, st jsonStyle) []byte {
	quoted := jsonQuote(key)
	if len(obj.members) == 0 {
		outer := indentOfLine(data, obj.open)
		text := "{" + st.newline + outer + st.unit + quoted + st.colon + rawValue + st.newline + outer + "}"
		return splice(data, obj.open, obj.close+1, text)
	}
	colon := string(data[obj.members[0].keyEnd:obj.members[0].valueStart])
	at := len(obj.members)
	if before != nil {
		for i, m := range obj.members {
			if before(m.key) {
				at = i
				break
			}
		}
	}
	if at < len(obj.members) {
		next := obj.members[at]
		prevEnd := obj.open + 1
		if at > 0 {
			prevEnd = obj.members[at-1].valueEnd
		}
		// The whitespace before next, after any comma.
		gap := data[prevEnd:next.keyStart]
		if comma := bytes.IndexByte(gap, ','); comma >= 0 {
			gap = gap[comma+1:]
		}
		return splice(data, next.keyStart, next.keyStart, quoted+colon+rawValue+","+string(gap))
	}
	last := obj.members[len(obj.members)-1]
	prevEnd := obj.open + 1
	if len(obj.members) > 1 {
		prevEnd = obj.members[len(obj.members)-2].valueEnd
	}
	gap := data[prevEnd:last.keyStart]
	if comma := bytes.IndexByte(gap, ','); comma >= 0 {
		gap = gap[comma+1:]
	}
	return splice(data, last.valueEnd, last.valueEnd, ","+string(gap)+quoted+colon+rawValue)
}

// jsonNewObject is the text of an object holding one member, laid out as a
// member of an object whose members are indented by indent.
func jsonNewObject(indent, key, rawValue string, st jsonStyle) string {
	return "{" + st.newline + indent + st.unit + jsonQuote(key) + st.colon + rawValue + st.newline + indent + "}"
}

// memberIndent is the indentation of obj's members, or one level deeper
// than the line holding obj when it has none.
func memberIndent(data []byte, obj jsonObject, st jsonStyle) string {
	if len(obj.members) > 0 {
		if indent, ok := lineIndent(data, obj.open, obj.members[0].keyStart); ok {
			return indent
		}
	}
	return indentOfLine(data, obj.open) + st.unit
}
