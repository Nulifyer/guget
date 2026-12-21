package gitrepo

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// ConfigEntry is one value of a requested key, in the order git reads it.
type ConfigEntry struct {
	// Key is the lower-case variable name, such as "core.excludesfile".
	Key string
	// Value is the value as git prints it, before any --path expansion.
	Value string
	// HasValue is false for a key written without "=".
	HasValue bool
}

// maxIncludeDepth is git's MAX_INCLUDE_DEPTH.
const maxIncludeDepth = 10

// Config returns every value of keys (lower-case section.key names without a
// subsection) that "git config --get-regexp" run in the work tree would list:
// the system, global, repository, and worktree files with their includes,
// then GIT_CONFIG_COUNT variables. gitPath is the git that would run; it
// decides where the system file is.
func (r *Repo) Config(gitPath string, keys ...string) ([]ConfigEntry, error) {
	c := &configReader{repo: r, keys: keys}
	system, err := systemConfigFiles(gitPath, c)
	if err != nil {
		return nil, err
	}
	for _, path := range system {
		if err := c.readFile(path, false); err != nil {
			return nil, err
		}
	}
	for _, path := range globalConfigFiles() {
		if err := c.readFile(path, true); err != nil {
			return nil, err
		}
	}
	if err := c.readFile(filepath.Join(r.CommonDir, "config"), false); err != nil {
		return nil, err
	}
	if r.worktreeConfig {
		if err := c.readFile(filepath.Join(r.GitDir, "config.worktree"), false); err != nil {
			return nil, err
		}
	}
	if err := c.readEnv(); err != nil {
		return nil, err
	}
	return c.entries, nil
}

type configReader struct {
	repo    *Repo
	keys    []string
	entries []ConfigEntry
	depth   int
}

// readFile reads one config file and the files it includes. A missing file
// is skipped; a global file git can't read is skipped too.
func (c *configReader) readFile(path string, skipDenied bool) error {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || isNotDir(err) || skipDenied && errors.Is(err, fs.ErrPermission) {
			return nil
		}
		return uncertain("%s: %v", path, err)
	}
	err = parseConfig(data, func(key string, value *string) error {
		return c.variable(path, key, value)
	})
	if errors.Is(err, errBadConfig) {
		return uncertain("%s: bad config syntax", path)
	}
	return err
}

func (c *configReader) variable(file, key string, value *string) error {
	if slices.Contains(c.keys, key) {
		entry := ConfigEntry{Key: key, HasValue: value != nil}
		if value != nil {
			entry.Value = *value
		}
		c.entries = append(c.entries, entry)
	}
	if key == "include.path" {
		return c.include(file, value)
	}
	section, rest, _ := strings.Cut(key, ".")
	dot := strings.LastIndexByte(rest, '.')
	if section != "includeif" || dot < 0 || rest[dot+1:] != "path" {
		return nil
	}
	match, err := c.condition(file, rest[:dot])
	if err != nil || !match {
		return err
	}
	return c.include(file, value)
}

// include reads an include.path file, relative to the including file.
func (c *configReader) include(file string, value *string) error {
	if value == nil {
		return uncertain("%s: include path without a value", file)
	}
	path, err := interpolate(*value, false)
	if err != nil {
		return err
	}
	if !isAbsolute(path) {
		if file == "" {
			return uncertain("relative include outside a file")
		}
		path = dirPrefix(file) + path
	}
	c.depth++
	if c.depth > maxIncludeDepth {
		return uncertain("%s: includes nested too deeply", path)
	}
	err = c.readFile(path, false)
	c.depth--
	return err
}

// readEnv reads GIT_CONFIG_COUNT, GIT_CONFIG_KEY_<n>, and GIT_CONFIG_VALUE_<n>.
func (c *configReader) readEnv() error {
	raw, ok := os.LookupEnv("GIT_CONFIG_COUNT")
	if !ok || raw == "" {
		return nil
	}
	count, err := strconv.ParseUint(raw, 10, 31)
	if err != nil {
		return uncertain("GIT_CONFIG_COUNT = %q", raw)
	}
	for i := range int(count) {
		n := strconv.Itoa(i)
		key, ok := os.LookupEnv("GIT_CONFIG_KEY_" + n)
		if !ok || key == "" {
			return uncertain("GIT_CONFIG_KEY_%s is missing", n)
		}
		value, ok := os.LookupEnv("GIT_CONFIG_VALUE_" + n)
		if !ok {
			return uncertain("GIT_CONFIG_VALUE_%s is missing", n)
		}
		canonical, ok := canonicalKey(key)
		if !ok {
			return uncertain("GIT_CONFIG_KEY_%s = %q", n, key)
		}
		if canonical == "include.path" || strings.HasPrefix(canonical, "includeif.") {
			return uncertain("GIT_CONFIG_KEY_%s includes a file", n)
		}
		if slices.Contains(c.keys, canonical) {
			c.entries = append(c.entries, ConfigEntry{Key: canonical, Value: value, HasValue: true})
		}
	}
	return nil
}

