package gitrepo

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// These tests compare the native reads with git's own output on
// repositories git builds in temporary directories.

var configKeys = []string{"core.excludesfile", "core.ignorecase"}

// isolateGit points git and this package at empty temporary user and system
// configuration, and clears variables that would redirect either.
func isolateGit(t *testing.T) (home, gitPath string) {
	t.Helper()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	home = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_SYSTEM", filepath.Join(home, "system-gitconfig"))
	for _, name := range append(slices.Clone(overridingEnv), "XDG_CONFIG_HOME", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM", "GIT_CONFIG_COUNT") {
		t.Setenv(name, "")
		os.Unsetenv(name)
	}
	for _, name := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(name, "guget")
	}
	for _, name := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(name, "guget@example.invalid")
	}
	return home, gitPath
}

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, stderr.String())
	}
	return string(out)
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func initRepo(t *testing.T, args ...string) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "repo")
	run(t, t.TempDir(), append([]string{"init", "-q", "-b", "main"}, append(args, root)...)...)
	return root
}

func commitFiles(t *testing.T, root string, files ...string) {
	t.Helper()
	for _, name := range files {
		write(t, filepath.Join(root, filepath.FromSlash(name)), name+"\n")
	}
	run(t, root, append([]string{"add", "--"}, files...)...)
	run(t, root, "commit", "-q", "-m", "files")
}

// gitConfig is what "git config --path --get-regexp" prints for the keys.
func gitConfig(t *testing.T, root string) []ConfigEntry {
	t.Helper()
	cmd := exec.Command("git", "-C", root, "config", "-z", "--path", "--get-regexp", `^core\.(excludesfile|ignorecase)$`)
	out, err := cmd.Output()
	var exit *exec.ExitError
	if err != nil && !(errors.As(err, &exit) && exit.ExitCode() == 1) {
		t.Fatalf("git config: %v", err)
	}
	var entries []ConfigEntry
	for _, entry := range strings.Split(string(out), "\x00") {
		if entry == "" {
			continue
		}
		key, value, hasValue := strings.Cut(entry, "\n")
		entries = append(entries, ConfigEntry{Key: key, Value: value, HasValue: hasValue})
	}
	return entries
}

// lastValue is the value of key that wins. On a case-insensitive disk git
// init adds core.ignorecase to the repository's own file, after the rest.
func lastValue(entries []ConfigEntry, key string) string {
	value := ""
	for _, e := range entries {
		if e.Key == key {
			value = e.Value
		}
	}
	return value
}

func nativeConfig(t *testing.T, root, gitPath string) []ConfigEntry {
	t.Helper()
	repo, err := Open(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	entries, err := repo.Config(gitPath, configKeys...)
	if err != nil {
		t.Fatalf("Config: %v", err)
	}
	for i := range entries {
		if entries[i].Value, err = InterpolatePath(entries[i].Value); err != nil {
			t.Fatal(err)
		}
	}
	return entries
}

func requireSameConfig(t *testing.T, root, gitPath string, want ...ConfigEntry) {
	t.Helper()
	fromGit := gitConfig(t, root)
	native := nativeConfig(t, root, gitPath)
	if !slices.Equal(native, fromGit) {
		t.Fatalf("native config = %+v\ngit config = %+v", native, fromGit)
	}
	if want != nil && !slices.Equal(native, want) {
		t.Fatalf("config = %+v; want %+v", native, want)
	}
}

func gitTracked(t *testing.T, root string) []string {
	t.Helper()
	paths := strings.Split(run(t, root, "ls-files", "-z", "--cached"), "\x00")
	paths = slices.DeleteFunc(paths, func(p string) bool { return p == "" })
	slices.Sort(paths)
	return paths
}

func requireSameTracked(t *testing.T, root string) []string {
	t.Helper()
	repo, err := Open(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	native, err := repo.TrackedPaths()
	if err != nil {
		t.Fatalf("TrackedPaths: %v", err)
	}
	slices.Sort(native)
	if fromGit := gitTracked(t, root); !slices.Equal(native, fromGit) {
		t.Fatalf("native paths = %q\ngit paths = %q", native, fromGit)
	}
	return native
}

func indexVersion(t *testing.T, root string) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, ".git", "index"))
	if err != nil {
		t.Fatal(err)
	}
	return int(data[7])
}

func TestTrackedPathsMatchGitPlain(t *testing.T) {
	isolateGit(t)
	root := initRepo(t)
	commitFiles(t, root, "a.txt", "dir/b.txt", "dir/sub/c.txt", "z/with space.txt", "ünïcode/ñ.txt")
	requireSameTracked(t, root)
	if v := indexVersion(t, root); v != 2 {
		t.Fatalf("index version = %d; the test wants git's default 2", v)
	}
}

