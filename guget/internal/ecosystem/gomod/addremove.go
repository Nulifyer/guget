package gomod

import (
	"bytes"
	"context"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// AddDependency plans the direct requirement the go command keeps for a
// module the project's code imports, where `go mod tidy` writes it. (`go
// get` alone writes every module it adds with // indirect, among the
// indirect requirements, and tidy then makes it direct.) From go 1.17 on
// the line goes into the last require block that holds only uncommented
// direct requirements (a single such line becomes a block); failing that, a
// new require line before the last block of indirect requirements, or after
// the last require statement, or at the end of the file. Before go 1.17 it
// is the last require statement. Inside a block the line goes where sorting
// puts it. Every other byte is kept: the go command also reformats the
// whole file, moves requirements between blocks, and re-sorts blocks, which
// guget does not. WriteLock writes go.sum, or leaves it to Restore.
func (a *Adapter) AddDependency(ctx context.Context, pending []edit.Change, project ecosystem.Project, name, version, kind string) ([]edit.Change, error) {
	if filepath.Base(project.Manifest) != "go.mod" {
		return nil, fmt.Errorf("%s declares no requirements; add the module to the go.mod of a module the workspace uses", filepath.Base(project.Manifest))
	}
	if kind == "" {
		kind = KindRequire
	}
	if kind != KindRequire {
		return nil, fmt.Errorf("Go modules have one kind of requirement, %q; the go command writes // indirect itself", KindRequire)
	}
	return a.addRequirement(ctx, pending, project, name, version, false)
}

// addRequirement plans a new require line for name at version: a direct
// one where AddDependency puts it, or with indirect, a // indirect line in
// the last block of indirect requirements, as go get name@version writes a
// module no package of the main module imports. Without such a statement
// an indirect one goes where a direct one would. What go get raises and
// adds with the new one is written too (raise.go). A requirement pending
// already adds, for another module or for this one, stays when it is version
// or higher: the highest required version is the one Go selects.
func (a *Adapter) addRequirement(ctx context.Context, pending []edit.Change, project ecosystem.Project, name, version string, indirect bool) ([]edit.Change, error) {
	if filepath.Base(project.Manifest) != "go.mod" {
		return nil, fmt.Errorf("%s declares no requirements; add the module to the go.mod of a module the workspace uses", filepath.Base(project.Manifest))
	}
	if err := module.CheckPath(name); err != nil {
		return nil, fmt.Errorf("%q is not a module path: %v", name, err)
	}
	if !semver.IsValid(version) {
		return nil, fmt.Errorf("%q is not a semantic version", version)
	}
	if canonical := module.CanonicalVersion(version); canonical != version {
		return nil, fmt.Errorf("%q is not a canonical version; use %s", version, canonical)
	}
	if err := module.CheckPathMajor(version, pathMajor(name)); err != nil {
		return nil, fmt.Errorf("%s: %w; a new major version is a different module path", name, err)
	}

	path := project.Manifest
	disk, err := edit.ReadBefore(pending, path)
	if err != nil {
		return nil, err
	}
	data, err := edit.ReadAfter(pending, path)
	if err != nil {
		return nil, err
	}
	f, err := modfile.Parse(path, data, keepVersion)
	if err != nil {
		return nil, err
	}
	if f.Module != nil && f.Module.Mod.Path == name {
		return nil, fmt.Errorf("%s is this module's own path", name)
	}
	for _, r := range f.Require {
		if r.Mod.Path == name {
			if !requires(path, disk, name) {
				if cmpVersion(r.Mod.Version, version) >= 0 {
					return oneChange(path, disk, data)
				}
				return nil, ecosystem.PendingAdded(path, name, r.Mod.Version, version)
			}
			marker := ""
			if r.Indirect {
				marker = " // indirect"
			}
			return nil, fmt.Errorf("go.mod already requires %s %s%s; change its version instead", name, r.Mod.Version, marker)
		}
	}

	raised, err := a.withRaises(ctx, path, data, data, module.Version{Path: name, Version: version}, nil)
	if err != nil {
		return nil, err
	}
	if f, err = modfile.Parse(path, raised, keepVersion); err != nil {
		return nil, err
	}

	tokens := []string{modfile.AutoQuote(name), version}
	var after []byte
	if stmt := lastIndirect(f); indirect && stmt != nil {
		after = addToStatement(raised, stmt, append(tokens, "// indirect"), newline(raised))
	} else {
		after = addRequire(raised, f, tokens)
	}
	return oneChange(path, disk, after)
}

func oneChange(path string, before, after []byte) ([]edit.Change, error) {
	change, err := edit.NewChange(path, before, after)
	if err != nil {
		return nil, err
	}
	return []edit.Change{change}, nil
}

// requires reports whether the go.mod data requires the module name.
func requires(path string, data []byte, name string) bool {
	_, ok := requiredAt(path, data, name)
	return ok
}

// requiredAt is the version the go.mod data requires the module name at.
func requiredAt(path string, data []byte, name string) (string, bool) {
	f, err := modfile.Parse(path, data, keepVersion)
	if err != nil {
		return "", false
	}
	i := slices.IndexFunc(f.Require, func(r *modfile.Require) bool { return r.Mod.Path == name })
	if i < 0 {
		return "", false
	}
	return f.Require[i].Mod.Version, true
}

// separateIndirect reports whether the go command keeps direct and indirect
// requirements in separate blocks for f, which it does from go 1.17 on. A
// go.mod without a go directive is treated as go 1.16.
func separateIndirect(f *modfile.File) bool {
	if f.Go == nil {
		return false
	}
	major, rest, _ := strings.Cut(f.Go.Version, ".")
	minor := rest
	if i := strings.IndexFunc(rest, func(r rune) bool { return r < '0' || r > '9' }); i >= 0 {
		minor = rest[:i]
	}
	ma, err1 := strconv.Atoi(major)
	mi, err2 := strconv.Atoi(minor)
	if err1 != nil || err2 != nil {
		return true
	}
	return ma > 1 || ma == 1 && mi >= 17
}

// hasComments is the go command's test for a require line or block it may
// put new requirements in: no comments other than "// indirect".
func hasComments(c modfile.Comments) bool {
	return len(c.Before) > 0 || len(c.After) > 0 || len(c.Suffix) > 1 ||
		(len(c.Suffix) == 1 && strings.TrimSpace(strings.TrimPrefix(c.Suffix[0].Token, "//")) != "indirect")
}

// isIndirect is the go command's test for a // indirect line.
func isIndirect(line *modfile.Line) bool {
	if len(line.Suffix) == 0 {
		return false
	}
	f := strings.Fields(strings.TrimPrefix(line.Suffix[0].Token, "//"))
	return len(f) == 1 && f[0] == "indirect" || len(f) > 1 && f[0] == "indirect;"
}

func isRequire(tokens []string) bool { return len(tokens) > 0 && tokens[0] == "require" }

// addRequire inserts a direct requirement with tokens (path, version) where
// the go command would put it; see AddDependency.
func addRequire(data []byte, f *modfile.File, tokens []string) []byte {
	nl := newline(data)
	lastDirect, lastIndirect, lastRequire, count := -1, -1, -1, 0
	for i, stmt := range f.Syntax.Stmt {
		switch stmt := stmt.(type) {
		case *modfile.Line:
			if !isRequire(stmt.Token) {
				continue
			}
			lastRequire, count = i, count+1
			if !hasComments(stmt.Comments) {
				if isIndirect(stmt) {
					lastIndirect = i
				} else {
					lastDirect = i
				}
			}
		case *modfile.LineBlock:
			if !isRequire(stmt.Token) {
				continue
			}
			lastRequire, count = i, count+1
			allDirect := len(stmt.Line) > 0 && !hasComments(stmt.Comments)
			allIndirect := allDirect
			for _, line := range stmt.Line {
				switch {
				case hasComments(line.Comments):
					allDirect, allIndirect = false, false
				case isIndirect(line):
					allDirect = false
				default:
					allIndirect = false
				}
			}
			if allDirect {
				lastDirect = i
			}
			if allIndirect {
				lastIndirect = i
			}
		}
	}
	line := "require " + strings.Join(tokens, " ")
	if !separateIndirect(f) {
		if lastRequire < 0 {
			return appendStatement(data, line, nl)
		}
		return addToStatement(data, f.Syntax.Stmt[lastRequire], tokens, nl)
	}
	switch {
	case lastDirect >= 0:
		return addToStatement(data, f.Syntax.Stmt[lastDirect], tokens, nl)
	case lastIndirect >= 0:
		// A new block of one line, before the indirect block: the go command
		// writes it as a single require line.
		at := lineStart(data, stmtStart(f.Syntax.Stmt[lastIndirect]))
		return splice(data, at, at, line+nl+nl)
	case lastRequire >= 0:
		stmt := f.Syntax.Stmt[lastRequire]
		if block, ok := stmt.(*modfile.LineBlock); ok && count == 1 && !hasComments(block.Comments) {
			// The go command splits a lone mixed block into a direct and an
			// indirect block; guget adds the line to it instead.
			return addToStatement(data, stmt, tokens, nl)
		}
		at := lineEnd(data, stmtEnd(stmt))
		return splice(data, at, at, nl+line+nl)
	}
	return appendStatement(data, line, nl)
}

// lastIndirect is the last require statement of only uncommented
// // indirect lines, a block or a single line, from go 1.17 on, when the
// go command keeps them apart; nil when there is none.
func lastIndirect(f *modfile.File) modfile.Expr {
	if !separateIndirect(f) {
		return nil
	}
	var last modfile.Expr
	for _, stmt := range f.Syntax.Stmt {
		switch stmt := stmt.(type) {
		case *modfile.Line:
			if isRequire(stmt.Token) && !hasComments(stmt.Comments) && isIndirect(stmt) {
				last = stmt
			}
		case *modfile.LineBlock:
			if !isRequire(stmt.Token) || len(stmt.Line) == 0 || hasComments(stmt.Comments) {
				continue
			}
			all := true
			for _, line := range stmt.Line {
				if hasComments(line.Comments) || !isIndirect(line) {
					all = false
					break
				}
			}
			if all {
				last = stmt
			}
		}
	}
	return last
}

// addToStatement adds a line with tokens to a require block in sorted
// position, or turns a single require line into a block of two.
func addToStatement(data []byte, stmt modfile.Expr, tokens []string, nl string) []byte {
	switch stmt := stmt.(type) {
	case *modfile.LineBlock:
		indent := "\t"
		if len(stmt.Line) > 0 {
			first := stmt.Line[0].Start.Byte
			indent = string(data[lineStart(data, first):first])
		}
		entry := indent + strings.Join(tokens, " ") + nl
		for _, line := range stmt.Line {
			if compareTokens(line.Token, tokens) > 0 {
				at := lineStart(data, lineFirstByte(line))
				return splice(data, at, at, entry)
			}
		}
		at := lineStart(data, stmt.RParen.Pos.Byte)
		if n := len(stmt.Line); n > 0 && len(stmt.RParen.Before) > 0 {
			at = lineEnd(data, stmt.Line[n-1].End.Byte)
		}
		return splice(data, at, at, entry)
	case *modfile.Line:
		start, end := stmt.Start.Byte, lineEnd(data, stmt.End.Byte)
		// The existing line without its "require" keyword, keeping any
		// comment at its end.
		existing := strings.TrimRight(string(data[start:end]), "\r\n")
		existing = strings.TrimSpace(strings.TrimPrefix(existing, "require"))
		entries := []string{"\t" + existing, "\t" + strings.Join(tokens, " ")}
		if compareTokens(stmt.Token[1:], tokens) > 0 {
			entries[0], entries[1] = entries[1], entries[0]
		}
		block := "require (" + nl + entries[0] + nl + entries[1] + nl + ")" + nl
		return splice(data, start, end, block)
	}
	return data
}

// compareTokens orders require lines as the go command sorts a block.
func compareTokens(a, b []string) int {
	for k := 0; k < len(a) && k < len(b); k++ {
		if a[k] != b[k] {
			return strings.Compare(a[k], b[k])
		}
	}
	return len(a) - len(b)
}

// appendStatement adds a top-level statement at the end of the file, after a
// blank line.
func appendStatement(data []byte, stmt, nl string) []byte {
	out := append([]byte(nil), data...)
	if len(out) > 0 && !bytes.HasSuffix(out, []byte("\n")) {
		out = append(out, nl...)
	}
	if len(bytes.TrimSpace(out)) > 0 && !bytes.HasSuffix(out, []byte(nl+nl)) {
		out = append(out, nl...)
	}
	return append(out, stmt+nl...)
}

// RemoveDependency plans what `go mod edit -droprequire=path` writes: every
// require line for the module path goes, with the comment lines above it.
// A block left with one line becomes a single require line and an empty
// block goes, as the go command writes them. replace and exclude directives
// for the path stay, as they do with the go command. It refuses when the
// module's code (any .go file, tests included) or a tool directive still
// uses a package of the module, because `go mod tidy` would add the
// requirement back. WriteLock then writes what tidy leaves: the requirements
// only the removed module needed go too, and one another module needs is back
// as // indirect (ecosystem.Stay).
func (a *Adapter) RemoveDependency(_ context.Context, pending []edit.Change, project ecosystem.Project, index int) ([]edit.Change, error) {
	if index < 0 || index >= len(project.Dependencies) {
		return nil, fmt.Errorf("%s has no dependency %d", project.Manifest, index)
	}
	dep := project.Dependencies[index]
	if filepath.Base(project.Manifest) != "go.mod" || (dep.Kind != KindRequire && dep.Kind != KindIndirect) {
		return nil, fmt.Errorf("%s is a replace directive in go.work, not a requirement; remove it with `go work edit -dropreplace=%s`", dep.Name, dep.Name)
	}
	path := project.Manifest
	disk, err := edit.ReadBefore(pending, path)
	if err != nil {
		return nil, err
	}
	data, err := edit.ReadAfter(pending, path)
	if err != nil {
		return nil, err
	}
	f, err := modfile.Parse(path, data, keepVersion)
	if err != nil {
		return nil, err
	}
	var drop []*modfile.Line
	for _, r := range f.Require {
		if r.Mod.Path == dep.Name {
			drop = append(drop, r.Syntax)
		}
	}
	if len(drop) == 0 {
		if requires(path, disk, dep.Name) {
			return oneChange(path, disk, data) // pending dropped it
		}
		return nil, fmt.Errorf("%s no longer requires %s", path, dep.Name)
	}
	if user := usesOf(filepath.Dir(path), f, dep.Name); user != "" {
		return nil, fmt.Errorf("%s still uses %s (%s), so `go mod tidy` would add the requirement back; remove that use first", moduleName(f, path), dep.Name, user)
	}
	after := dropLines(data, f, drop)
	return oneChange(path, disk, after)
}

func moduleName(f *modfile.File, path string) string {
	if f.Module != nil && f.Module.Mod.Path != "" {
		return f.Module.Mod.Path
	}
	return filepath.Dir(path)
}

// span is a byte range to replace.
type span struct {
	start, end int
	with       string
}

// dropLines deletes the require lines in drop from data.
func dropLines(data []byte, f *modfile.File, drop []*modfile.Line) []byte {
	nl := newline(data)
	dropped := map[*modfile.Line]bool{}
	for _, line := range drop {
		dropped[line] = true
	}
	var spans []span
	for _, stmt := range f.Syntax.Stmt {
		switch stmt := stmt.(type) {
		case *modfile.Line:
			if dropped[stmt] {
				spans = append(spans, statementSpan(data, stmt, lineEnd(data, stmt.End.Byte)))
			}
		case *modfile.LineBlock:
			var keep []*modfile.Line
			removed := false
			for _, line := range stmt.Line {
				if dropped[line] {
					removed = true
				} else {
					keep = append(keep, line)
				}
			}
			if !removed {
				continue
			}
			blockEnd := lineEnd(data, stmt.RParen.Pos.Byte)
			switch {
			case len(keep) == 0:
				spans = append(spans, statementSpan(data, stmt, blockEnd))
			case len(keep) == 1 && len(stmt.RParen.Before) == 0 && len(stmt.LParen.Before)+len(stmt.LParen.Suffix) == 0 &&
				len(stmt.Suffix) == 0 && len(stmt.After) == 0:
				// The go command writes a block of one line as a single line,
				// with the line's own comments moved above it.
				line := keep[0]
				var b strings.Builder
				for _, c := range line.Before {
					b.WriteString(strings.TrimSpace(c.Token) + nl)
				}
				text := strings.TrimRight(string(data[line.Start.Byte:lineEnd(data, line.End.Byte)]), "\r\n")
				b.WriteString("require " + strings.TrimSpace(text) + nl)
				spans = append(spans, span{lineStart(data, stmt.Start.Byte), blockEnd, b.String()})
			default:
				for _, line := range stmt.Line {
					if dropped[line] {
						spans = append(spans, span{lineStart(data, lineFirstByte(line)), lineEnd(data, line.End.Byte), ""})
					}
				}
			}
		}
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start > spans[j].start })
	out := append([]byte(nil), data...)
	for _, s := range spans {
		out = splice(out, s.start, s.end, s.with)
	}
	return out
}

