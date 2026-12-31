package configmerge

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

const xdtSpace = "http://schemas.microsoft.com/XML-Document-Transform"

// Transform is the config file in data after the transforms of an .xdt file:
// Insert, InsertIfMissing and Remove, of elements located by name, by Match or
// by one of two forms of Condition. It refuses any other, naming it.
func Transform(data, xdt []byte) ([]byte, error) {
	doc, err := parse(data)
	if err != nil {
		return nil, err
	}
	transforms, err := parse(xdt)
	if err != nil {
		return nil, fmt.Errorf("the package's file: %w", err)
	}
	if doc, err = plain(doc); err != nil {
		return nil, err
	}
	if transforms, err = plain(transforms); err != nil {
		return nil, fmt.Errorf("the package's file: %w", err)
	}
	if err := transformAll(doc, nil, transforms); err != nil {
		return nil, err
	}
	return saveIndented(data, doc)
}

// plain is n without the text that is only white space.
func plain(n *node) (*node, error) {
	for _, c := range slices.Clone(n.children) {
		switch {
		case c.kind == text && strings.TrimSpace(c.text) == "":
			full := n.full
			c.remove()
			n.full = full
		case c.kind == element:
			if slices.ContainsFunc(c.attrs, func(a attribute) bool { return a.prefix == "xml" }) {
				return nil, fmt.Errorf("a %s has an xml: attribute", c.local)
			}
			if _, err := plain(c); err != nil {
				return nil, err
			}
		}
	}
	return n, nil
}

// step is one element of a transform's path.
type step struct {
	name
	is func(*node) bool // nil for any
}

func (s step) in(parents []*node) []*node {
	var out []*node
	for _, p := range parents {
		for _, c := range p.children {
			if c.kind == element && c.name == s.name && (s.is == nil || s.is(c)) {
				out = append(out, c)
			}
		}
	}
	return out
}

func find(doc *node, path []step) []*node {
	at := []*node{doc}
	for _, s := range path {
		at = s.in(at)
	}
	return at
}

// transformAll does the transforms of the elements in parent, whose path is
// path, each before those in it.
func transformAll(doc *node, path []step, parent *node) error {
	for _, n := range parent.elements() {
		if n.prefix != "" {
			return fmt.Errorf("guget does not do %s:%s", n.prefix, n.local)
		}
		transform, locator := "", ""
		for _, a := range n.attrs {
			switch {
			case a.space == xdtSpace && a.local == "Transform":
				transform = a.value
			case a.space == xdtSpace && a.local == "Locator":
				locator = a.value
			case a.prefix != "" && !a.isNamespace():
				return fmt.Errorf("guget does not do %s:%s", a.prefix, a.local)
			}
		}
		is, err := locate(n, locator)
		if err != nil {
			return err
		}
		own := append(slices.Clone(path), step{n.name, is})
		if transform != "" {
			if err := apply(doc, own, n, transform); err != nil {
				return err
			}
		}
		if err := transformAll(doc, own, n); err != nil {
			return err
		}
	}
	return nil
}

func apply(doc *node, path []step, n *node, transform string) error {
	kind := strings.TrimSpace(strings.TrimSuffix(strings.ReplaceAll(transform, " ", ""), "()"))
	switch kind {
	case "Remove":
		if found := find(doc, path); len(found) > 0 {
			parent := found[0].parent
			found[0].remove()
			parent.full = true
		}
	case "Insert", "InsertIfMissing":
		parents := find(doc, path[:len(path)-1])
		if len(parents) == 0 || parents[0] == doc {
			return fmt.Errorf("it has no %s for a %s", path[max(len(path)-2, 0)].local, n.local)
		}
		if kind == "InsertIfMissing" && len(find(doc, path)) > 0 {
			return nil
		}
		parents[0].add(scrubbed(n))
	default:
		return fmt.Errorf("guget does not do the transform %s", transform)
	}
	return nil
}

