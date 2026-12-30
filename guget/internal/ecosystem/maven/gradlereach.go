package maven

import (
	"fmt"
	"slices"
	"strings"
)

// A root script declares dependencies for other projects too, in blocks such
// as subprojects { }, project(":x") { } and configure(...) { }.

// gradleReach is which projects of the build a declaration is for.
type gradleReach struct {
	root bool // the script's own project
	// all is every project below the root, but for except; paths are single
	// ones.
	all           bool
	paths, except []string
	// unread is where the script chooses projects in a way guget does not
	// read, as file:line. What the other fields name is then not certain.
	unread string
}

// takes reports whether the declaration is for the project at path.
func (r gradleReach) takes(path string) bool {
	if path == ":" {
		return r.root
	}
	return r.all && !slices.Contains(r.except, path) || slices.Contains(r.paths, path)
}

// others reports whether the declaration is, or can be, for other projects
// than the script's own.
func (r gradleReach) others() bool { return r.all || len(r.paths) > 0 || r.unread != "" }

// reach is which projects the statement at token i is for. Two choices inside
// each other, and one inside a condition, are not read.
func (s *script) reach(i int) gradleReach {
	var chosen []gradleReach
	unread, conditional := false, false
	for b := s.toks[i].block; b >= 0; b = s.blocks[b].parent {
		switch s.blocks[b].label {
		case "if", "else", "when":
			conditional = true
			continue
		}
		r, chooses, ok := s.blockReach(b)
		if chooses {
			chosen = append(chosen, r)
			unread = unread || !ok
		}
	}
	if len(chosen) == 0 {
		return gradleReach{root: true}
	}
	r := chosen[0]
	if unread || conditional || len(chosen) > 1 {
		r.unread = s.place(i)
	}
	if unread || len(chosen) > 1 {
		r = gradleReach{unread: r.unread}
	}
	return r
}

// place is where token i is, as file:line.
func (s *script) place(i int) string {
	return fmt.Sprintf("%s:%d", s.path[strings.LastIndexAny(s.path, `/\`)+1:], 1+strings.Count(string(s.src[:s.toks[i].pos]), "\n"))
}

// blockReach is which projects the call that block b belongs to chooses, when
// it chooses any. ok is false when guget cannot read which.
func (s *script) blockReach(b int) (r gradleReach, chooses, ok bool) {
	end := s.prevSignificant(s.openBrace(b) - 1)
	args := [2]int{}
	if s.isPunct(end, ")") {
		open := s.openParen(end)
		args = [2]int{open + 1, end}
		end = s.prevSignificant(open - 1)
	}
	if end < 0 || s.toks[end].kind != tIdent {
		return r, false, true
	}
	from := end
	receiver := s.isPunct(end-1, ".")
	if receiver {
		from = s.expressionStart(end - 2)
	}
	switch s.toks[end].text {
	case "subprojects", "allprojects", "project":
		if s.toks[end].text == "project" && args[1] == 0 {
			return r, false, true
		}
		r, ok = s.projectSet(from, s.prevSignificant(s.openBrace(b)-1)+1)
		return r, true, ok
	case "configure":
		if args[1] == 0 {
			return r, false, true
		}
		r, ok = s.projectSet(args[0], args[1])
		return r, true, ok
	case "dependencies", "constraints", "dependencyManagement":
		if !receiver {
			return r, false, true
		}
		if chain, next := s.identChain(from); next == end+1 && slices.Contains([]string{"this", "project", "dependencies"}, strings.TrimSuffix(chain, "."+s.toks[end].text)) {
			return r, false, true
		}
		r, ok = s.projectSet(from, end-1)
		return r, true, ok
	case "with", "run", "apply", "let", "also":
		return r, receiver || args[1] > 0, false
	}
	return r, false, true
}

// openParen is the ( that the ) at token i closes, or -1.
func (s *script) openParen(i int) int {
	depth := 0
	for ; i >= 0; i-- {
		if s.isPunct(i, ")") {
			depth++
		} else if s.isPunct(i, "(") {
			if depth--; depth == 0 {
				return i
			}
		}
	}
	return -1
}

// expressionStart is the first token of the calls and names joined by dots
// that end at token i.
func (s *script) expressionStart(i int) int {
	for {
		if s.isPunct(i, ")") {
			i = s.openParen(i) - 1
		}
		if i < 0 || s.toks[i].kind != tIdent || !s.isPunct(i-1, ".") {
			return max(i, 0)
		}
		i -= 2
	}
}

// projectSet reads tokens [i, end) as the projects they name: subprojects,
// allprojects, rootProject, project(":x"), a list of them, and one set less
// others.
func (s *script) projectSet(i, end int) (gradleReach, bool) {
	r, i, ok := s.projectTerm(s.skipNL(i))
	for ok && s.skipNL(i) < end {
		if i = s.skipNL(i); !s.isPunct(i, "-") {
			return r, false
		}
		var less gradleReach
		if less, i, ok = s.projectTerm(s.skipNL(i + 1)); !ok || less.all {
			return r, false
		}
		r.root = r.root && !less.root
		r.except = append(r.except, less.paths...)
		r.paths = slices.DeleteFunc(r.paths, func(p string) bool { return slices.Contains(less.paths, p) })
	}
	return r, ok
}

func (s *script) projectTerm(i int) (r gradleReach, next int, ok bool) {
	if s.isIdent(i, "rootProject") && s.isPunct(i+1, ".") {
		i += 2
	}
	listed := s.isPunct(i, "[")
	switch {
	case s.isIdent(i, "subprojects"):
		return gradleReach{all: true}, i + 1, true
	case s.isIdent(i, "allprojects"):
		return gradleReach{root: true, all: true}, i + 1, true
	case s.isIdent(i, "rootProject"):
		return gradleReach{root: true}, i + 1, true
	case s.isIdent(i, "project") && s.isPunct(i+1, "(") && s.isStr(i+2) && !s.toks[i+2].interp && s.isPunct(i+3, ")"):
		path := normProjectPath(s.toks[i+2].text)
		if path == ":" {
			return gradleReach{root: true}, i + 4, true
		}
		return gradleReach{paths: []string{path}}, i + 4, true
	case s.isIdent(i, "listOf") || s.isIdent(i, "setOf"):
		if i++; !s.isPunct(i, "(") {
			return r, i, false
		}
		listed = true
	}
	if !listed {
		return r, i, false
	}
	for i = s.skipNL(i + 1); !s.isPunct(i, "]") && !s.isPunct(i, ")"); {
		one, after, ok := s.projectTerm(i)
		if !ok || one.all {
			return r, i, false
		}
		r.root = r.root || one.root
		r.paths = append(r.paths, one.paths...)
		if i = s.skipNL(after); s.isPunct(i, ",") {
			i = s.skipNL(i + 1)
		} else if !s.isPunct(i, "]") && !s.isPunct(i, ")") {
			return r, i, false
		}
	}
	return r, i + 1, true
}
