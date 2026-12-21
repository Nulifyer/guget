package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// Config is scenarios.json: what the bench runs.
type Config struct {
	// Repos are public repositories, pinned, cloned into the cache.
	Repos []Repo `json:"repos"`
	// Commands are what a target can run; {name} in an argument is the
	// target's var of that name.
	Commands map[string]Command `json:"commands"`
	Targets  []Target           `json:"targets"`
}

// Repo is a public repository at one commit. Only guget reads a clone:
// none of its scripts or tools ever run.
type Repo struct {
	Name string `json:"name"`
	URL  string `json:"url"`
	SHA  string `json:"sha"`
}

// Command is one scenario's steps, each a guget command line without
// --project, which the bench adds.
type Command struct {
	Steps [][]string `json:"steps,omitempty"`
	// Writes runs each run on a fresh copy of the target.
	Writes bool `json:"writes,omitempty"`
	// TUI runs the TUI in a terminal until it has loaded.
	TUI bool `json:"tui,omitempty"`
}

// Target is a workspace the bench runs commands on: a committed fixture
// (a path in the guget module) or a pinned repository.
type Target struct {
	Name     string            `json:"name"`
	Fixture  string            `json:"fixture,omitempty"`
	Repo     string            `json:"repo,omitempty"`
	Commands []string          `json:"commands"`
	Vars     map[string]string `json:"vars,omitempty"`
}

// Scenario is one target running one command.
type Scenario struct {
	Name    string
	Target  Target
	Command string
	Spec    Command
	Steps   [][]string
}

func loadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("%s: %v", path, err)
	}
	return &c, nil
}

func (c *Config) repo(name string) (Repo, bool) {
	for _, r := range c.Repos {
		if r.Name == name {
			return r, true
		}
	}
	return Repo{}, false
}

var varRef = regexp.MustCompile(`\{([a-z]+)\}`)

// scenarios expands the targets' commands, keeping those only matches.
func (c *Config) scenarios(only *regexp.Regexp) ([]Scenario, error) {
	var out []Scenario
	for _, t := range c.Targets {
		for _, name := range t.Commands {
			spec, ok := c.Commands[name]
			if !ok {
				return nil, fmt.Errorf("target %s: no command %q", t.Name, name)
			}
			s := Scenario{Name: t.Name + "/" + name, Target: t, Command: name, Spec: spec}
			if only != nil && !only.MatchString(s.Name) {
				continue
			}
			for _, step := range spec.Steps {
				var argv []string
				for _, arg := range step {
					var missing string
					arg = varRef.ReplaceAllStringFunc(arg, func(ref string) string {
						v, ok := t.Vars[ref[1:len(ref)-1]]
						if !ok {
							missing = ref
						}
						return v
					})
					if missing != "" {
						return nil, fmt.Errorf("target %s, command %s: no var %s", t.Name, name, missing)
					}
					argv = append(argv, arg)
				}
				s.Steps = append(s.Steps, argv)
			}
			out = append(out, s)
		}
	}
	return out, nil
}

// moduleRoot is the guget module's directory, found above the working
// directory.
func moduleRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
		if err == nil && strings.HasPrefix(string(data), "module github.com/nulifyer/guget\n") {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("run from inside the guget module")
		}
		dir = parent
	}
}

// defaultCache is where clones, recordings and results go.
func defaultCache() string {
	if dir := os.Getenv("GUGET_TIMING_CACHE"); dir != "" {
		return dir
	}
	base, err := os.UserCacheDir()
	if err != nil {
		base = os.TempDir()
	}
	return filepath.Join(base, "guget-timing")
}

// gitEnv runs git without the user's or the system's configuration, so no
// filter, hook or credential helper of theirs runs on a clone.
func gitEnv(home string) []string {
	return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_TERMINAL_PROMPT=0", "LANG=C"}
}

func runGit(home, dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-c", "core.hooksPath=" + os.DevNull, "-c", "core.symlinks=false", "-c", "advice.detachedHead=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = gitEnv(home)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

// clone checks r out at its commit into the cache, once. Symlinks are
// checked out as plain files.
func clone(cache string, r Repo) (string, error) {
	dir := filepath.Join(cache, "repos", r.Name+"-"+r.SHA[:12])
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		return dir, nil
	}
	home, err := os.MkdirTemp("", "guget-timing-git-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(home)
	tmp := dir + ".partial"
	os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return "", err
	}
	steps := [][]string{
		{"init", "-q"},
		{"config", "core.symlinks", "false"},
		{"config", "core.hooksPath", os.DevNull},
		{"fetch", "-q", "--depth", "1", "--no-tags", r.URL, r.SHA},
		{"checkout", "-q", "FETCH_HEAD"},
	}
	for _, step := range steps {
		if _, err := runGit(home, tmp, step...); err != nil {
			return "", err
		}
	}
	head, err := runGit(home, tmp, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	if head != r.SHA {
		return "", fmt.Errorf("%s: checked out %s, want %s", r.Name, head, r.SHA)
	}
	return dir, os.Rename(tmp, dir)
}

// copyTree copies the directories and regular files under src to dst;
// symlinks and other files are left out.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		target := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			return os.MkdirAll(target, 0o755)
		case d.Type().IsRegular():
			return copyFile(path, target)
		}
		return nil
	})
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// cpuModel names the processor, where the system says.
func cpuModel() string {
	f, err := os.Open("/proc/cpuinfo")
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), ":"); ok && strings.TrimSpace(k) == "model name" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
