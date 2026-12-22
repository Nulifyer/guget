package pypi

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"
)

// isRequirementsName reports whether a file name is a pip requirements
// file: requirements.txt, requirements-dev.txt, dev-requirements.txt, or a
// pip-tools input such as requirements.in.
func isRequirementsName(name string) bool {
	ext := filepath.Ext(name)
	if ext != ".txt" && ext != ".in" {
		return false
	}
	stem := strings.ToLower(strings.TrimSuffix(name, ext))
	return strings.HasPrefix(stem, "requirements") || strings.HasSuffix(stem, "requirements")
}

// reqFile is what guget reads from a requirements file.
type reqFile struct {
	decls []decl
	// index is the file's --index-url, credentials included.
	index string
	// extras are its --extra-index-url values.
	extras []string
	// compile is the pip-compile or uv pip compile command recorded in the
	// header of a compiled file.
	compile  []string
	warnings []string
	// options are the file's index and include options, in file order.
	options []reqOption
}

// reqOption is one option line of a requirements file that Load follows.
type reqOption struct {
	kind  reqOptionKind
	value string
	line  int
	// at is the byte offset where its line starts.
	at int
}

type reqOptionKind int

const (
	optIndex       reqOptionKind = iota // -i, --index-url
	optExtraIndex                       // --extra-index-url
	optRequirement                      // -r, --requirement
	optConstraint                       // -c, --constraint
)

// parseRequirements reads a pip requirements file. env expands ${VAR} in
// option values, as pip does.
func parseRequirements(data []byte, env func(string) string) reqFile {
	var f reqFile
	type logical struct {
		text       []byte
		offsets    []int
		line       int
		start, end int
	}
	var lines []logical
	var cur logical
	inHeader := true
	lineNo := 0
	for i := 0; i < len(data); {
		j := i
		for j < len(data) && data[j] != '\n' {
			j++
		}
		end := j
		if end > i && data[end-1] == '\r' {
			end--
		}
		lineNo++
		content := data[i:end]
		if inHeader {
			trimmed := strings.TrimSpace(string(content))
			switch {
			case trimmed == "" || strings.HasPrefix(trimmed, "#"):
				f.compile = headerCommand(trimmed, f.compile)
			default:
				inHeader = false
			}
		}
		if cur.text == nil {
			cur.line, cur.start = lineNo, i
		}
		continued := len(content) > 0 && content[len(content)-1] == '\\'
		if continued {
			content = content[:len(content)-1]
		}
		for k := range content {
			cur.text = append(cur.text, content[k])
			cur.offsets = append(cur.offsets, i+k)
		}
		if cur.text == nil {
			cur.text = []byte{}
		}
		if !continued || j >= len(data) {
			cur.end = min(j+1, len(data))
			lines = append(lines, cur)
			cur = logical{}
		}
		i = j + 1
	}

	for _, l := range lines {
		text := string(l.text)
		// A comment starts with # at the start of the line or after
		// whitespace; a URL fragment such as #egg= is not one.
		for k := 0; k < len(text); k++ {
			if text[k] == '#' && (k == 0 || text[k-1] == ' ' || text[k-1] == '\t') {
				text = text[:k]
				break
			}
		}
		start, end := trimRange(text, 0, len(text))
		if start == end {
			continue
		}
		if text[start] == '-' {
			if index, extra, ok := indexOption(text[start:end]); ok && extra {
				f.extras = append(f.extras, expandEnv(index, env))
				f.options = append(f.options, reqOption{kind: optExtraIndex, value: expandEnv(index, env), line: l.line, at: l.start})
			} else if ok {
				f.index = expandEnv(index, env)
				f.options = append(f.options, reqOption{kind: optIndex, value: f.index, line: l.line, at: l.start})
			} else if file, constraint, ok := includeOption(text[start:end]); ok {
				kind := optRequirement
				if constraint {
					kind = optConstraint
				}
				f.options = append(f.options, reqOption{kind: kind, value: expandEnv(file, env), line: l.line, at: l.start})
			}
			continue
		}
		// Per-requirement options (--hash, --config-settings) follow the
		// requirement after whitespace.
		hashed := false
		for k := start; k+2 < end; k++ {
			if (text[k] == ' ' || text[k] == '\t') && text[k+1] == '-' && text[k+2] == '-' {
				hashed = strings.Contains(text[k:end], "--hash")
				_, end = trimRange(text, start, k)
				break
			}
		}
		reqText := text[start:end]
		r, err := parseRequirement(reqText)
		if err != nil {
			if d, ok := unnamedReference(reqText); ok {
				d.lineStart, d.lineEnd = l.start, l.end
				f.decls = append(f.decls, d)
			} else if !looksLikeReference(reqText) {
				f.warnings = append(f.warnings, fmt.Sprintf("line %d: %v", l.line, err))
			}
			continue
		}
		d := decl{name: r.name, kind: "dependencies", spec: r.spec, url: r.url, marker: r.marker, extras: r.extras, lineStart: l.start, lineEnd: l.end}
		if r.url != "" {
			d.reason, d.local = directReferenceReason(r.url)
		}
		offsets, base := l.offsets, start+r.specStart
		d.at = func(k int) int { return offsets[base+k] }
		if c, err := parseConstraint(r.spec); err == nil && r.spec != "" && c.exactPin() {
			d.pinned = c.alts[0][0].text
		}
		if hashed && d.reason == "" {
			d.reason = "hashes pin this version; regenerate the file to change it"
		}
		f.decls = append(f.decls, d)
	}
	return f
}

