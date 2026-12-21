// Package gitrepo reads a repository's configuration and index the way git
// does, without running git. It reads only what it can read with the same
// result as git; anything else returns an error matching ErrUncertain, and
// the caller asks git instead.
package gitrepo

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ErrUncertain marks a repository, setting, or file this package can't read
// with the same result as git.
var ErrUncertain = errors.New("not readable without git")

type uncertainError struct{ reason string }

func (e *uncertainError) Error() string        { return e.reason }
func (e *uncertainError) Is(target error) bool { return target == ErrUncertain }

func uncertain(format string, args ...any) error {
	return &uncertainError{reason: fmt.Sprintf(format, args...)}
}

// Repo is a work tree whose .git entry git would use as found, with no
// environment variable redirecting it.
type Repo struct {
	// WorkTree is the work tree's top directory.
	WorkTree string
	// GitDir is the work tree's own git directory: .git, or the directory a
	// .git file names (linked worktrees and submodules).
	GitDir string
	// CommonDir holds the shared config, objects, and refs.
	CommonDir string
	// gitFile is the .git file's path when .git is a file.
	gitFile string
	// linked is set when GitDir has a commondir file.
	linked bool

	hashSize       int
	worktreeConfig bool
	reftable       bool
}

// overridingEnv names variables that change which repository, index, or
// config files git reads. With any of them set, git decides.
var overridingEnv = []string{
	"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE",
	"GIT_OBJECT_DIRECTORY", "GIT_CONFIG", "GIT_CONFIG_PARAMETERS",
	"GIT_TEST_ASSUME_DIFFERENT_OWNER",
}

// Open reads the repository whose work tree top is workTree, checking the
// same things git checks before it uses workTree/.git.
func Open(workTree string) (*Repo, error) {
	for _, name := range overridingEnv {
		if _, ok := os.LookupEnv(name); ok {
			return nil, uncertain("%s is set", name)
		}
	}
	r := &Repo{WorkTree: workTree, hashSize: 20}
	dotGit := filepath.Join(workTree, ".git")
	info, err := os.Stat(dotGit)
	if err != nil {
		return nil, uncertain("%s: %v", dotGit, err)
	}
	switch {
	case info.IsDir():
		r.GitDir = dotGit
	case info.Mode().IsRegular():
		gitDir, err := readGitFile(dotGit, info.Size())
		if err != nil {
			return nil, err
		}
		r.gitFile, r.GitDir = dotGit, gitDir
	default:
		return nil, uncertain("%s is neither a file nor a directory", dotGit)
	}
	if err := r.validate(); err != nil {
		return nil, err
	}
	// Git checks its physical working directory, the work tree.
	realWorkTree, err := filepath.EvalSymlinks(workTree)
	if err != nil {
		return nil, uncertain("%s: %v", workTree, err)
	}
	for _, path := range []string{r.gitFile, realWorkTree, r.GitDir} {
		if path == "" {
			continue
		}
		if owned, err := ownedByCurrentUser(path); err != nil || !owned {
			return nil, uncertain("%s isn't owned by the current user; git's safe.directory decides", path)
		}
	}
	if err := r.readFormat(); err != nil {
		return nil, err
	}
	return r, nil
}

