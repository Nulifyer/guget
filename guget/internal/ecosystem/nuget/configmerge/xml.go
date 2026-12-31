// Package configmerge edits a web.config or app.config as NuGet does with what
// a package has for it: the fragment of a .transform file merged in or taken
// out, and the transforms of an .install.xdt or .uninstall.xdt file. The bytes
// are those NuGet writes, but for the line endings, which stay the file's.
package configmerge

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"
)

type kind int

const (
	document kind = iota
	element
	text
	comment
	instruction
)

type name struct{ space, local string }

type attribute struct {
	name
	prefix, value string
}

// isNamespace reports whether a declares a namespace.
func (a attribute) isNamespace() bool { return a.space == xmlnsSpace }

const xmlnsSpace = "http://www.w3.org/2000/xmlns/"

type node struct {
	kind   kind
	parent *node
	name
	prefix   string
	attrs    []attribute
	children []*node
	// full is set for an element written with an end tag of its own.
	full bool
	// text is that of a text, comment or instruction; an instruction's local
	// name is its target.
	text string
}

var (
	bom          = []byte("\xef\xbb\xbf")
	errNotSimple = errors.New("it has a DOCTYPE or a CDATA section")
)

// parse reads data as a document. It refuses what NuGet would read or write
// in a way this package does not follow.
func parse(data []byte) (*node, error) {
	data = bytes.TrimPrefix(data, bom)
	if !utf8.Valid(data) {
		return nil, errors.New("it is not UTF-8")
	}
	if bytes.Contains(data, []byte("<![CDATA[")) || bytes.Contains(data, []byte("<!DOCTYPE")) {
		return nil, errNotSimple
	}
	decoder := xml.NewDecoder(bytes.NewReader(data))
	root := &node{kind: document}
	at := root
	elements := 0
	for {
		token, err := decoder.RawToken()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		switch token := token.(type) {
		case xml.StartElement:
			n := &node{kind: element, parent: at, prefix: token.Name.Space, name: name{local: token.Name.Local}}
			n.full = data[decoder.InputOffset()-2] != '/'
			for _, a := range token.Attr {
				if strings.ContainsAny(a.Value, "\t\r\n") {
					return nil, fmt.Errorf("the %s of a %s has a line break or a tab", a.Name.Local, n.local)
				}
				n.attrs = append(n.attrs, attribute{name{local: a.Name.Local}, a.Name.Space, a.Value})
			}
			for i := range n.attrs {
				a := &n.attrs[i]
				if a.prefix == "xmlns" || a.prefix == "" && a.local == "xmlns" {
					a.space = xmlnsSpace
				}
			}
			at.children = append(at.children, n)
			at = n
			for i := range n.attrs {
				if a := &n.attrs[i]; a.prefix != "" && a.space == "" {
					space, ok := n.lookup(a.prefix)
					if !ok {
						return nil, fmt.Errorf("the prefix %s has no namespace", a.prefix)
					}
					a.space = space
				}
				if slices.ContainsFunc(n.attrs[:i], func(o attribute) bool { return o.name == n.attrs[i].name }) {
					return nil, fmt.Errorf("a %s has %s twice", n.local, n.attrs[i].local)
				}
			}
			space, ok := n.lookup(n.prefix)
			if !ok {
				return nil, fmt.Errorf("the prefix %s has no namespace", n.prefix)
			}
			n.space = space
			if at.parent == root {
				elements++
			}
		case xml.EndElement:
			if at == root || at.prefix != token.Name.Space || at.local != token.Name.Local {
				return nil, fmt.Errorf("an end tag of %s is out of place", token.Name.Local)
			}
			at = at.parent
		case xml.CharData:
			if bytes.IndexByte(token, '\r') >= 0 {
				return nil, errors.New("it has a carriage return written as a character reference")
			}
			at.add(&node{kind: text, text: string(token)})
		case xml.Comment:
			// An XML reader gives each line ending as a line feed.
			at.add(&node{kind: comment, text: lineEnds.Replace(string(token))})
		case xml.ProcInst:
			at.add(&node{kind: instruction, name: name{local: token.Target}, text: string(token.Inst)})
		default:
			return nil, errNotSimple
		}
	}
	if at != root || elements != 1 {
		return nil, errors.New("it is not one XML element")
	}
	return root, nil
}

func (n *node) add(child *node) {
	child.parent = n
	n.children = append(n.children, child)
}

func (n *node) insert(at int, child *node) {
	child.parent = n
	n.children = slices.Insert(n.children, at, child)
}

func (n *node) index() int { return slices.Index(n.parent.children, n) }

func (n *node) remove() {
	n.parent.children = slices.Delete(n.parent.children, n.index(), n.index()+1)
	if len(n.parent.children) == 0 {
		n.parent.full = false
	}
	n.parent = nil
}

