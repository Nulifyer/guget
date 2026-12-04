package pypi

import (
	"bytes"
	"fmt"
	"strings"
)

// addRequirement adds a "name==version" line to a requirements file. The
// operator follows the file when every versioned line uses the same one of
// ==, >=, or ~=. The line goes in alphabetical place when the file's
// requirements are sorted, before any comment lines that lead into the line
// after it, and otherwise after the last requirement.
func addRequirement(data []byte, name string, v Version) ([]byte, error) {
	f := parseRequirements(data, func(string) string { return "" })
	op := ""
	consistent := true
	var named []decl
	for _, d := range f.decls {
		if normalize(d.name) == normalize(name) {
			return nil, fmt.Errorf("%s is already listed", name)
		}
		if d.url != "" {
			continue
		}
		named = append(named, d)
		if d.spec == "" {
			continue
		}
		c, err := parseConstraint(d.spec)
		if err != nil || len(c.alts) != 1 || len(c.alts[0]) != 1 {
			consistent = false
			continue
		}
		switch o := c.alts[0][0].op; {
		case op == "":
			op = o
		case o != op:
			consistent = false
		}
	}
	text := withoutLocal(v)
	if v.local != nil {
		text = v.String()
	}
	switch {
	case !consistent || op == "" || op == "==":
		op = "=="
	case op == ">=":
	case op == "~=" && len(v.release) >= 2:
	default:
		op = "=="
	}
	nl := "\n"
	if i := bytes.IndexByte(data, '\n'); i > 0 && data[i-1] == '\r' {
		nl = "\r\n"
	}
	line := name + op + text + nl

	sorted := len(named) > 0
	for i := 1; i < len(named); i++ {
		if normalize(named[i].name) < normalize(named[i-1].name) {
			sorted = false
			break
		}
	}
	if sorted {
		for _, d := range named {
			if normalize(d.name) > normalize(name) {
				at := leadingComments(data, d.lineStart)
				return splice(data, at, at, line), nil
			}
		}
	}
	at := 0
	if len(named) > 0 {
		last := named[len(named)-1]
		for _, d := range f.decls {
			if d.lineEnd > last.lineEnd {
				last = d
			}
		}
		at = last.lineEnd
	} else {
		at = lastContent(data)
	}
	if at > 0 && data[at-1] != '\n' {
		line = nl + line
	}
	return splice(data, at, at, line), nil
}

// leadingComments moves start back over the comment lines right above it.
func leadingComments(data []byte, start int) int {
	for start > 0 {
		prev := bytes.LastIndexByte(data[:start-1], '\n') + 1
		if !strings.HasPrefix(strings.TrimSpace(string(data[prev:start])), "#") {
			break
		}
		start = prev
	}
	return start
}

// lastContent is the end of the last line that is not blank.
func lastContent(data []byte) int {
	at := 0
	for i := 0; i < len(data); {
		j := bytes.IndexByte(data[i:], '\n')
		end := len(data)
		if j >= 0 {
			end = i + j + 1
		}
		if strings.TrimSpace(string(data[i:end])) != "" {
			at = end
		}
		i = end
	}
	return at
}