// statementSpan is a whole top-level statement with the comment lines above
// it, ending at end, widened to swallow one of the blank lines around it so
// the file keeps single blank lines between statements.
func statementSpan(data []byte, stmt modfile.Expr, end int) span {
	start := lineStart(data, stmtStart(stmt))
	switch {
	case end >= len(data):
		// The last statement: drop the blank lines before it too.
		for start > 0 && isBlankLineBefore(data, start) {
			start = lineStart(data, start-1)
		}
	case blankLineAt(data, end) > 0 && (start == 0 || isBlankLineBefore(data, start)):
		end += blankLineAt(data, end)
	}
	return span{start, end, ""}
}

// blankLineAt is the length of the empty line starting at i, or 0.
func blankLineAt(data []byte, i int) int {
	switch {
	case bytes.HasPrefix(data[i:], []byte("\r\n")):
		return 2
	case bytes.HasPrefix(data[i:], []byte("\n")):
		return 1
	}
	return 0
}

// isBlankLineBefore reports whether the line ending just before start is
// empty.
func isBlankLineBefore(data []byte, start int) bool {
	if start == 0 {
		return false
	}
	prev := lineStart(data, start-1)
	return len(bytes.TrimRight(data[prev:start], "\r\n")) == 0
}

// stmtStart is where a statement begins, including comment lines above it.
func stmtStart(stmt modfile.Expr) int {
	switch stmt := stmt.(type) {
	case *modfile.Line:
		return lineFirstByte(stmt)
	case *modfile.LineBlock:
		start := stmt.Start.Byte
		if len(stmt.Before) > 0 && stmt.Before[0].Start.Byte < start {
			start = stmt.Before[0].Start.Byte
		}
		return start
	}
	start, _ := stmt.Span()
	return start.Byte
}