// scrubbed is a copy of n without what the transforms need: the attributes of
// theirs, and the namespaces.
func scrubbed(n *node) *node {
	out := n.clone()
	var scrub func(*node)
	scrub = func(n *node) {
		n.attrs = slices.DeleteFunc(n.attrs, func(a attribute) bool { return a.space == xdtSpace || a.isNamespace() })
		for _, c := range n.children {
			scrub(c)
		}
	}
	scrub(out)
	return out
}

var (
	matchForm  = regexp.MustCompile(`^\s*Match\s*\(([^()]*)\)\s*$`)
	childForm  = regexp.MustCompile(`^\s*Condition\s*\(\s*\./(_defaultNamespace:)?([\pL_][\pL\pN_.-]*)/@([\pL_][\pL\pN_.-]*)\s*=\s*'([^'()]*)'\s*\)\s*$`)
	emptyForm  = regexp.MustCompile(`^\s*Condition\s*\(\s*count\s*\(\s*child::\*\s*\)\s*=\s*0\s*\)\s*$`)
	quotedText = regexp.MustCompile(`['"]`)
)

// locate is the condition of n's locator.
func locate(n *node, locator string) (func(*node) bool, error) {
	if locator == "" {
		return nil, nil
	}
	if match := matchForm.FindStringSubmatch(locator); match != nil {
		want := map[name]string{}
		for _, key := range strings.Split(match[1], ",") {
			key := name{local: strings.TrimSpace(key)}
			value, ok := n.attr(key)
			if !ok || quotedText.MatchString(value) {
				return nil, fmt.Errorf("guget does not do the locator %s", locator)
			}
			want[key] = value
		}
		return func(c *node) bool {
			for key, value := range want {
				if got, ok := c.attr(key); !ok || got != value {
					return false
				}
			}
			return true
		}, nil
	}
	if match := childForm.FindStringSubmatch(locator); match != nil {
		child := name{local: match[2]}
		if match[1] != "" {
			child.space, _ = n.lookup("")
		}
		return func(c *node) bool {
			return slices.ContainsFunc(c.elements(), func(e *node) bool {
				value, ok := e.attr(name{local: match[3]})
				return e.name == child && ok && value == match[4]
			})
		}, nil
	}
	if emptyForm.MatchString(locator) {
		return func(c *node) bool { return len(c.elements()) == 0 }, nil
	}
	return nil, fmt.Errorf("guget does not do the locator %s", locator)
}

// saveIndented writes doc as XmlTextWriter does with Formatting.Indented: a
// line for each element, but in one that has text. It leaves the line feeds of
// comments as they are.
func saveIndented(like []byte, doc *node) ([]byte, error) {
	declared, ok, err := doc.declaration()
	if err != nil {
		return nil, err
	}
	w := &writer{rawComments: true}
	if ok {
		w.WriteString("<?xml " + declared + "?>")
	}
	for _, c := range doc.children {
		if w.Len() > 0 {
			w.line(0)
		}
		if c.kind == element {
			w.indented(c, false)
		} else {
			w.misc(c)
		}
	}
	return w.finish(like, strings.Contains(declared, "encoding=")), nil
}

// indented writes n, in an element that has text before n when mixed.
func (w *writer) indented(n *node, mixed bool) {
	w.open(n)
	if len(n.children) == 0 && !n.full {
		w.WriteString(" />")
		return
	}
	w.WriteByte('>')
	w.level++
	for _, c := range n.children {
		if c.kind == text {
			w.WriteString(textEscapes.Replace(c.text))
			mixed = true
			continue
		}
		if !mixed {
			w.line(w.level)
		}
		if c.kind == element {
			w.indented(c, mixed)
		} else {
			w.misc(c)
		}
	}
	w.level--
	if !mixed {
		w.line(w.level)
	}
	w.WriteString("</" + n.tag() + ">")
}
