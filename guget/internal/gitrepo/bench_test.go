package gitrepo

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

// benchRepo is GUGET_BENCH_GIT_REPO, a large clone to measure against, or a
// generated repository with 20,000 index entries.
func benchRepo(b *testing.B) (root, gitPath string) {
	b.Helper()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		b.Skip("git is not installed")
	}
	if root := os.Getenv("GUGET_BENCH_GIT_REPO"); root != "" {
		return root, gitPath
	}
	root = b.TempDir()
	home := b.TempDir()
	b.Setenv("HOME", home)
	b.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, args := range [][]string{{"init", "-q", root}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			b.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	var info strings.Builder
	for i := range 20000 {
		info.WriteString("100644 e69de29bb2d1d6434b8b29ae775ad8c2e48c5391\tsrc/pkg" + strconv.Itoa(i%200) + "/file" + strconv.Itoa(i) + ".go\n")
	}
	cmd := exec.Command("git", "update-index", "--index-info")
	cmd.Dir = root
	cmd.Stdin = strings.NewReader(info.String())
	if out, err := cmd.CombinedOutput(); err != nil {
		b.Fatalf("update-index: %v\n%s", err, out)
	}
	return root, gitPath
}

func BenchmarkTrackedPaths(b *testing.B) {
	root, _ := benchRepo(b)
	b.Run("git", func(b *testing.B) {
		for b.Loop() {
			out, err := exec.Command("git", "-C", root, "ls-files", "-z", "--cached").Output()
			if err != nil {
				b.Fatal(err)
			}
			_ = strings.Split(string(out), "\x00")
		}
	})
	b.Run("native", func(b *testing.B) {
		for b.Loop() {
			repo, err := Open(root)
			if err != nil {
				b.Fatal(err)
			}
			if _, err := repo.TrackedPaths(); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkConfig(b *testing.B) {
	root, gitPath := benchRepo(b)
	b.Run("git", func(b *testing.B) {
		for b.Loop() {
			_, _ = exec.Command("git", "-C", root, "config", "-z", "--path", "--get-regexp", `^core\.(excludesfile|ignorecase)$`).Output()
		}
	})
	b.Run("native", func(b *testing.B) {
		for b.Loop() {
			repo, err := Open(root)
			if err != nil {
				b.Fatal(err)
			}
			if _, err := repo.Config(gitPath, configKeys...); err != nil {
				b.Fatal(err)
			}
		}
	})
}
