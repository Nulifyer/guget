package gitrepo

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// systemConfigFiles returns the system config files git reads. Where git
// was built decides the location, so only known installs are read: their
// own file, plus files such installs may also read, which must say nothing
// about the requested keys or includes. An empty gitPath means no git is
// installed.
func systemConfigFiles(gitPath string, c *configReader) ([]string, error) {
	if raw, ok := os.LookupEnv("GIT_CONFIG_NOSYSTEM"); ok {
		skip, valid := parseBool(&raw)
		if !valid {
			return nil, uncertain("GIT_CONFIG_NOSYSTEM = %q", raw)
		}
		if skip {
			return nil, nil
		}
	}
	if path, ok := os.LookupEnv("GIT_CONFIG_SYSTEM"); ok {
		if path == "" {
			return nil, nil
		}
		return []string{path}, nil
	}
	if gitPath == "" {
		// No git is installed: read the file other git readers take.
		if runtime.GOOS == "windows" {
			return nil, nil
		}
		return []string{"/etc/gitconfig"}, nil
	}
	real, err := filepath.EvalSymlinks(gitPath)
	if err != nil {
		return nil, uncertain("%s: %v", gitPath, err)
	}
	read, possible, ok := knownSystemConfig(real)
	if !ok {
		return nil, uncertain("unknown git install %s", real)
	}
	for _, path := range possible {
		relevant, err := c.mentions(path)
		if err != nil {
			return nil, err
		}
		if relevant {
			return nil, uncertain("%s may be read by %s", path, real)
		}
	}
	return read, nil
}

// knownSystemConfig maps a git executable's real path to the system config
// it reads (read) and files it may read too (possible).
func knownSystemConfig(real string) (read, possible []string, ok bool) {
	slash := filepath.ToSlash(real)
	if runtime.GOOS == "windows" {
		// Git for Windows: <root>\cmd\git.exe, <root>\bin\git.exe, or
		// <root>\<mingw64|clangarm64|mingw32>\bin\git.exe.
		lower := strings.ToLower(slash)
		root := ""
		for _, suffix := range []string{"/cmd/git.exe", "/mingw64/bin/git.exe", "/clangarm64/bin/git.exe", "/mingw32/bin/git.exe", "/bin/git.exe"} {
			if strings.HasSuffix(lower, suffix) {
				root = real[:len(real)-len(suffix)]
				break
			}
		}
		if root == "" {
			return nil, nil, false
		}
		read = []string{filepath.Join(root, "etc", "gitconfig")}
		possible = []string{
			filepath.Join(root, "mingw64", "etc", "gitconfig"),
			filepath.Join(root, "clangarm64", "etc", "gitconfig"),
			filepath.Join(root, "mingw32", "etc", "gitconfig"),
		}
		if data := os.Getenv("PROGRAMDATA"); data != "" {
			possible = append(possible, filepath.Join(data, "Git", "config"))
		}
		return read, possible, true
	}
	// Homebrew: <prefix>/Cellar/git/<version>/bin/git reads <prefix>/etc/gitconfig.
	if dir, ok := strings.CutSuffix(slash, "/bin/git"); ok {
		if i := strings.LastIndex(dir, "/Cellar/git/"); i >= 0 && !strings.Contains(dir[i+len("/Cellar/git/"):], "/") {
			return []string{filepath.FromSlash(dir[:i] + "/etc/gitconfig")}, nil, true
		}
	}
	if runtime.GOOS == "darwin" {
		// Apple's git, behind the /usr/bin/git shim or in the developer tools.
		switch {
		case slash == "/usr/bin/git",
			strings.HasSuffix(slash, "/Developer/usr/bin/git"),
			strings.HasPrefix(slash, "/Library/Developer/CommandLineTools/usr/bin/"):
			return nil, []string{
				"/etc/gitconfig",
				"/Library/Developer/CommandLineTools/usr/share/git-core/gitconfig",
				"/Applications/Xcode.app/Contents/Developer/usr/share/git-core/gitconfig",
			}, true
		}
		return nil, nil, false
	}
	switch slash {
	case "/usr/bin/git", "/bin/git", "/usr/lib/git-core/git", "/usr/libexec/git-core/git":
		return []string{"/etc/gitconfig"}, nil, true
	case "/usr/local/bin/git":
		return nil, []string{"/usr/local/etc/gitconfig", "/etc/gitconfig"}, true
	}
	return nil, nil, false
}

// mentions reports whether a config file sets one of the requested keys or
// includes another file. A missing file mentions nothing.
func (c *configReader) mentions(path string) (bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) || isNotDir(err) {
		return false, nil
	}
	if err != nil {
		return false, uncertain("%s: %v", path, err)
	}
	found := false
	err = parseConfig(data, func(key string, _ *string) error {
		if key == "include.path" || strings.HasPrefix(key, "includeif.") {
			found = true
		}
		for _, want := range c.keys {
			found = found || key == want
		}
		return nil
	})
	if err != nil {
		return false, uncertain("%s: bad config syntax", path)
	}
	return found, nil
}
