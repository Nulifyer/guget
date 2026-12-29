package msbuild

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// Site is a place in a project file where a value is written: the text of
// an attribute, or of an element with no child elements. Editing that text
// changes the value; nothing else needs to change with it.
type Site struct {
	File string
	// Start, TagEnd and InnerEnd are the element's byte offsets in File:
	// where its start tag begins and ends, and where its end tag begins.
	Start, TagEnd, InnerEnd int
	// Attribute names the attribute holding the text, or is empty for the
	// element's own text.
	Attribute string
	// Text is the written text, without surrounding whitespace.
	Text string
	// Property names the property the element defines, or is empty for
	// item metadata such as a PackageReference's Version.
	Property string
}

// Key identifies the site within its file.
func (s Site) Key() string {
	return fmt.Sprintf("%s\x00%d\x00%s", s.File, s.Start, strings.ToLower(s.Attribute))
}

// origin is where a value may come from: every site whose text it may be,
// or why it is not written anywhere. A value with an empty why and no
// sites is empty.
type origin struct {
	sites []Site
	why   string // set when a possibility is computed or not written in a file
	// undecided is set when the sites are several definitions of a property
	// and static evaluation cannot tell which applies.
	undecided string
}

// union is the origin of a value that is either a's or b's.
func (a origin) union(b origin) origin {
	out := origin{sites: slices.Clone(a.sites), why: a.why, undecided: cmp.Or(a.undecided, b.undecided)}
	for _, site := range b.sites {
		if !slices.ContainsFunc(out.sites, func(s Site) bool { return s.Key() == site.Key() }) {
			out.sites = append(out.sites, site)
		}
	}
	if out.why == "" {
		out.why = b.why
	}
	return out
}

// originOf says where raw, written in file at element (in attribute, or
// in its text when attribute is empty), takes its value from: that text
// when it is literal, the sites of a property when it is exactly one
// $(Property) reference, and otherwise nothing, with the reason.
func (e *evaluator) originOf(file string, element *node, attribute, raw string) origin {
	text := strings.TrimSpace(raw)
	if text == "" {
		return origin{}
	}
	if !strings.ContainsAny(text, "$@%") {
		if attribute == "" && len(element.children) != 0 {
			return origin{why: fmt.Sprintf("%s in %s has child elements", element.name, filepath.Base(file))}
		}
		site := Site{File: file, Start: element.start, TagEnd: element.tagEnd, InnerEnd: element.innerEnd, Attribute: attribute, Text: text}
		return origin{sites: []Site{site}}
	}
	name, ok := propertyReference(text)
	if !ok {
		return origin{why: fmt.Sprintf("%q in %s is computed", text, filepath.Base(file))}
	}
	if _, reserved := e.scope(file).reserved(name); reserved {
		return origin{why: fmt.Sprintf("$(%s) is a reserved MSBuild property", name)}
	}
	if _, global := e.global(name); global {
		return origin{why: fmt.Sprintf("$(%s) is set for the whole build, not in a file", name)}
	}
	if decidesBuild(name) {
		return origin{why: fmt.Sprintf("$(%s) also decides how the project builds", name)}
	}
	if p, ok := e.props[strings.ToLower(name)]; ok && (p.set || p.assigned) {
		// A definition under a condition static evaluation cannot decide
		// is still where the version is written; where it does not apply,
		// the property is empty and no version is written at all.
		o := p.origin
		if len(o.sites) > 1 && o.undecided == "" {
			var files []string
			for _, site := range o.sites {
				files = appendUnique(files, filepath.Base(site.File))
			}
			o.undecided = fmt.Sprintf("$(%s) has %d definitions in %s, and guget cannot tell which applies", name, len(o.sites), strings.Join(files, " and "))
		}
		return o
	}
	return origin{why: fmt.Sprintf("no project file defines $(%s)", name)}
}

// propertyReference returns Name when text is exactly $(Name).
func propertyReference(text string) (string, bool) {
	if !strings.HasPrefix(text, "$(") || !strings.HasSuffix(text, ")") || matchParen(text, 1) != len(text)-1 {
		return "", false
	}
	name := strings.TrimSpace(text[2 : len(text)-1])
	return name, isPropertyName(name)
}

// decidesBuild reports whether MSBuild, the SDK or NuGet read the property
// by name to decide what the project builds or where its files are: its
// frameworks and runtimes, or a property OwnershipProperty names. Writing
// a package version there would change the build, not just the package.
func decidesBuild(name string) bool {
	switch strings.ToLower(name) {
	case "targetframework", "targetframeworks", "targetframeworkversion", "targetframeworkidentifier",
		"runtimeidentifier", "runtimeidentifiers", "platform", "configuration":
		return true
	}
	return OwnershipProperty(name)
}

// propertySite is the origin of a property element's own text, which
// names the property it defines.
func (e *evaluator) propertyOrigin(file string, element *node) origin {
	o := e.originOf(file, element, "", element.propertyText())
	if len(o.sites) == 1 && o.sites[0].File == file && o.sites[0].Start == element.start {
		o.sites[0].Property = element.name
	}
	return o
}