func TestTrackedPathsMatchGitVersion4(t *testing.T) {
	isolateGit(t)
	root := initRepo(t)
	commitFiles(t, root, "src/app/main.go", "src/app/main_test.go", "src/lib/a.go", "src/lib/ab.go", "x.txt")
	run(t, root, "update-index", "--index-version", "4")
	if v := indexVersion(t, root); v != 4 {
		t.Fatalf("index version = %d", v)
	}
	requireSameTracked(t, root)
}

func TestTrackedPathsMatchGitExtendedFlags(t *testing.T) {
	isolateGit(t)
	root := initRepo(t)
	commitFiles(t, root, "kept.txt", "skipped/one.txt")
	write(t, filepath.Join(root, "intent.txt"), "later\n")
	run(t, root, "add", "-N", "intent.txt")
	run(t, root, "update-index", "--skip-worktree", "skipped/one.txt")
	if v := indexVersion(t, root); v != 3 {
		t.Fatalf("index version = %d; extended flags need 3", v)
	}
	if got := requireSameTracked(t, root); !slices.Contains(got, "intent.txt") || !slices.Contains(got, "skipped/one.txt") {
		t.Fatalf("paths = %q", got)
	}
}

func TestTrackedPathsMatchGitLongPathsAndManyEntries(t *testing.T) {
	isolateGit(t)
	root := initRepo(t)
	blob := strings.TrimSpace(run(t, root, "hash-object", "-w", "--stdin"))
	long := strings.Repeat("deep/", 900) + "file.txt"
	var info strings.Builder
	info.WriteString("100644 " + blob + "\t" + long + "\n")
	for i := range 3000 {
		info.WriteString("100644 " + blob + "\tpkg/" + strings.Repeat("n", i%40) + "/f" + string(rune('a'+i%26)) + strconv.Itoa(i) + ".txt\n")
	}
	cmd := exec.Command("git", "update-index", "--index-info")
	cmd.Dir = root
	cmd.Stdin = strings.NewReader(info.String())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("update-index: %v\n%s", err, out)
	}
	if got := requireSameTracked(t, root); !slices.Contains(got, long) {
		t.Fatal("the path longer than 4095 bytes is missing")
	}
	run(t, root, "update-index", "--index-version", "4")
	requireSameTracked(t, root)
}

func TestTrackedPathsMatchGitSparseCheckout(t *testing.T) {
	isolateGit(t)
	root := initRepo(t)
	commitFiles(t, root, "top.txt", "in/a.txt", "out/b.txt", "out/deeper/c.txt")
	run(t, root, "sparse-checkout", "set", "--cone", "in")
	if _, err := os.Stat(filepath.Join(root, "out")); err == nil {
		t.Fatal("sparse checkout left out/ in the work tree")
	}
	if got := requireSameTracked(t, root); !slices.Contains(got, "out/deeper/c.txt") {
		t.Fatalf("paths = %q; skip-worktree entries are listed", got)
	}
}

func TestTrackedPathsLeavesSparseIndexToGit(t *testing.T) {
	isolateGit(t)
	root := initRepo(t)
	commitFiles(t, root, "top.txt", "in/a.txt", "out/b.txt")
	run(t, root, "sparse-checkout", "set", "--cone", "--sparse-index", "in")
	repo, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.TrackedPaths(); !errors.Is(err, ErrUncertain) {
		t.Fatalf("err = %v; a sparse index must be left to git", err)
	}
}

func TestTrackedPathsMatchGitSplitIndex(t *testing.T) {
	for _, version := range []string{"2", "4"} {
		t.Run("v"+version, func(t *testing.T) {
			isolateGit(t)
			root := initRepo(t)
			// Enough entries that the changes below stay under
			// splitIndex.maxPercentChange and land in the split index.
			var files []string
			for i := range 40 {
				files = append(files, "f"+strconv.Itoa(i)+".txt")
			}
			commitFiles(t, root, files...)
			run(t, root, "update-index", "--index-version", version)
			run(t, root, "update-index", "--split-index")
			write(t, filepath.Join(root, "f3.txt"), "changed\n")
			run(t, root, "add", "f3.txt")
			run(t, root, "rm", "-q", "f5.txt")
			write(t, filepath.Join(root, "new/f.txt"), "new\n")
			run(t, root, "add", "new/f.txt")

			data, err := os.ReadFile(filepath.Join(root, ".git", "index"))
			if err != nil {
				t.Fatal(err)
			}
			idx, err := parseIndex(data, 20)
			if err != nil {
				t.Fatal(err)
			}
			if idx.base == nil || len(idx.deleted) != 1 || len(idx.replaced) == 0 || strconv.Itoa(int(data[7])) != version {
				t.Fatalf("version %d, base %x, deleted %v, replaced %d; the test wants a split index with each kind of change", data[7], idx.base, idx.deleted, len(idx.replaced))
			}
			got := requireSameTracked(t, root)
			if slices.Contains(got, "f5.txt") || !slices.Contains(got, "f3.txt") || !slices.Contains(got, "new/f.txt") {
				t.Fatalf("paths = %q", got)
			}
		})
	}
}

