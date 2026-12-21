package main

import (
	"archive/tar"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// cmdAB builds two revisions with -tags profile and benches them, their
// runs interleaved. Each revision's source comes from git archive into a
// temporary directory, removed after: nothing is checked out and the
// repository's worktree list does not change. A revision older than the
// recorder writes no spans; its outside wall time still compares.
func cmdAB(ctx context.Context, args []string) error {
	root, err := moduleRoot()
	if err != nil {
		return err
	}
	var f benchFlags
	fs := flag.NewFlagSet("ab", flag.ExitOnError)
	f.register(fs, root)
	fs.Parse(args)
	if fs.NArg() != 2 {
		return errors.New("ab: want two revisions")
	}
	if f.net == "record" {
		return errors.New("ab: record first, then compare with -net replay or live")
	}
	b, err := newBench(f, root)
	if err != nil {
		return err
	}
	top, err := gitOut(root, "rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	sub, err := filepath.Rel(top, root)
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "guget-timing-ab-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	revs := fs.Args()
	var bins, outs []string
	var results []*Results
	stamp := time.Now().Format("20060102-150405")
	for i, rev := range revs {
		sha, err := gitOut(root, "rev-parse", "--verify", rev+"^{commit}")
		if err != nil {
			return err
		}
		src := filepath.Join(tmp, fmt.Sprintf("src-%d", i))
		if err := archive(top, sha, src); err != nil {
			return err
		}
		bin := filepath.Join(tmp, fmt.Sprintf("guget-%d", i))
		fmt.Fprintf(os.Stderr, "build %s (%s) -tags profile\n", rev, short(sha))
		if err := buildProfile(filepath.Join(src, sub), bin); err != nil {
			return err
		}
		if err := b.probe(bin, rev); err != nil {
			return err
		}
		out := f.out
		if out == "" {
			out = filepath.Join(f.cache, "results", "ab-"+stamp)
		}
		out = filepath.Join(out, string(rune('a'+i))+"-"+short(sha))
		r := b.newResults(bin, sha, false)
		r.Label = rev
		bins, outs, results = append(bins, bin), append(outs, out), append(results, r)
	}
	if err := b.runAll(ctx, bins, results, outs); err != nil {
		return err
	}
	var paths []string
	for i, r := range results {
		path, err := writeResults(outs[i], r)
		if err != nil {
			return err
		}
		paths = append(paths, path)
	}
	printCompare(os.Stdout, results[0], results[1], revs[0], revs[1])
	fmt.Printf("\nresults: %s\n         %s\n", paths[0], paths[1])
	return nil
}

func gitOut(dir string, args ...string) (string, error) {
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %v", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out)), nil
}

// archive writes the tree of commit sha into dir.
func archive(repo, sha, dir string) error {
	cmd := exec.Command("git", "-C", repo, "archive", "--format=tar", sha)
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	tr := tar.NewReader(pipe)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			cmd.Wait()
			return err
		}
		target := filepath.Join(dir, filepath.FromSlash(h.Name))
		if !strings.HasPrefix(target, filepath.Clean(dir)+string(filepath.Separator)) {
			continue
		}
		switch h.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(target, 0o755)
		case tar.TypeReg:
			if err = os.MkdirAll(filepath.Dir(target), 0o755); err == nil {
				var out *os.File
				if out, err = os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(h.Mode).Perm()); err == nil {
					_, err = io.Copy(out, tr)
					out.Close()
				}
			}
		}
		if err != nil {
			cmd.Wait()
			return err
		}
	}
	return cmd.Wait()
}