// canonicalKey lower-cases a section.key name with no subsection. A name
// with a subsection keeps it as written; other forms aren't read.
func canonicalKey(key string) (string, bool) {
	first := strings.IndexByte(key, '.')
	last := strings.LastIndexByte(key, '.')
	if first <= 0 || last == len(key)-1 {
		return "", false
	}
	section, name := key[:first], key[last+1:]
	for i := range len(section) {
		if !isKeyChar(section[i]) {
			return "", false
		}
	}
	if !isAlpha(name[0]) {
		return "", false
	}
	for i := range len(name) {
		if !isKeyChar(name[i]) {
			return "", false
		}
	}
	return strings.ToLower(section) + key[first:last+1] + strings.ToLower(name), true
}

// globalConfigFiles are the user's files in the order git reads them: the
// XDG file, then ~/.gitconfig, or GIT_CONFIG_GLOBAL alone.
func globalConfigFiles() []string {
	if global, ok := os.LookupEnv("GIT_CONFIG_GLOBAL"); ok {
		if global == "" {
			return nil
		}
		return []string{global}
	}
	var files []string
	home, haveHome := gitHome()
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		files = append(files, filepath.Join(xdg, "git", "config"))
	} else if haveHome {
		files = append(files, filepath.Join(home, ".config", "git", "config"))
	}
	if haveHome {
		files = append(files, filepath.Join(home, ".gitconfig"))
	}
	return files
}

// gitHome is the HOME git uses. Git for Windows sets HOME, when it's unset,
// from HOMEDRIVE and HOMEPATH, or else USERPROFILE.
func gitHome() (string, bool) {
	if home, ok := os.LookupEnv("HOME"); ok {
		return home, true
	}
	if runtime.GOOS != "windows" {
		return "", false
	}
	if drive, path := os.Getenv("HOMEDRIVE"), os.Getenv("HOMEPATH"); drive != "" && path != "" {
		if info, err := os.Stat(drive + path); err == nil && info.IsDir() {
			return drive + path, true
		}
	}
	if profile := os.Getenv("USERPROFILE"); profile != "" {
		return profile, true
	}
	return "", false
}

// InterpolatePath expands a path value as "git config --path" does: a
// leading "~/" or "~" is the home directory. Forms that need git's own
// knowledge (~user, %(prefix)/, :(optional)) are reported as unreadable.
func InterpolatePath(value string) (string, error) {
	return interpolate(value, false)
}

func interpolate(value string, realHome bool) (string, error) {
	if strings.HasPrefix(value, "%(prefix)/") || strings.HasPrefix(value, ":(") {
		return "", uncertain("path %q needs git to expand", value)
	}
	if !strings.HasPrefix(value, "~") {
		return value, nil
	}
	user, rest, _ := strings.Cut(value[1:], "/")
	if user != "" {
		return "", uncertain("path %q names another user's home", value)
	}
	home, ok := gitHome()
	if !ok {
		return "", uncertain("path %q needs HOME", value)
	}
	if realHome {
		real, err := filepath.EvalSymlinks(home)
		if err != nil {
			return "", uncertain("HOME: %v", err)
		}
		home = real
	}
	if runtime.GOOS == "windows" {
		home = filepath.ToSlash(home)
	}
	if rest == "" && !strings.Contains(value, "/") {
		return home, nil
	}
	return home + "/" + rest, nil
}

// isAbsolute follows git's is_absolute_path, which on Windows also counts a
// path starting with a slash.
func isAbsolute(path string) bool {
	if runtime.GOOS == "windows" {
		if path != "" && (path[0] == '/' || path[0] == '\\') {
			return true
		}
		return len(path) >= 2 && isAlpha(path[0]) && path[1] == ':'
	}
	return strings.HasPrefix(path, "/")
}

// dirPrefix is path up to and including its last separator, as git joins a
// relative path to it without cleaning.
func dirPrefix(path string) string {
	i := strings.LastIndexByte(path, '/')
	if runtime.GOOS == "windows" {
		i = max(i, strings.LastIndexByte(path, '\\'))
	}
	return path[:i+1]
}

func isNotDir(err error) bool {
	return errors.Is(err, syscall.ENOTDIR)
}
