package maven

import "strings"

// Gradle build scripts are Groovy or Kotlin programs. guget does not run
// them; it tokenizes them (identifiers, string literals, punctuation,
// newlines, with comments dropped), records the brace blocks each token sits
// in, and matches the handful of statement shapes that declare dependencies,
// plugins, repositories, and version variables. Anything else is ignored.

type tokKind int

const (
	tIdent tokKind = iota
	tStr
	tNum
	tPunct
	tNL
)

type token struct {
	kind tokKind
	text string // identifier, number, punctuation, or string content as written
	pos  int    // first byte of the token in the source
	// cstart and cend bound a string's content, quotes excluded.
	cstart, cend int
	// interp is set for a string that interpolates ($name or ${expr}).
	interp bool
	block  int // innermost block, or -1 at top level
}

type block struct {
	label  string // the call the block belongs to: dependencies, plugins, ext
	arg    string // its single string argument, as in create("libs") {
	parent int
}

type script struct {
	path   string
	src    []byte
	kotlin bool
	toks   []token
	blocks []block
	vars   map[string]gdef // defs, computed once
}

func isIdentStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isIdentPart(c byte) bool { return isIdentStart(c) || isDigit(c) }

func lexScript(path string, src []byte) *script {
	s := &script{path: path, src: src, kotlin: strings.HasSuffix(path, ".kts")}
	n := len(src)
	for i := 0; i < n; {
		c := src[i]
		switch {
		case c == '\n':
			s.toks = append(s.toks, token{kind: tNL, text: "\n", pos: i})
			i++
		case c == ' ' || c == '\t' || c == '\r' || c == '\f':
			i++
		case c == '/' && i+1 < n && src[i+1] == '/':
			for i < n && src[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < n && src[i+1] == '*':
			end := strings.Index(string(src[i+2:]), "*/")
			if end < 0 {
				i = n
			} else {
				i += 2 + end + 2
			}
		case c == '"' || c == '\'':
			i = s.lexString(i)
		case c == '`':
			end := strings.IndexByte(string(src[i+1:]), '`')
			if end < 0 {
				i = n
				break
			}
			s.toks = append(s.toks, token{kind: tIdent, text: string(src[i+1 : i+1+end]), pos: i})
			i += end + 2
		case isIdentStart(c):
			j := i
			for j < n && isIdentPart(src[j]) {
				j++
			}
			s.toks = append(s.toks, token{kind: tIdent, text: string(src[i:j]), pos: i})
			i = j
		case isDigit(c):
			j := i
			for j < n && (isAlnum(src[j]) || src[j] == '.' || src[j] == '_') {
				j++
			}
			s.toks = append(s.toks, token{kind: tNum, text: string(src[i:j]), pos: i})
			i = j
		default:
			s.toks = append(s.toks, token{kind: tPunct, text: string(c), pos: i})
			i++
		}
	}
	s.assignBlocks()
	return s
}

// lexString reads the string literal starting at quote i and returns the
// offset after it. Double-quoted strings (and all Kotlin strings) may hold
// ${...} expressions, which can contain braces and nested strings.
func (s *script) lexString(i int) int {
	src, n := s.src, len(s.src)
	q := src[i]
	triple := i+2 < n && src[i+1] == q && src[i+2] == q
	start := i + 1
	if triple {
		start = i + 3
	}
	interpolating := q == '"' || s.kotlin
	tok := token{kind: tStr, pos: i, cstart: start}
	j := start
	for j < n {
		c := src[j]
		if triple {
			if c == q && j+2 < n && src[j+1] == q && src[j+2] == q {
				tok.cend = j
				j += 3
				break
			}
		} else {
			if c == '\\' {
				j += 2
				continue
			}
			if c == q {
				tok.cend = j
				j++
				break
			}
			if c == '\n' { // unterminated: stop at the line end
				tok.cend = j
				break
			}
		}
		if c == '$' && interpolating && j+1 < n && (src[j+1] == '{' || isIdentStart(src[j+1])) {
			tok.interp = true
			if src[j+1] == '{' {
				j = skipInterpolation(src, j+2)
				continue
			}
		}
		j++
	}
	if j >= n && tok.cend == 0 {
		tok.cend = n
	}
	if tok.cend < tok.cstart {
		tok.cend = tok.cstart
	}
	tok.text = string(src[tok.cstart:tok.cend])
	s.toks = append(s.toks, tok)
	return j
}

// skipInterpolation returns the offset after the } closing a ${ expression
// whose body starts at j.
func skipInterpolation(src []byte, j int) int {
	depth := 1
	for j < len(src) && depth > 0 {
		switch c := src[j]; c {
		case '{':
			depth++
		case '}':
			depth--
		case '"', '\'':
			k := j + 1
			for k < len(src) && src[k] != c && src[k] != '\n' {
				if src[k] == '\\' {
					k++
				}
				k++
			}
			j = k
		case '\n':
			return j
		}
		j++
	}
	return j
}

func (s *script) assignBlocks() {
	current := -1
	for i := range s.toks {
		s.toks[i].block = current
		t := s.toks[i]
		if t.kind != tPunct {
			continue
		}
		switch t.text {
		case "{":
			label, arg := s.labelBefore(i)
			s.blocks = append(s.blocks, block{label: label, arg: arg, parent: current})
			current = len(s.blocks) - 1
		case "}":
			if current >= 0 {
				current = s.blocks[current].parent
			}
		}
	}
}

// labelBefore names the call a { at token i belongs to: the identifier
// before it, skipping an argument list, as in dependencies {, ext {,
// create("libs") {.
func (s *script) labelBefore(i int) (label, arg string) {
	j := s.prevSignificant(i - 1)
	if j >= 0 && s.isPunct(j, ")") {
		if s.isStr(j-1) && s.isPunct(j-2, "(") {
			arg = s.toks[j-1].text
		}
		depth := 0
		for ; j >= 0; j-- {
			if s.isPunct(j, ")") {
				depth++
			} else if s.isPunct(j, "(") {
				depth--
				if depth == 0 {
					break
				}
			}
		}
		j = s.prevSignificant(j - 1)
	}
	if j >= 0 && s.toks[j].kind == tIdent {
		return s.toks[j].text, arg
	}
	return "", ""
}

func (s *script) prevSignificant(j int) int {
	for j >= 0 && s.toks[j].kind == tNL {
		j--
	}
	return j
}

func (s *script) isPunct(i int, p string) bool {
	return i >= 0 && i < len(s.toks) && s.toks[i].kind == tPunct && s.toks[i].text == p
}

func (s *script) isIdent(i int, name string) bool {
	return i >= 0 && i < len(s.toks) && s.toks[i].kind == tIdent && s.toks[i].text == name
}

func (s *script) isStr(i int) bool {
	return i >= 0 && i < len(s.toks) && s.toks[i].kind == tStr
}

// skipNL returns the first index at or after i that is not a newline.
func (s *script) skipNL(i int) int {
	for i < len(s.toks) && s.toks[i].kind == tNL {
		i++
	}
	return i
}

// statementStart reports whether token i begins a statement: it follows a
// newline, a semicolon, or an opening brace.
func (s *script) statementStart(i int) bool {
	if i == 0 {
		return true
	}
	prev := s.toks[i-1]
	return prev.kind == tNL || (prev.kind == tPunct && (prev.text == ";" || prev.text == "{"))
}

// inBlock reports whether token i sits directly in a block labelled one of
// labels.
func (s *script) inBlock(i int, labels ...string) bool {
	b := s.toks[i].block
	if b < 0 {
		return false
	}
	for _, l := range labels {
		if s.blocks[b].label == l {
			return true
		}
	}
	return false
}

// identChain reads ident(.ident)* from i, returning the dotted text and the
// index after it. A trailing .get() is dropped.
func (s *script) identChain(i int) (string, int) {
	if i >= len(s.toks) || s.toks[i].kind != tIdent {
		return "", i
	}
	parts := []string{s.toks[i].text}
	j := i + 1
	for s.isPunct(j, ".") && j+1 < len(s.toks) && s.toks[j+1].kind == tIdent {
		if s.toks[j+1].text == "get" && s.isPunct(j+2, "(") && s.isPunct(j+3, ")") {
			j += 4
			break
		}
		parts = append(parts, s.toks[j+1].text)
		j += 2
	}
	return strings.Join(parts, "."), j
}