func (n *node) root() *node {
	return n.children[slices.IndexFunc(n.children, func(c *node) bool { return c.kind == element })]
}

func (n *node) elements() []*node {
	var out []*node
	for _, c := range n.children {
		if c.kind == element {
			out = append(out, c)
		}
	}
	return out
}

func (n *node) attr(want name) (string, bool) {
	for _, a := range n.attrs {
		if a.name == want {
			return a.value, true
		}
	}
	return "", false
}

// lookup is the namespace of prefix at n.
func (n *node) lookup(prefix string) (string, bool) {
	if prefix == "xml" {
		return "http://www.w3.org/XML/1998/namespace", true
	}
	for ; n != nil; n = n.parent {
		for _, a := range n.attrs {
			if a.isNamespace() && (a.prefix == "xmlns" && a.local == prefix || a.prefix == "" && prefix == "") {
				return a.value, true
			}
		}
	}
	return "", prefix == ""
}

func (n *node) clone() *node {
	out := *n
	out.parent, out.children, out.attrs = nil, nil, slices.Clone(n.attrs)
	for _, c := range n.children {
		out.add(c.clone())
	}
	return &out
}

// writer writes a document with NuGet's indentation, two spaces a level.
type writer struct {
	bytes.Buffer
	level int
	// plain are the places in it of the line feeds that stay one.
	plain []int
	// rawComments is set for a writer that leaves the lines of a comment.
	rawComments bool
}

func (w *writer) line(level int) {
	w.WriteByte('\n')
	for range level {
		w.WriteString("  ")
	}
}

var (
	lineEnds    = strings.NewReplacer("\r\n", "\n", "\r", "\n")
	textEscapes = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	attrEscapes = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
)

// open writes n's start tag without its end, with the namespace n has when
// its place does not give it.
func (w *writer) open(n *node) {
	w.WriteString("<" + n.tag())
	for _, a := range n.attrs {
		w.WriteByte(' ')
		if a.prefix != "" {
			w.WriteString(a.prefix + ":")
		}
		w.WriteString(a.local + `="` + attrEscapes.Replace(a.value) + `"`)
	}
	if space, _ := n.lookup(n.prefix); space != n.space {
		declared := attribute{name{xmlnsSpace, "xmlns"}, "", n.space}
		if n.prefix != "" {
			declared = attribute{name{xmlnsSpace, n.prefix}, "xmlns", n.space}
			w.WriteString(" xmlns:" + n.prefix)
		} else {
			w.WriteString(" xmlns")
		}
		w.WriteString(`="` + attrEscapes.Replace(n.space) + `"`)
		n.attrs = append(n.attrs, declared) // for those in it
	}
}

func (n *node) tag() string {
	if n.prefix != "" {
		return n.prefix + ":" + n.local
	}
	return n.local
}

func (w *writer) misc(n *node) {
	switch n.kind {
	case comment:
		w.WriteString("<!--")
		for i := range len(n.text) {
			if n.text[i] == '\n' && w.rawComments {
				w.plain = append(w.plain, w.Len()+i)
			}
		}
		w.WriteString(n.text + "-->")
	case instruction:
		w.WriteString("<?" + n.local)
		if n.text != "" {
			w.WriteString(" " + n.text)
		}
		w.WriteString("?>")
	}
}

// finish is what was written, with the line endings and the byte order mark
// it gets.
func (w *writer) finish(like []byte, mark bool) []byte {
	out := w.Bytes()
	if bytes.Contains(like, []byte("\r\n")) {
		var ended []byte
		for i, b := range out {
			if b == '\n' && !slices.Contains(w.plain, i) {
				ended = append(ended, '\r')
			}
			ended = append(ended, b)
		}
		out = ended
	}
	if mark {
		out = append(slices.Clone(bom), out...)
	}
	return out
}

// declaration takes an XML declaration off doc: its version, and what comes
// after. It refuses an encoding other than UTF-8.
func (n *node) declaration() (string, bool, error) {
	at := slices.IndexFunc(n.children, func(c *node) bool { return c.kind == instruction && c.local == "xml" })
	if at < 0 {
		return "", false, nil
	}
	fields := map[string]string{}
	for _, field := range strings.Fields(n.children[at].text) {
		key, value, _ := strings.Cut(field, "=")
		fields[key] = strings.Trim(value, `"'`)
	}
	n.children[at].remove()
	if e, ok := fields["encoding"]; at != 0 || fields["version"] != "1.0" || ok && !strings.EqualFold(e, "utf-8") {
		return "", false, errors.New("its XML declaration is not of version 1.0 in UTF-8")
	}
	out := `version="1.0"`
	for _, key := range []string{"encoding", "standalone"} {
		if value, ok := fields[key]; ok {
			out += " " + key + `="` + value + `"`
		}
	}
	return out, true, nil
}
