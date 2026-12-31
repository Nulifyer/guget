package npm

import (
	"bytes"
	"encoding/json"
	"unicode/utf8"
)

// decodePackument reads a package document as json.Unmarshal into a
// packument does. Most of a document is fields guget does not read, and
// json.Unmarshal is slow to skip them; a valid document of the usual shape
// is scanned instead, copying only what guget reads. Anything else (a
// duplicate or differently cased field, an escaped key, a value of another
// type) goes to json.Unmarshal.
func decodePackument(data []byte) (*packument, error) {
	if json.Valid(data) {
		if doc, ok := scanPackument(data); ok {
			return doc, nil
		}
	}
	var doc packument
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	return &doc, nil
}

var (
	docFields     = []string{"name", "dist-tags", "versions", "time", "description", "license", "homepage", "repository", "author", "maintainers"}
	versionFields = []string{"deprecated", "dependencies", "optionalDependencies", "peerDependencies", "peerDependenciesMeta", "bundleDependencies", "bundledDependencies", "engines", "description", "license", "homepage", "repository", "author"}
)

// docScan scans one valid JSON document.
type docScan struct {
	data []byte
	i    int
	// copied holds the raw values kept, so they share a few allocations
	// and not the document's.
	copied []byte
}

func scanPackument(data []byte) (*packument, bool) {
	s := &docScan{data: data}
	s.space()
	doc := &packument{}
	seen := make([]bool, len(docFields))
	ok := s.object(docFields, seen, func(field int) bool {
		switch docFields[field] {
		case "name":
			return s.str(s.value(), &doc.Name)
		case "description":
			return s.str(s.value(), &doc.Description)
		case "dist-tags":
			return json.Unmarshal(s.value(), &doc.DistTags) == nil
		case "time":
			return json.Unmarshal(s.value(), &doc.Time) == nil
		case "license":
			doc.License = s.keep(s.value())
		case "homepage":
			doc.Homepage = s.keep(s.value())
		case "repository":
			doc.Repository = s.keep(s.value())
		case "author":
			doc.Author = s.keep(s.value())
		case "maintainers":
			doc.Maintainers = s.keep(s.value())
		case "versions":
			return s.versions(doc)
		}
		return true
	})
	return doc, ok
}

// versions reads the versions object at s.i into doc.
func (s *docScan) versions(doc *packument) bool {
	switch s.data[s.i] {
	case 'n':
		s.i += len("null") // leaves the map nil
		return true
	case '{':
	default:
		return false
	}
	doc.Versions = map[string]packumentVersion{}
	s.i++
	for {
		s.space()
		switch s.data[s.i] {
		case '}':
			s.i++
			return true
		case ',':
			s.i++
			s.space()
		}
		key, ok := s.plainKey()
		if !ok {
			return false
		}
		if _, dup := doc.Versions[key]; dup {
			return false
		}
		s.colon()
		var v packumentVersion
		switch s.data[s.i] {
		case 'n':
			s.i += len("null")
		case '{':
			if !s.version(&v) {
				return false
			}
		default:
			return false
		}
		doc.Versions[key] = v
	}
}

// version reads the version object at s.i into v.
func (s *docScan) version(v *packumentVersion) bool {
	var seen [16]bool
	return s.object(versionFields, seen[:len(versionFields)], func(field int) bool {
		switch versionFields[field] {
		case "deprecated":
			v.Deprecated = s.keep(s.value())
		case "dependencies":
			v.Dependencies = lazyStrings(s.keep(s.value()))
		case "optionalDependencies":
			v.OptionalDependencies = lazyStrings(s.keep(s.value()))
		case "peerDependencies":
			v.PeerDependencies = lazyStrings(s.keep(s.value()))
		case "peerDependenciesMeta":
			return json.Unmarshal(s.value(), &v.PeerDependenciesMeta) == nil
		case "bundleDependencies":
			v.BundleDependencies = s.keep(s.value())
		case "bundledDependencies":
			v.BundledDependencies = s.keep(s.value())
		case "engines":
			v.Engines = s.keep(s.value())
		case "description":
			return s.str(s.value(), &v.Description)
		case "license":
			v.License = s.keep(s.value())
		case "homepage":
			v.Homepage = s.keep(s.value())
		case "repository":
			v.Repository = s.keep(s.value())
		case "author":
			v.Author = s.keep(s.value())
		}
		return true
	})
}