// readGitFile follows a "gitdir: <path>" file to the real git directory.
func readGitFile(path string, size int64) (string, error) {
	if size > 1<<20 {
		return "", uncertain("%s is too large for a .git file", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", uncertain("%s: %v", path, err)
	}
	target, ok := bytes.CutPrefix(data, []byte("gitdir: "))
	if !ok {
		return "", uncertain("%s doesn't start with \"gitdir: \"", path)
	}
	target = bytes.TrimRight(target, "\r\n")
	if len(target) == 0 || bytes.IndexByte(target, 0) >= 0 {
		return "", uncertain("%s names no git directory", path)
	}
	dir := string(target)
	if !isAbsolute(dir) {
		dir = dirPrefix(path) + dir
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", uncertain("%s: %v", dir, err)
	}
	return real, nil
}

// validate checks what git's is_git_directory checks: a valid HEAD, and
// objects and refs directories in the common directory.
func (r *Repo) validate() error {
	head := filepath.Join(r.GitDir, "HEAD")
	if err := validateHead(head); err != nil {
		return err
	}
	r.CommonDir = r.GitDir
	commonFile := filepath.Join(r.GitDir, "commondir")
	if data, err := os.ReadFile(commonFile); err == nil {
		data = bytes.TrimRight(data, "\r\n")
		if len(data) == 0 {
			return uncertain("%s is empty", commonFile)
		}
		dir := string(data)
		if !isAbsolute(dir) {
			dir = r.GitDir + string(filepath.Separator) + dir
		}
		real, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return uncertain("%s: %v", dir, err)
		}
		r.CommonDir, r.linked = real, true
	} else if !errors.Is(err, os.ErrNotExist) {
		return uncertain("%s: %v", commonFile, err)
	}
	for _, name := range []string{"objects", "refs"} {
		if info, err := os.Stat(filepath.Join(r.CommonDir, name)); err != nil || !info.IsDir() {
			return uncertain("%s has no %s directory", r.CommonDir, name)
		}
	}
	return nil
}

func validateHead(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return uncertain("%s: %v", path, err)
	}
	if !info.Mode().IsRegular() {
		return uncertain("%s isn't a regular file", path)
	}
	data, err := readPrefix(path, 255)
	if err != nil {
		return uncertain("%s: %v", path, err)
	}
	if target, ok := bytes.CutPrefix(data, []byte("ref:")); ok {
		if bytes.HasPrefix(bytes.TrimLeft(target, " \t\n\r"), []byte("refs/")) {
			return nil
		}
	}
	if hexPrefix(data) >= 40 {
		return nil
	}
	return uncertain("%s isn't a valid HEAD", path)
}

func readPrefix(path string, n int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	buf := make([]byte, n)
	read := 0
	for read < n {
		m, err := f.Read(buf[read:])
		read += m
		if err != nil {
			break
		}
	}
	return buf[:read], nil
}

func hexPrefix(data []byte) int {
	n := 0
	for n < len(data) && strings.IndexByte("0123456789abcdefABCDEF", data[n]) >= 0 {
		n++
	}
	return n
}

// v0Extensions are the extensions git honours in a version 0 repository.
var v0Extensions = map[string]bool{"noop": true, "preciousobjects": true, "partialclone": true, "worktreeconfig": true}

// v1Extensions are the extensions git knows in a version 1 repository.
var v1Extensions = map[string]bool{
	"noop": true, "noop-v1": true, "preciousobjects": true, "partialclone": true, "worktreeconfig": true,
	"objectformat": true, "compatobjectformat": true, "refstorage": true, "relativeworktrees": true,
}

