package selfupdate

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// skillFiles are the files of the guget agent skill, kept in the repository
// under skills/guget. The installers fetch the same list.
var skillFiles = []string{"SKILL.md", "agents/openai.yaml"}

// SkillDirs are the guget skill folders an installer or self-update keeps
// current: the shared agents location, then Claude's.
func SkillDirs(home string) []string {
	return []string{
		filepath.Join(home, ".agents", "skills", "guget"),
		filepath.Join(home, ".claude", "skills", "guget"),
	}
}

// RefreshSkill updates the guget agent skill wherever a copy already exists
// under home, from the repository at the release's tag, so the skill matches
// the binary self-update installed. It never adds a copy. A copy that is a
// link belongs to someone else, such as a checkout or a system package, and is
// left alone. A release from before the skill existed updates nothing. It
// returns the folders it updated.
func (u *Updater) RefreshSkill(ctx context.Context, release Release, home string) ([]string, error) {
	var targets []string
	var seen []fs.FileInfo
outer:
	for _, dir := range SkillDirs(home) {
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() || info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, "SKILL.md")); err != nil {
			continue
		}
		// ~/.claude/skills is often a link to ~/.agents/skills, which reaches
		// the same folder twice.
		for _, prior := range seen {
			if os.SameFile(prior, info) {
				continue outer
			}
		}
		seen = append(seen, info)
		targets = append(targets, dir)
	}
	if len(targets) == 0 {
		return nil, nil
	}
	files := make(map[string][]byte, len(skillFiles))
	for _, name := range skillFiles {
		data, err := u.get(ctx, u.skillBase+release.tag+"/skills/guget/"+name, 1<<20)
		if errors.Is(err, errNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("download agent skill: %w", err)
		}
		files[name] = data
	}
	var updated []string
	for _, dir := range targets {
		for _, name := range skillFiles {
			if err := writeFileAtomic(filepath.Join(dir, filepath.FromSlash(name)), files[name]); err != nil {
				return updated, fmt.Errorf("update agent skill in %s: %w", dir, err)
			}
		}
		updated = append(updated, dir)
	}
	return updated, nil
}

func writeFileAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	stage, err := os.CreateTemp(filepath.Dir(path), ".guget-skill-*")
	if err != nil {
		return err
	}
	defer os.Remove(stage.Name())
	_, err = stage.Write(data)
	if closeErr := stage.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Chmod(stage.Name(), 0o644)
	}
	if err != nil {
		return err
	}
	return os.Rename(stage.Name(), path)
}
