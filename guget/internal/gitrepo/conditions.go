package gitrepo

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// condition evaluates an [includeIf "<cond>"] section as git does. Unknown
// conditions are false, as in git; hasconfig needs every remote URL, so git
// decides it.
func (c *configReader) condition(file, cond string) (bool, error) {
	if pattern, ok := strings.CutPrefix(cond, "gitdir:"); ok {
		return c.repo.gitDirMatches(file, pattern, false)
	}
	if pattern, ok := strings.CutPrefix(cond, "gitdir/i:"); ok {
		return c.repo.gitDirMatches(file, pattern, true)
	}
	if pattern, ok := strings.CutPrefix(cond, "onbranch:"); ok {
		return c.repo.onBranch(pattern)
	}
	if strings.HasPrefix(cond, "hasconfig:remote.*.url:") {
		return false, uncertain("includeIf %q needs git", cond)
	}
	return false, nil
}

// gitDirMatches follows git's include_by_gitdir: the pattern is matched
// against the real path of the git directory, then against its absolute
// path as git spells it.
func (r *Repo) gitDirMatches(file, pattern string, fold bool) (bool, error) {
	if runtime.GOOS == "windows" && strings.ContainsRune(pattern, '\\') {
		return false, uncertain("includeIf gitdir pattern %q uses backslashes", pattern)
	}
	// Without HOME, git leaves "~/" patterns as written.
	if _, ok := gitHome(); ok || !strings.HasPrefix(pattern, "~/") && pattern != "~" {
		expanded, err := interpolate(pattern, true)
		if err != nil {
			return false, err
		}
		pattern = expanded
	}
	prefix := 0
	if len(pattern) >= 2 && pattern[0] == '.' && isDirSep(pattern[1]) {
		if file == "" {
			return false, uncertain("relative includeIf gitdir outside a file")
		}
		real, err := filepath.EvalSymlinks(file)
		if err != nil {
			return false, uncertain("%s: %v", file, err)
		}
		real = slashed(real)
		dir := real[:strings.LastIndexByte(real, '/')]
		pattern = dir + pattern[1:]
		prefix = len(dir) + 1
	} else if !isAbsolute(pattern) {
		pattern = "**/" + pattern
	}
	if strings.HasSuffix(pattern, "/") {
		pattern += "**"
	}
	if strings.ContainsRune(pattern[prefix:], '[') {
		return false, uncertain("includeIf gitdir pattern %q uses a bracket expression", pattern)
	}
	real, err := filepath.EvalSymlinks(r.GitDir)
	if err != nil {
		return false, uncertain("%s: %v", r.GitDir, err)
	}
	texts := []string{slashed(real)}
	if r.gitFile == "" {
		// Git keeps ".git" relative here and makes it absolute from $PWD when
		// $PWD is the work tree, or from the physical working directory.
		cwd, err := filepath.EvalSymlinks(r.WorkTree)
		if err != nil {
			return false, uncertain("%s: %v", r.WorkTree, err)
		}
		base := cwd
		if pwd := os.Getenv("PWD"); pwd != "" && pwd != cwd && sameFile(pwd, cwd) {
			base = pwd
		}
		texts = append(texts, slashed(strings.TrimSuffix(base, string(filepath.Separator))+"/.git"))
	}
	for _, text := range texts {
		match, err := matchGitDir(pattern, text, prefix, fold)
		if err != nil || match {
			return match, err
		}
	}
	return false, nil
}

func matchGitDir(pattern, text string, prefix int, fold bool) (bool, error) {
	match := func(fold bool) bool {
		if len(text) < prefix {
			return false
		}
		if fold && !strings.EqualFold(pattern[:prefix], text[:prefix]) || !fold && pattern[:prefix] != text[:prefix] {
			return false
		}
		return wildmatch(pattern[prefix:], text[prefix:], true, fold)
	}
	result := match(fold)
	// Git for Windows spells real paths its own way; when letter case alone
	// decides the match, git decides.
	if runtime.GOOS == "windows" && !fold && result != match(true) {
		return false, uncertain("includeIf gitdir %q matches %q only ignoring case", pattern, text)
	}
	return result, nil
}

// onBranch follows git's include_by_branch: the pattern is matched against
// the branch HEAD names.
func (r *Repo) onBranch(pattern string) (bool, error) {
	if r.reftable {
		return false, uncertain("includeIf onbranch in a reftable repository")
	}
	if strings.ContainsRune(pattern, '[') {
		return false, uncertain("includeIf onbranch pattern %q uses a bracket expression", pattern)
	}
	data, err := os.ReadFile(filepath.Join(r.GitDir, "HEAD"))
	if err != nil {
		return false, uncertain("HEAD: %v", err)
	}
	target, ok := bytes.CutPrefix(data, []byte("ref:"))
	if !ok {
		return false, nil
	}
	ref := string(bytes.TrimRight(bytes.TrimLeft(target, " \t\n\r"), " \t\n\r"))
	branch, ok := strings.CutPrefix(ref, "refs/heads/")
	if !ok {
		return false, uncertain("HEAD points to %s", ref)
	}
	// A branch that is itself a symbolic ref resolves further.
	loose, err := os.ReadFile(filepath.Join(r.CommonDir, filepath.FromSlash(ref)))
	if err == nil && bytes.HasPrefix(loose, []byte("ref:")) {
		return false, uncertain("%s is a symbolic ref", ref)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) && !isNotDir(err) {
		return false, uncertain("%s: %v", ref, err)
	}
	if strings.HasSuffix(pattern, "/") {
		pattern += "**"
	}
	return wildmatch(pattern, branch, true, false), nil
}

func isDirSep(c byte) bool {
	return c == '/' || runtime.GOOS == "windows" && c == '\\'
}

func slashed(path string) string {
	if runtime.GOOS == "windows" {
		return filepath.ToSlash(path)
	}
	return path
}

func sameFile(a, b string) bool {
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	return err == nil && os.SameFile(ai, bi)
}
