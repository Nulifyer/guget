package gomod

import (
	"bytes"
	"errors"
	"fmt"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// go mod tidy reads every package's imports as if every build tag but
// "ignore" were both set and unset (imports.AnyTags in the go command):
// a .go file counts unless its name starts with "_" or "." or its build
// constraint needs "ignore"; files named *_test.go give the test imports.

// errNoGo is a package directory with .go files none of which count.
var errNoGo = errors.New("build constraints exclude all Go files")

// scanPackage reads the imports and test imports of the package in dir,
// without "C" and the old appengine imports, as the go command's scanDir
// leaves them out.
func scanPackage(files modFiles, dir string) (imports, testImports []string, err error) {
	names, err := files.files(dir)
	if err != nil {
		return nil, nil, err
	}
	imp, test := map[string]bool{}, map[string]bool{}
	count := 0
	fset := token.NewFileSet()
	for _, name := range names {
		if strings.HasPrefix(name, "_") || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".go") {
			continue
		}
		src, err := files.read(dir, name)
		if err != nil {
			return nil, nil, err
		}
		if !buildsWithAnyTags(src) {
			continue
		}
		f, err := parser.ParseFile(fset, name, src, parser.ImportsOnly)
		if err != nil {
			return nil, nil, fmt.Errorf("reading %s: %w", name, err)
		}
		count++
		into := imp
		if strings.HasSuffix(name, "_test.go") {
			into = test
		}
		for _, spec := range f.Imports {
			p, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				continue
			}
			into[p] = true
		}
	}
	if count == 0 {
		return nil, nil, errNoGo
	}
	return importList(imp), importList(test), nil
}

func importList(set map[string]bool) []string {
	var out []string
	for p := range set {
		if p == "C" || p == "appengine" || strings.HasPrefix(p, "appengine/") ||
			p == "appengine_internal" || strings.HasPrefix(p, "appengine_internal/") {
			continue
		}
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// hasGoFiles reports whether dir holds any file named *.go, whatever its
// build constraints: where the go command looks for a package.
func hasGoFiles(files modFiles, dir string) (bool, error) {
	names, err := files.files(dir)
	if err != nil {
		return false, err
	}
	for _, name := range names {
		if strings.HasSuffix(name, ".go") {
			return true, nil
		}
	}
	return false, nil
}

// buildsWithAnyTags reports whether a file's build constraint lets it in
// under AnyTags: a //go:build line before the package clause decides,
// else every // +build line of the leading comment block must.
func buildsWithAnyTags(src []byte) bool {
	header, goBuild, ok := fileHeader(src)
	if !ok {
		return false
	}
	if goBuild != nil {
		x, err := constraint.Parse(string(goBuild))
		if err != nil {
			return false
		}
		return evalAnyTags(x, true)
	}
	for _, line := range bytes.Split(header, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if !constraint.IsPlusBuild(string(line)) {
			continue
		}
		x, err := constraint.Parse(string(line))
		if err != nil {
			continue
		}
		if !evalAnyTags(x, true) {
			return false
		}
	}
	return true
}

// evalAnyTags evaluates x with every tag but "ignore" matching whichever
// way helps (prefer), as the go command's matchTag does for the "*" tag.
func evalAnyTags(x constraint.Expr, prefer bool) bool {
	switch x := x.(type) {
	case *constraint.TagExpr:
		for _, c := range x.Tag {
			if !unicode.IsLetter(c) && !unicode.IsDigit(c) && c != '_' && c != '.' {
				return false
			}
		}
		return x.Tag != "" && x.Tag != "ignore" && prefer
	case *constraint.NotExpr:
		return !evalAnyTags(x.X, !prefer)
	case *constraint.AndExpr:
		return evalAnyTags(x.X, prefer) && evalAnyTags(x.Y, prefer)
	case *constraint.OrExpr:
		return evalAnyTags(x.X, prefer) || evalAnyTags(x.Y, prefer)
	}
	return false
}

// fileHeader finds a Go file's leading run of // comments and blank lines
// up to the last blank line before the first other text (where // +build
// lines count), and its //go:build line, which counts anywhere before the
// first text outside comments. ok is false for a file with two //go:build
// lines.
func fileHeader(src []byte) (header, goBuild []byte, ok bool) {
	end := 0
	p := src
	ended := false
	inSlashStar := false
lines:
	for len(p) > 0 {
		line := p
		if i := bytes.IndexByte(line, '\n'); i >= 0 {
			line, p = line[:i], p[i+1:]
		} else {
			p = p[len(p):]
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 && !ended {
			end = len(src) - len(p)
			continue
		}
		if !bytes.HasPrefix(line, []byte("//")) {
			ended = true
		}
		if !inSlashStar && isGoBuildLine(line) {
			if goBuild != nil {
				return nil, nil, false
			}
			goBuild = line
		}
		for len(line) > 0 {
			if inSlashStar {
				i := bytes.Index(line, []byte("*/"))
				if i < 0 {
					continue lines
				}
				inSlashStar = false
				line = bytes.TrimSpace(line[i+2:])
				continue
			}
			if bytes.HasPrefix(line, []byte("//")) {
				continue lines
			}
			if bytes.HasPrefix(line, []byte("/*")) {
				inSlashStar = true
				line = bytes.TrimSpace(line[2:])
				continue
			}
			break lines
		}
	}
	return src[:end], goBuild, true
}

func isGoBuildLine(line []byte) bool {
	rest, found := bytes.CutPrefix(line, []byte("//go:build"))
	if !found {
		return false
	}
	return len(rest) == 0 || len(bytes.TrimSpace(rest)) < len(rest)
}

// mainPackages lists the packages of the main module rooted at root, as
// the go command matches them for "all": every directory with a .go file
// that counts, skipping trees named testdata or starting with "." or "_",
// other modules' trees (a go.mod of their own), and what is below a vendor
// directory. Symbolic links to directories are not followed.
func mainPackages(root, modPath string) ([]string, error) {
	var out []string
	files := dirFiles{root: root, isLocal: true}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if rel == "." {
			rel = ""
		} else {
			elem := d.Name()
			if strings.HasPrefix(elem, ".") || strings.HasPrefix(elem, "_") || elem == "testdata" {
				return filepath.SkipDir
			}
			if info, err := os.Stat(filepath.Join(path, "go.mod")); err == nil && !info.IsDir() {
				return filepath.SkipDir
			}
		}
		name := modPath
		if rel != "" {
			name = modPath + "/" + rel
		}
		if _, _, err := scanPackage(files, rel); !errors.Is(err, errNoGo) {
			out = append(out, name)
		}
		if d.Name() == "vendor" && rel != "" {
			return filepath.SkipDir
		}
		return nil
	})
	sort.Strings(out)
	return out, err
}
