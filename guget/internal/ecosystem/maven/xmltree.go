package maven

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"
)

// xmlNode is one element of a POM with the byte range of its content, so an
// edit can replace a <version> text without re-serializing the document.
type xmlNode struct {
	name     string
	children []*xmlNode
	text     string // direct character data, trimmed
	start    int    // first byte after the start tag
	end      int    // first byte of the end tag
	// tagStart is the '<' of the start tag and tagEnd the byte after the
	// end tag's '>' (after "/>" for an empty-element tag).
	tagStart, tagEnd int
}

func (n *xmlNode) child(name string) *xmlNode {
	if n == nil {
		return nil
	}
	for _, c := range n.children {
		if c.name == name {
			return c
		}
	}
	return nil
}

func (n *xmlNode) all(name string) []*xmlNode {
	if n == nil {
		return nil
	}
	var out []*xmlNode
	for _, c := range n.children {
		if c.name == name {
			out = append(out, c)
		}
	}
	return out
}

// path follows child names from n.
func (n *xmlNode) path(names ...string) *xmlNode {
	for _, name := range names {
		n = n.child(name)
	}
	return n
}

func (n *xmlNode) childText(name string) string {
	if c := n.child(name); c != nil {
		return c.text
	}
	return ""
}

var xmlEncoding = regexp.MustCompile(`^\s*<\?xml[^>]*?\sencoding\s*=\s*["']([A-Za-z0-9._\-]+)["']`)

// windows1252 maps bytes 0x80-0x9F, where Windows-1252 differs from
// ISO-8859-1; the bytes it leaves undefined stay as their Latin-1 control
// characters.
var windows1252 = [32]rune{
	0x20AC, 0x81, 0x201A, 0x0192, 0x201E, 0x2026, 0x2020, 0x2021, 0x02C6, 0x2030, 0x0160, 0x2039, 0x0152, 0x8D, 0x017D, 0x8F,
	0x90, 0x2018, 0x2019, 0x201C, 0x201D, 0x2022, 0x2013, 0x2014, 0x02DC, 0x2122, 0x0161, 0x203A, 0x0153, 0x9D, 0x017E, 0x0178,
}

// toUTF8 converts an XML document that declares a single-byte encoding
// (ISO-8859-1, Windows-1252) to UTF-8, and returns for each byte offset of
// the result the offset in data it came from, so positions found in the
// UTF-8 text can be mapped back. UTF-8, US-ASCII, and undeclared documents
// come back unchanged with a nil map.
func toUTF8(data []byte) ([]byte, []int, error) {
	m := xmlEncoding.FindSubmatch(data)
	if m == nil {
		return data, nil, nil
	}
	var table *[32]rune
	switch strings.ToLower(string(m[1])) {
	case "utf-8", "utf8", "us-ascii", "ascii":
		return data, nil, nil
	case "iso-8859-1", "iso8859-1", "latin1", "latin-1", "l1", "iso_8859-1":
	case "windows-1252", "cp1252", "x-cp1252":
		table = &windows1252
	default:
		return nil, nil, fmt.Errorf("unsupported XML encoding %q", m[1])
	}
	out := make([]byte, 0, len(data)+len(data)/8)
	back := make([]int, 0, cap(out)+1)
	var buf [utf8.UTFMax]byte
	for i, b := range data {
		r := rune(b)
		if table != nil && b >= 0x80 && b <= 0x9F {
			r = table[b-0x80]
		}
		n := utf8.EncodeRune(buf[:], r)
		out = append(out, buf[:n]...)
		for range n {
			back = append(back, i)
		}
	}
	return out, append(back, len(data)), nil
}

// newXMLDecoder decodes data, which toUTF8 has already made UTF-8, whatever
// encoding its prolog declares.
func newXMLDecoder(data []byte) *xml.Decoder {
	d := xml.NewDecoder(bytes.NewReader(data))
	d.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil }
	return d
}

// parseXML reads data into an element tree. Offsets are bytes of data, even
// for a document in a single-byte encoding, which is parsed as UTF-8.
func parseXML(data []byte) (*xmlNode, error) {
	text, back, err := toUTF8(data)
	if err != nil {
		return nil, err
	}
	root, err := parseUTF8XML(text)
	if err != nil || back == nil {
		return root, err
	}
	var remap func(*xmlNode)
	remap = func(n *xmlNode) {
		n.start, n.end = back[n.start], back[n.end]
		n.tagStart, n.tagEnd = back[n.tagStart], back[n.tagEnd]
		for _, c := range n.children {
			remap(c)
		}
	}
	remap(root)
	return root, nil
}

func parseUTF8XML(data []byte) (*xmlNode, error) {
	d := newXMLDecoder(data)
	var stack []*xmlNode
	var root *xmlNode
	prev := d.InputOffset()
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			n := &xmlNode{name: t.Name.Local, start: int(d.InputOffset()), tagStart: int(prev)}
			if len(stack) > 0 {
				parent := stack[len(stack)-1]
				parent.children = append(parent.children, n)
			} else if root == nil {
				root = n
			}
			stack = append(stack, n)
		case xml.EndElement:
			n := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			n.end = int(prev)
			n.tagEnd = int(d.InputOffset())
			n.text = string(bytes.TrimSpace([]byte(n.text)))
		case xml.CharData:
			if len(stack) > 0 {
				stack[len(stack)-1].text += string(t)
			}
		}
		prev = d.InputOffset()
	}
	if root == nil {
		return nil, errors.New("no root element")
	}
	return root, nil
}

// replaceText replaces the text of n, which must currently read old, keeping
// the whitespace around it and every other byte of data.
func replaceText(data []byte, n *xmlNode, old, replacement string) ([]byte, error) {
	raw := data[n.start:n.end]
	trimmed := bytes.TrimSpace(raw)
	if string(trimmed) != old || n.text != old {
		return nil, fmt.Errorf("<%s> changed since it was read (found %q, expected %q)", n.name, trimmed, old)
	}
	at := n.start + bytes.Index(raw, trimmed)
	return splice(data, at, at+len(trimmed), replacement), nil
}

func splice(data []byte, start, end int, replacement string) []byte {
	out := make([]byte, 0, len(data)-(end-start)+len(replacement))
	out = append(out, data[:start]...)
	out = append(out, replacement...)
	return append(out, data[end:]...)
}