// stmtEnd is the last byte position of a statement.
func stmtEnd(stmt modfile.Expr) int {
	if block, ok := stmt.(*modfile.LineBlock); ok {
		return block.RParen.Pos.Byte
	}
	_, end := stmt.Span()
	return end.Byte
}

// lineFirstByte is where a line begins, including comment lines above it.
func lineFirstByte(line *modfile.Line) int {
	if len(line.Before) > 0 && line.Before[0].Start.Byte < line.Start.Byte {
		return line.Before[0].Start.Byte
	}
	return line.Start.Byte
}

// lineStart is the offset of the start of the line holding offset i.
func lineStart(data []byte, i int) int {
	if i > len(data) {
		i = len(data)
	}
	return bytes.LastIndexByte(data[:i], '\n') + 1
}

// lineEnd is the offset just past the newline ending the line holding
// offset i, or the end of data.
func lineEnd(data []byte, i int) int {
	if i >= len(data) {
		return len(data)
	}
	if j := bytes.IndexByte(data[i:], '\n'); j >= 0 {
		return i + j + 1
	}
	return len(data)
}

// newline is the file's line ending.
func newline(data []byte) string {
	if bytes.Contains(data, []byte("\r\n")) {
		return "\r\n"
	}
	return "\n"
}

func splice(data []byte, start, end int, with string) []byte {
	out := make([]byte, 0, len(data)-(end-start)+len(with))
	out = append(out, data[:start]...)
	out = append(out, with...)
	return append(out, data[end:]...)
}