func TestTrackedPathsMatchGitUnmergedEntries(t *testing.T) {
	isolateGit(t)
	root := initRepo(t)
	commitFiles(t, root, "same.txt", "conflict.txt")
	run(t, root, "checkout", "-q", "-b", "other")
	write(t, filepath.Join(root, "conflict.txt"), "other\n")
	run(t, root, "commit", "-q", "-am", "other")
	run(t, root, "checkout", "-q", "main")
	write(t, filepath.Join(root, "conflict.txt"), "main\n")
	run(t, root, "commit", "-q", "-am", "main")
	cmd := exec.Command("git", "merge", "-q", "other")
	cmd.Dir = root
	if err := cmd.Run(); err == nil {
		t.Fatal("the merge was meant to conflict")
	}
	got := requireSameTracked(t, root)
	if n := strings.Count(strings.Join(got, "\n"), "conflict.txt"); n < 2 {
		t.Fatalf("paths = %q; each conflict stage is listed", got)
	}
}

func TestTrackedPathsMatchGitWorktreeAndSubmodule(t *testing.T) {
	isolateGit(t)
	root := initRepo(t)
	commitFiles(t, root, "main.txt", "shared/x.txt")
	worktree := filepath.Join(filepath.Dir(root), "wt")
	run(t, root, "worktree", "add", "-q", "-b", "side", worktree)
	commitFiles(t, worktree, "side-only.txt")
	got := requireSameTracked(t, worktree)
	if !slices.Contains(got, "side-only.txt") {
		t.Fatalf("worktree paths = %q", got)
	}
	repo, err := Open(worktree)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(filepath.ToSlash(repo.GitDir), ".git/worktrees/wt") || repo.CommonDir != mustReal(t, filepath.Join(root, ".git")) {
		t.Fatalf("GitDir = %s, CommonDir = %s", repo.GitDir, repo.CommonDir)
	}

	sub := initRepo(t)
	commitFiles(t, sub, "inner.txt", "lib/inner.go")
	run(t, root, "-c", "protocol.file.allow=always", "submodule", "add", "-q", sub, "modules/sub")
	requireSameTracked(t, root)
	requireSameTracked(t, filepath.Join(root, "modules", "sub"))
}

func TestTrackedPathsMatchGitSHA256(t *testing.T) {
	isolateGit(t)
	root := initRepo(t, "--object-format=sha256")
	commitFiles(t, root, "a.txt", "b/c.txt")
	requireSameTracked(t, root)
	run(t, root, "update-index", "--index-version", "4")
	requireSameTracked(t, root)
}

func mustReal(t *testing.T, path string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

func TestConfigMatchesGitAcrossFiles(t *testing.T) {
	home, gitPath := isolateGit(t)
	root := initRepo(t)
	requireSameConfig(t, root, gitPath)

	write(t, filepath.Join(home, "system-gitconfig"), "[core]\n\texcludesFile = /etc/from-system\n")
	write(t, filepath.Join(home, ".config", "git", "config"), "[core]\n\tignoreCase = yes\n")
	write(t, filepath.Join(home, ".gitconfig"), "[Core]\n\tExcludesFile = ~/global-ignore\n")
	requireSameConfig(t, root, gitPath)
	if got := nativeConfig(t, root, gitPath); lastValue(got, "core.excludesfile") != home+"/global-ignore" && runtime.GOOS != "windows" {
		t.Fatalf("~ expands to HOME: %+v", got)
	}

	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	write(t, filepath.Join(xdg, "git", "config"), "[core]\n\texcludesfile = relative/ignore\n")
	requireSameConfig(t, root, gitPath)

	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, "only-global"))
	write(t, filepath.Join(home, "only-global"), "[core]\nignorecase\t= On ; comment\n")
	requireSameConfig(t, root, gitPath)

	t.Setenv("GIT_CONFIG_NOSYSTEM", "true")
	requireSameConfig(t, root, gitPath)

	t.Setenv("GIT_CONFIG_COUNT", "2")
	t.Setenv("GIT_CONFIG_KEY_0", "Core.ExcludesFile")
	t.Setenv("GIT_CONFIG_VALUE_0", "~/from-env")
	t.Setenv("GIT_CONFIG_KEY_1", "user.name")
	t.Setenv("GIT_CONFIG_VALUE_1", "ignored")
	requireSameConfig(t, root, gitPath)
}

