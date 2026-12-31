package configmerge

import (
	"fmt"
	"slices"
	"strings"
)

// Merge is the config file in data with the fragment of a .transform file
// merged into it. A nil data is a file that does not exist yet.
func Merge(data, fragment []byte) ([]byte, error) {
	if data == nil {
		part, err := parse(fragment)
		if err != nil {
			return nil, fmt.Errorf("the package's file: %w", err)
		}
		data = []byte("<" + part.root().local + " />")
	}
	doc, part, err := parseBoth(data, fragment)
	if err != nil {
		return nil, err
	}
	if err := merge(doc.root(), part.root()); err != nil {
		return nil, err
	}
	return save(data, doc)
}

// Remove is the config file in data without the fragment of a .transform
// file, but for what the fragments of the other packages have too.
func Remove(data, fragment []byte, others [][]byte) ([]byte, error) {
	doc, part, err := parseBoth(data, fragment)
	if err != nil {
		return nil, err
	}
	kept := &node{kind: element, name: part.root().name, prefix: part.root().prefix}
	for _, other := range others {
		_, o, err := parseBoth(data, other)
		if err != nil {
			return nil, err
		}
		if err := merge(kept, o.root()); err != nil {
			return nil, err
		}
	}
	if err := except(part.root(), kept); err != nil {
		return nil, err
	}
	if err := except(doc.root(), part.root()); err != nil {
		return nil, err
	}
	return save(data, doc)
}

func parseBoth(data, fragment []byte) (doc, part *node, err error) {
	if doc, err = parse(data); err != nil {
		return nil, nil, err
	}
	if part, err = parse(fragment); err != nil {
		return nil, nil, fmt.Errorf("the package's file: %w", err)
	}
	if doc.root().name != part.root().name {
		return nil, nil, fmt.Errorf("its root is %s, not the package's %s", doc.root().local, part.root().local)
	}
	return doc, part, nil
}

// merge adds to source the attributes and the elements of part that it lacks
// (XElementExtensions.MergeWith).
func merge(source, part *node) error {
	for _, a := range part.attrs {
		if _, ok := source.attr(a.name); !ok {
			source.attrs = append(source.attrs, a)
		}
	}
	var comments []*node
	put := func(before *node) {
		for _, c := range comments {
			before.parent.insert(before.index(), c.clone())
		}
		comments = nil
	}
	for _, c := range part.children {
		if c.kind == comment {
			comments = append(comments, c)
		}
		if c.kind != element {
			continue
		}
		like, err := closest(source, c, len(comments) > 0)
		if err != nil {
			return err
		}
		if like != nil {
			put(like)
			if !conflict(like, c) {
				if err := merge(like, c); err != nil {
					return err
				}
				continue
			}
		}
		added := c.clone()
		if c.name == (name{local: "configSections"}) {
			// Those before it stay for the next element.
			source.insert(0, added)
			continue
		}
		source.add(added)
		put(added)
	}
	for _, c := range comments {
		source.add(c.clone())
	}
	return nil
}

// except takes from source the attributes, comments and elements that part
// has too (XElementExtensions.Except). It takes them from part as well.
func except(source, part *node) error {
	source.attrs = slices.DeleteFunc(source.attrs, func(a attribute) bool {
		value, ok := part.attr(a.name)
		return ok && value == a.value
	})
	for _, c := range slices.Clone(source.children) {
		switch c.kind {
		case comment:
			if slices.ContainsFunc(part.children, func(p *node) bool { return p.kind == comment && p.text == c.text }) {
				c.remove()
			}
		case element:
			like, err := closest(part, c, false)
			if err != nil {
				return err
			}
			if like == nil || conflict(c, like) {
				continue
			}
			if err := except(c, like); err != nil {
				return err
			}
			if len(c.attrs) == 0 && len(c.elements()) == 0 {
				c.remove()
				like.remove()
			}
		}
	}
	return nil
}

// closest is the element of source with target's name that has the most of
// target's attributes, by value and then by name, nil when there is none.
// NuGet's choice between equals is the first one only among 16 elements or
// fewer: closest refuses when which one it is matters, always so with placed.
func closest(source, target *node, placed bool) (*node, error) {
	var best *node
	most, count, ties := [2]int{-1, -1}, 0, 0
	for _, c := range source.children {
		if c.kind != element || c.name != target.name {
			continue
		}
		count++
		var score [2]int
		for _, a := range c.attrs {
			if value, ok := target.attr(a.name); ok {
				score[1]++
				if value == a.value {
					score[0]++
				}
			}
		}
		switch slices.Compare(score[:], most[:]) {
		case 1:
			best, most, ties = c, score, 1
		case 0:
			ties++
		}
	}
	if count > 16 && ties > 1 && (placed || !conflict(best, target)) {
		return nil, fmt.Errorf("it has %d elements %s, and which of them the package's is like is not clear", count, target.local)
	}
	return best, nil
}

// conflict reports whether a and b have an attribute with different values.
func conflict(a, b *node) bool {
	return slices.ContainsFunc(b.attrs, func(attr attribute) bool {
		value, ok := a.attr(attr.name)
		return ok && value != attr.value
	})
}

// save writes doc as XDocument.Save does: it keeps the text, and gives an
// element with no text before it in its parent a line of its own.
func save(like []byte, doc *node) ([]byte, error) {
	declared, _, err := doc.declaration()
	if err != nil {
		return nil, err
	}
	w := &writer{}
	w.WriteString(`<?xml version="1.0" encoding="utf-8"`)
	if _, standalone, ok := strings.Cut(declared, " standalone="); ok {
		w.WriteString(" standalone=" + standalone)
	}
	w.WriteString("?>")
	spaced := false
	for _, c := range doc.children {
		if c.kind == text {
			w.WriteString(c.text)
			spaced = true
			continue
		}
		if !spaced {
			w.line(0)
		}
		if c.kind == element {
			w.mixed(c, false)
		} else {
			w.misc(c)
		}
	}
	return w.finish(like, true), nil
}

// mixed writes n, in an element that has text before n when mixed.
func (w *writer) mixed(n *node, mixed bool) {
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
			w.mixed(c, mixed)
		} else {
			w.misc(c)
		}
	}
	w.level--
	if !mixed && len(n.children) > 0 {
		w.line(w.level)
	}
	w.WriteString("</" + n.tag() + ">")
}