// object reads the object at s.i. For each field of fields it has, read
// is called with s.i at its value, and moves past it; other names are
// skipped. It fails on a name it cannot tell apart from a field's
// without decoding it (escaped, not ASCII, or a field's in another case),
// and on a field given twice.
func (s *docScan) object(fields []string, seen []bool, read func(field int) bool) bool {
	if s.data[s.i] != '{' {
		return false
	}
	s.i++
	for {
		s.space()
		switch s.data[s.i] {
		case '}':
			s.i++
			return true
		case ',':
			s.i++
			s.space()
		}
		kstart := s.i + 1
		s.skipString()
		key := s.data[kstart : s.i-1]
		s.colon()
		field := -1
		for f, name := range fields {
			if string(key) == name {
				field = f
				break
			}
		}
		if field < 0 {
			for _, c := range key {
				if c == '\\' || c >= utf8.RuneSelf {
					return false
				}
			}
			for _, name := range fields {
				if equalFoldASCII(key, name) {
					return false
				}
			}
			s.skipValue()
			continue
		}
		if seen[field] {
			return false
		}
		seen[field] = true
		if !read(field) {
			return false
		}
	}
}

// equalFoldASCII reports whether the ASCII key and name differ in case
// alone.
func equalFoldASCII(key []byte, name string) bool {
	if len(key) != len(name) {
		return false
	}
	for i := range len(key) {
		a, b := key[i], name[i]
		if 'A' <= a && a <= 'Z' {
			a += 'a' - 'A'
		}
		if 'A' <= b && b <= 'Z' {
			b += 'a' - 'A'
		}
		if a != b {
			return false
		}
	}
	return true
}

// value moves past the value at s.i and returns it.
func (s *docScan) value() []byte {
	start := s.i
	s.skipValue()
	return s.data[start:s.i]
}

// colon moves past the colon after a name and the space around it.
func (s *docScan) colon() {
	s.space()
	s.i++
	s.space()
}

// plainKey reads the name at s.i when it needs no decoding: no escape and
// nothing but ASCII.
func (s *docScan) plainKey() (string, bool) {
	start := s.i + 1
	s.skipString()
	key := s.data[start : s.i-1]
	for _, c := range key {
		if c == '\\' || c >= utf8.RuneSelf {
			return "", false
		}
	}
	return string(key), true
}

// str reads the string value raw into out as json.Unmarshal does: null
// leaves out as it is, anything but a string fails.
func (s *docScan) str(raw []byte, out *string) bool {
	switch raw[0] {
	case 'n':
		return true
	case '"':
	default:
		return false
	}
	text := raw[1 : len(raw)-1]
	if bytes.IndexByte(text, '\\') >= 0 || !utf8.Valid(text) {
		return json.Unmarshal(raw, out) == nil
	}
	*out = string(text)
	return true
}

// keep is a copy of raw, as json.RawMessage keeps it.
func (s *docScan) keep(raw []byte) json.RawMessage {
	if len(s.copied)+len(raw) > cap(s.copied) {
		s.copied = make([]byte, 0, max(len(raw), 16<<10))
	}
	start := len(s.copied)
	s.copied = append(s.copied, raw...)
	return s.copied[start:len(s.copied):len(s.copied)]
}

func (s *docScan) space() {
	for s.i < len(s.data) {
		switch s.data[s.i] {
		case ' ', '\t', '\n', '\r':
			s.i++
		default:
			return
		}
	}
}

// skipString moves past the string at s.i: to the first quote not
// escaped by an odd run of backslashes.
func (s *docScan) skipString() {
	i := s.i + 1
	for {
		i += bytes.IndexByte(s.data[i:], '"')
		escapes := 0
		for j := i - 1; s.data[j] == '\\'; j-- {
			escapes++
		}
		i++
		if escapes%2 == 0 {
			s.i = i
			return
		}
	}
}

// skipValue moves past the value at s.i.
func (s *docScan) skipValue() {
	switch s.data[s.i] {
	case '"':
		s.skipString()
		return
	case '{', '[':
	default:
		for s.i < len(s.data) {
			switch s.data[s.i] {
			case ',', '}', ']', ' ', '\t', '\n', '\r':
				return
			}
			s.i++
		}
		return
	}
	depth := 0
	for {
		switch s.data[s.i] {
		case '"':
			s.skipString()
			continue
		case '{', '[':
			depth++
		case '}', ']':
			depth--
			if depth == 0 {
				s.i++
				return
			}
		}
		s.i++
	}
}