func TestConfigMatchesGitSyntax(t *testing.T) {
	_, gitPath := isolateGit(t)
	root := initRepo(t)
	config := filepath.Join(root, ".git", "config")
	base, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	for _, extra := range []string{
		"[core] excludesfile = \"quoted # not a comment\" # a comment\n",
		"[core]\n\texcludesfile = a\\\n  continued \\t tab \\\" quote \\\\ slash  \n",
		"[core]\r\n\texcludesfile = crlf\r\n\tignorecase = TRUE\r\n",
		"[core \"sub\"]\n\texcludesfile = not-core\n[core.sub]\n\tignorecase = true\n",
		"[core]excludesfile=tight;comment\n",
		"[core]\n\texcludesfile =   spaced   value   \n\texcludesfile = \"  kept  \"\n",
		"; leading comment\n# another\n[core]\n\tignorecase = 0\n\tignorecase = 2\n",
		"[core]\n\texcludesfile =\n",
	} {
		t.Run(strings.Fields(extra)[0], func(t *testing.T) {
			write(t, config, string(base)+extra)
			requireSameConfig(t, root, gitPath)
		})
	}
}

func TestConfigMatchesGitIncludes(t *testing.T) {
	home, gitPath := isolateGit(t)
	root := initRepo(t)
	// git matches gitdir: patterns against the resolved folder.
	above, err := filepath.EvalSymlinks(filepath.Dir(root))
	if err != nil {
		t.Fatal(err)
	}
	run(t, root, "commit", "-q", "--allow-empty", "-m", "start")
	write(t, filepath.Join(home, "inc", "relative"), "[core]\n\texcludesfile = from-relative-include\n")
	write(t, filepath.Join(home, "inc", "nested"), "[include]\n\tpath = relative\n")
	write(t, filepath.Join(home, "inc", "branch"), "[core]\n\tignorecase = true\n")
	write(t, filepath.Join(home, "inc", "never"), "[core]\n\texcludesfile = never\n")
	write(t, filepath.Join(home, ".gitconfig"), strings.Join([]string{
		"[include]",
		"\tpath = inc/nested",
		"\tpath = missing-file",
		"[includeIf \"gitdir:" + filepath.ToSlash(above) + "/\"]",
		"\tpath = ~/inc/branch",
		"[includeIf \"gitdir/i:" + strings.ToUpper(filepath.ToSlash(above)) + "/\"]",
		"\tpath = inc/branch",
		"[includeIf \"gitdir:/nowhere/\"]",
		"\tpath = inc/never",
		"[includeIf \"onbranch:other\"]",
		"\tpath = inc/never",
		"[includeIf \"onbranch:ma*\"]",
		"\tpath = inc/relative",
		"[includeIf \"unknown:x\"]",
		"\tpath = inc/never",
		"",
	}, "\n"))
	requireSameConfig(t, root, gitPath)
	if got := nativeConfig(t, root, gitPath); len(got) < 3 {
		t.Fatalf("config = %+v; the includes add values", got)
	}

	// Patterns relative to the including file, and "**" ones, in a worktree.
	worktree := filepath.Join(filepath.Dir(root), "wt")
	run(t, root, "worktree", "add", "-q", "-b", "feature/x", worktree)
	write(t, filepath.Join(home, ".gitconfig"), strings.Join([]string{
		"[includeIf \"gitdir:**/worktrees/wt\"]",
		"\tpath = inc/relative",
		"[includeIf \"onbranch:feature/\"]",
		"\tpath = inc/branch",
		"[includeIf \"gitdir:./\"]",
		"\tpath = inc/never",
		"",
	}, "\n"))
	requireSameConfig(t, worktree, gitPath)
	requireSameConfig(t, root, gitPath)
}

func TestConfigMatchesGitWorktreeConfig(t *testing.T) {
	_, gitPath := isolateGit(t)
	root := initRepo(t)
	run(t, root, "commit", "-q", "--allow-empty", "-m", "start")
	worktree := filepath.Join(filepath.Dir(root), "wt")
	run(t, root, "worktree", "add", "-q", worktree)
	run(t, root, "config", "extensions.worktreeConfig", "true")
	run(t, worktree, "config", "--worktree", "core.ignoreCase", "true")
	run(t, root, "config", "--worktree", "core.excludesFile", "main-only")
	requireSameConfig(t, worktree, gitPath)
	requireSameConfig(t, root, gitPath)
}