// headerCommand picks the compile command out of a pip-compile or uv pip
// compile header line ("#    pip-compile --output-file=requirements.txt").
func headerCommand(line string, found []string) []string {
	if found != nil {
		return found
	}
	fields := strings.Fields(strings.TrimPrefix(line, "#"))
	switch {
	case len(fields) > 0 && fields[0] == "pip-compile":
		return fields
	case len(fields) > 2 && fields[0] == "uv" && fields[1] == "pip" && fields[2] == "compile":
		return fields
	}
	return nil
}

// indexOption reads -i URL, --index-url URL, --index-url=URL, and the same
// forms of --extra-index-url.
func indexOption(line string) (value string, extra, ok bool) {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return "", false, false
	}
	for _, opt := range []struct {
		names []string
		extra bool
	}{{[]string{"-i", "--index-url"}, false}, {[]string{"--extra-index-url"}, true}} {
		for _, name := range opt.names {
			switch {
			case fields[0] == name && len(fields) > 1:
				return fields[1], opt.extra, true
			case strings.HasPrefix(fields[0], name+"="):
				return strings.TrimPrefix(fields[0], name+"="), opt.extra, true
			case name == "-i" && len(fields[0]) > 2 && strings.HasPrefix(fields[0], "-i"):
				return fields[0][2:], false, true
			}
		}
	}
	return "", false, false
}

// includeOption reads -r FILE, -rFILE, --requirement FILE,
// --requirement=FILE, and the same forms of -c and --constraint.
func includeOption(line string) (file string, constraint, ok bool) {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return "", false, false
	}
	for _, opt := range []struct {
		short, long string
		constraint  bool
	}{{"-r", "--requirement", false}, {"-c", "--constraint", true}} {
		switch f := fields[0]; {
		case (f == opt.short || f == opt.long) && len(fields) > 1:
			return fields[1], opt.constraint, true
		case strings.HasPrefix(f, opt.long+"="):
			return strings.TrimPrefix(f, opt.long+"="), opt.constraint, true
		case len(f) > 2 && strings.HasPrefix(f, opt.short) && f[2] != '-':
			return f[2:], opt.constraint, true
		}
	}
	return "", false, false
}

func expandEnv(s string, env func(string) string) string {
	for {
		start := strings.Index(s, "${")
		if start < 0 {
			return s
		}
		end := strings.IndexByte(s[start:], '}')
		if end < 0 {
			return s
		}
		s = s[:start] + env(s[start+2:start+end]) + s[start+end+1:]
	}
}

func looksLikeReference(s string) bool {
	return strings.Contains(s, "://") || strings.ContainsAny(s[:1], "./~\\") || strings.Contains(s, "/") || strings.Contains(s, "\\")
}

// unnamedReference reads a requirement given only as a URL or path, named by
// its #egg= fragment or its archive file name.
func unnamedReference(s string) (decl, bool) {
	if !looksLikeReference(s) {
		return decl{}, false
	}
	name := ""
	if at := strings.Index(s, "#egg="); at >= 0 {
		name = s[at+len("#egg="):]
		if amp := strings.IndexByte(name, '&'); amp >= 0 {
			name = name[:amp]
		}
	} else {
		base := path.Base(filepath.ToSlash(strings.SplitN(s, "#", 2)[0]))
		name = archiveProject(base)
	}
	if name == "" {
		return decl{}, false
	}
	reason, _ := directReferenceReason(s)
	return decl{name: name, kind: "dependencies", url: s, reason: reason, local: true}, true
}

// archiveProject names the project of a wheel or sdist file name.
func archiveProject(base string) string {
	if strings.HasSuffix(base, ".whl") {
		name, _, _ := strings.Cut(base, "-")
		return name
	}
	for _, ext := range sdistExtensions {
		if strings.HasSuffix(base, ext) {
			stem := strings.TrimSuffix(base, ext)
			if dash := strings.LastIndexByte(stem, '-'); dash > 0 {
				return stem[:dash]
			}
		}
	}
	return ""
}

var sdistExtensions = []string{".tar.gz", ".zip", ".tar.bz2", ".tar.xz", ".tgz", ".tar"}