// readFormat reads the repository format from the common config file alone,
// as git does, without following includes.
func (r *Repo) readFormat() error {
	path := filepath.Join(r.CommonDir, "config")
	entries, err := readFlat(path)
	if err != nil {
		return err
	}
	version := 0
	extensions := map[string]*string{}
	var bare bool
	var worktree *string
	for _, e := range entries {
		switch {
		case e.key == "core.repositoryformatversion":
			if e.value == nil {
				return uncertain("%s: core.repositoryformatversion has no value", path)
			}
			v, ok := parseInt(*e.value)
			if !ok {
				return uncertain("%s: core.repositoryformatversion = %q", path, *e.value)
			}
			version = int(v)
		case strings.HasPrefix(e.key, "extensions."):
			extensions[strings.TrimPrefix(e.key, "extensions.")] = e.value
		case e.key == "core.bare":
			b, ok := parseBool(e.value)
			if !ok {
				return uncertain("%s: core.bare isn't a boolean", path)
			}
			bare = b
		case e.key == "core.worktree":
			if e.value == nil {
				return uncertain("%s: core.worktree has no value", path)
			}
			worktree = e.value
		}
	}
	if version != 0 && version != 1 {
		return uncertain("%s: repository format version %d", path, version)
	}
	for name, value := range extensions {
		known := v1Extensions
		if version == 0 {
			known = v0Extensions
		}
		if !known[name] {
			return uncertain("%s: extensions.%s", path, name)
		}
		switch name {
		case "worktreeconfig":
			b, ok := parseBool(value)
			if !ok {
				return uncertain("%s: extensions.worktreeConfig isn't a boolean", path)
			}
			r.worktreeConfig = b
		case "objectformat":
			if value == nil {
				return uncertain("%s: extensions.objectFormat has no value", path)
			}
			switch strings.ToLower(*value) {
			case "sha1":
				r.hashSize = 20
			case "sha256":
				r.hashSize = 32
			default:
				return uncertain("%s: object format %q", path, *value)
			}
		case "refstorage":
			if value == nil {
				return uncertain("%s: extensions.refStorage has no value", path)
			}
			switch *value {
			case "files":
			case "reftable":
				r.reftable = true
			default:
				return uncertain("%s: ref storage %q", path, *value)
			}
		}
	}
	// A linked worktree ignores the shared core.bare and core.worktree.
	if !r.linked {
		if bare {
			return uncertain("%s sets core.bare", path)
		}
		if worktree != nil && !r.isWorkTree(*worktree) {
			return uncertain("%s sets core.worktree to another directory", path)
		}
	}
	if r.worktreeConfig {
		worktreePath := filepath.Join(r.GitDir, "config.worktree")
		entries, err := readFlat(worktreePath)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if e.key == "core.bare" || e.key == "core.worktree" {
				return uncertain("%s sets %s", worktreePath, e.key)
			}
		}
	}
	return nil
}

// isWorkTree reports whether a core.worktree value, relative to the git
// directory, names the work tree, as it does for a submodule.
func (r *Repo) isWorkTree(value string) bool {
	if value == "" {
		return false
	}
	if !isAbsolute(value) {
		value = r.GitDir + string(filepath.Separator) + value
	}
	configured, err := filepath.EvalSymlinks(value)
	if err != nil {
		return false
	}
	actual, err := filepath.EvalSymlinks(r.WorkTree)
	return err == nil && configured == actual
}

// readFlat parses one config file without following includes. A missing
// file has no entries.
func readFlat(path string) ([]rawEntry, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) || isNotDir(err) {
		return nil, nil
	}
	if err != nil {
		return nil, uncertain("%s: %v", path, err)
	}
	var entries []rawEntry
	if err := parseConfig(data, func(key string, value *string) error {
		entries = append(entries, rawEntry{key: key, value: value})
		return nil
	}); err != nil {
		return nil, uncertain("%s: %v", path, err)
	}
	return entries, nil
}

type rawEntry struct {
	key   string
	value *string
}

// parseBool follows git_config_bool: no value is true, an empty value is
// false, and an integer is true unless zero.
func parseBool(value *string) (bool, bool) {
	if value == nil {
		return true, true
	}
	v := *value
	switch strings.ToLower(v) {
	case "true", "yes", "on":
		return true, true
	case "false", "no", "off", "":
		return false, true
	}
	n, ok := parseInt(v)
	return n != 0, ok
}

// parseInt reads a plain decimal integer with git_parse_int's optional k, m,
// or g unit suffix. Other forms git also accepts are reported as unreadable.
func parseInt(v string) (int64, bool) {
	scale := int64(1)
	if n := len(v); n > 0 {
		switch v[n-1] {
		case 'k', 'K':
			scale, v = 1<<10, v[:n-1]
		case 'm', 'M':
			scale, v = 1<<20, v[:n-1]
		case 'g', 'G':
			scale, v = 1<<30, v[:n-1]
		}
	}
	digits := strings.TrimPrefix(strings.TrimPrefix(v, "-"), "+")
	if digits == "" || strings.Trim(digits, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, false
	}
	return n * scale, true
}