func TestConfigLeavesUnreadableSettingsToGit(t *testing.T) {
	home, gitPath := isolateGit(t)
	root := initRepo(t)
	write(t, filepath.Join(home, ".gitconfig"), "[includeIf \"hasconfig:remote.*.url:https://example.invalid/**\"]\n\tpath = x\n")
	repo, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Config(gitPath, configKeys...); !errors.Is(err, ErrUncertain) {
		t.Fatalf("hasconfig err = %v", err)
	}
	write(t, filepath.Join(home, ".gitconfig"), "[core]\n\tbad line\n")
	if _, err := repo.Config(gitPath, configKeys...); !errors.Is(err, ErrUncertain) {
		t.Fatalf("bad syntax err = %v", err)
	}
	write(t, filepath.Join(home, ".gitconfig"), "[core]\n\texcludesfile = ~nobody-here/x\n")
	entries, err := repo.Config(gitPath, configKeys...)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := InterpolatePath(lastValue(entries, "core.excludesfile")); !errors.Is(err, ErrUncertain) {
		t.Fatalf("~user err = %v", err)
	}

	t.Setenv("GIT_DIR", filepath.Join(root, ".git"))
	if _, err := Open(root); !errors.Is(err, ErrUncertain) {
		t.Fatalf("GIT_DIR err = %v", err)
	}
	os.Unsetenv("GIT_DIR")

	fake := t.TempDir()
	if err := os.MkdirAll(filepath.Join(fake, ".git", "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(fake); !errors.Is(err, ErrUncertain) {
		t.Fatalf("a .git directory git wouldn't use: err = %v", err)
	}
}

// gitVersion is the installed git's, from "git version 2.43.0".
func gitVersion(t *testing.T) (major, minor int) {
	t.Helper()
	out := run(t, "", "version")
	if _, err := fmt.Sscanf(out, "git version %d.%d", &major, &minor); err != nil {
		t.Fatalf("%q: %v", out, err)
	}
	return major, minor
}

func TestParseConfigMatchesGit(t *testing.T) {
	isolateGit(t)
	dir := t.TempDir()
	// Git keeps whitespace inside a value as written since 2.45.0 (its commit
	// f0b894443040); before, each such character became a space.
	major, minor := gitVersion(t)
	rewritesWhitespace := major < 2 || major == 2 && minor < 45
	verbatim := []string{
		"key = before-section\n[s]\n\tv = a\\\n\tb\n",
		"[s]\n\tv = a\r\n\tw = b\rc\n",
	}
	for i, text := range append([]string{
		"[a]\n\tk = v\n\tK2\n[B \"Sub.Section\"]\n\tx = \"q\\\"\\\\\" tail ; c\n",
		"\xef\xbb\xbf[a]k=v\n[a.B.c]\nd = 1\n",
		"[s]\n\tv = \"open\n",
		"[s]\n\tv = bad \\q escape\n",
		"[s \"x\" ]\n\tv = 1\n",
		"[s]\n\t1v = 1\n",
		"[s]\n\tv\n\tw = \n\tx =\t\"\"\n",
		"[s]\n\tv = trailing\\",
		"[\n",
	}, verbatim...) {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			if rewritesWhitespace && slices.Contains(verbatim, text) {
				t.Skipf("%q: git %d.%d turns whitespace inside a value into spaces; git 2.45 and later keep it", text, major, minor)
			}
			path := filepath.Join(dir, "c"+strconv.Itoa(i))
			write(t, path, text)
			cmd := exec.Command("git", "config", "--file", path, "-z", "--list")
			cmd.Dir = dir // git also reads the repository it runs in, which may be broken in a container
			out, gitErr := cmd.Output()
			var native []string
			err := parseConfig([]byte(text), func(key string, value *string) error {
				if value == nil {
					native = append(native, key)
				} else {
					native = append(native, key+"\n"+*value)
				}
				return nil
			})
			if (gitErr != nil) != (err != nil) {
				t.Fatalf("%q: git err = %v, native err = %v", text, gitErr, err)
			}
			if err != nil {
				return
			}
			fromGit := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
			if len(out) == 0 {
				fromGit = nil
			}
			if !slices.Equal(native, fromGit) {
				t.Fatalf("%q:\nnative = %q\ngit = %q", text, native, fromGit)
			}
		})
	}
}