// Unimported reports whether no code or tool directive of the module whose
// go.mod is path, with data as its content, uses a package of the module
// name: go mod tidy then drops its requirement, unless a package the code
// imports needs it.
func (a *Adapter) Unimported(path string, data []byte, name string) bool {
	f, err := modfile.Parse(path, data, keepVersion)
	return err == nil && usesOf(filepath.Dir(path), f, name) == ""
}

// usesOf describes the first use of a package of module target in the
// module rooted at dir: an import in a .go file, or a tool directive. An
// import belongs to the required module with the longest matching path, as
// the go command resolves it. "" means nothing uses it.
func usesOf(dir string, f *modfile.File, target string) string {
	owners := []string{}
	if f.Module != nil {
		owners = append(owners, f.Module.Mod.Path)
	}
	for _, r := range f.Require {
		owners = append(owners, r.Mod.Path)
	}
	owner := func(pkg string) string {
		best := ""
		for _, m := range owners {
			if (pkg == m || strings.HasPrefix(pkg, m+"/")) && len(m) > len(best) {
				best = m
			}
		}
		return best
	}
	for _, t := range f.Tool {
		if owner(t.Path) == target {
			return "tool " + t.Path
		}
	}
	found := ""
	fset := token.NewFileSet()
	filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || found != "" {
			return fs.SkipDir
		}
		name := d.Name()
		if d.IsDir() {
			if path == dir {
				return nil
			}
			// The go command ignores these directories, and a directory with
			// its own go.mod is another module.
			if name == "vendor" || name == "testdata" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") ||
				fileExists(filepath.Join(path, "go.mod")) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return nil
		}
		for _, imp := range file.Imports {
			pkg, err := strconv.Unquote(imp.Path.Value)
			if err == nil && owner(pkg) == target {
				rel, _ := filepath.Rel(dir, path)
				found = "imported by " + filepath.ToSlash(rel)
				return fs.SkipAll
			}
		}
		return nil
	})
	return found
}
