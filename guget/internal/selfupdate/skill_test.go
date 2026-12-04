package selfupdate

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// skillServer serves the skill files of tag v1.3.0 and 404 for anything else.
func skillServer(t *testing.T, status int) *Updater {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		name, ok := strings.CutPrefix(r.URL.Path, "/v1.3.0/skills/guget/")
		if !ok {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, "new "+name)
	}))
	t.Cleanup(server.Close)
	u := New("1.2.0", server.Client())
	u.skillBase = server.URL + "/"
	return u
}

func writeSkill(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readSkill(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		return "(missing)"
	}
	return string(data)
}

func TestRefreshSkillUpdatesExistingCopiesOnly(t *testing.T) {
	home := t.TempDir()
	agents, claude := SkillDirs(home)[0], SkillDirs(home)[1]
	writeSkill(t, agents, "old")
	writeSkill(t, claude, "old")
	updated, err := skillServer(t, http.StatusOK).RefreshSkill(context.Background(), Release{tag: "v1.3.0"}, home)
	if err != nil {
		t.Fatal(err)
	}
	if len(updated) != 2 || updated[0] != agents || updated[1] != claude {
		t.Fatalf("updated=%v", updated)
	}
	for _, dir := range []string{agents, claude} {
		if got := readSkill(t, filepath.Join(dir, "SKILL.md")); got != "new SKILL.md" {
			t.Fatalf("%s SKILL.md=%q", dir, got)
		}
		if got := readSkill(t, filepath.Join(dir, "agents", "openai.yaml")); got != "new agents/openai.yaml" {
			t.Fatalf("%s openai.yaml=%q", dir, got)
		}
	}

	// No copy: nothing is added and nothing is downloaded.
	empty := t.TempDir()
	if err := os.MkdirAll(filepath.Join(empty, ".agents", "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	updated, err = skillServer(t, http.StatusInternalServerError).RefreshSkill(context.Background(), Release{tag: "v1.3.0"}, empty)
	if err != nil || updated != nil {
		t.Fatalf("updated=%v err=%v", updated, err)
	}
	if _, err := os.Stat(SkillDirs(empty)[0]); !os.IsNotExist(err) {
		t.Fatalf("skill folder was created: %v", err)
	}

	// A folder without SKILL.md is not a copy of the skill.
	stray := t.TempDir()
	if err := os.MkdirAll(SkillDirs(stray)[0], 0o755); err != nil {
		t.Fatal(err)
	}
	updated, err = skillServer(t, http.StatusOK).RefreshSkill(context.Background(), Release{tag: "v1.3.0"}, stray)
	if err != nil || updated != nil {
		t.Fatalf("updated=%v err=%v", updated, err)
	}
}

func TestRefreshSkillLeavesLinkedCopy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows; the installer test covers junctions")
	}
	home := t.TempDir()
	checkout := filepath.Join(t.TempDir(), "skills", "guget")
	writeSkill(t, checkout, "checkout")
	link := SkillDirs(home)[1]
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(checkout, link); err != nil {
		t.Fatal(err)
	}
	updated, err := skillServer(t, http.StatusOK).RefreshSkill(context.Background(), Release{tag: "v1.3.0"}, home)
	if err != nil || updated != nil {
		t.Fatalf("updated=%v err=%v", updated, err)
	}
	if got := readSkill(t, filepath.Join(checkout, "SKILL.md")); got != "checkout" {
		t.Fatalf("checkout SKILL.md=%q", got)
	}

	// ~/.claude/skills linked to ~/.agents/skills reaches one folder twice;
	// it is updated once, under its ~/.agents name.
	home = t.TempDir()
	agents := SkillDirs(home)[0]
	writeSkill(t, agents, "old")
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", ".agents", "skills"), filepath.Join(home, ".claude", "skills")); err != nil {
		t.Fatal(err)
	}
	updated, err = skillServer(t, http.StatusOK).RefreshSkill(context.Background(), Release{tag: "v1.3.0"}, home)
	if err != nil || len(updated) != 1 || updated[0] != agents {
		t.Fatalf("updated=%v err=%v", updated, err)
	}
	if got := readSkill(t, filepath.Join(agents, "SKILL.md")); got != "new SKILL.md" {
		t.Fatalf("SKILL.md=%q", got)
	}
}

func TestRefreshSkillReleaseWithoutSkillOrFailure(t *testing.T) {
	home := t.TempDir()
	agents := SkillDirs(home)[0]
	writeSkill(t, agents, "old")

	// A tag from before the skill existed answers 404: keep the copy, no error.
	updated, err := skillServer(t, http.StatusOK).RefreshSkill(context.Background(), Release{tag: "v1.2.0"}, home)
	if err != nil || updated != nil {
		t.Fatalf("updated=%v err=%v", updated, err)
	}

	// Any other failure is reported and leaves the copy untouched.
	updated, err = skillServer(t, http.StatusBadGateway).RefreshSkill(context.Background(), Release{tag: "v1.3.0"}, home)
	if err == nil || updated != nil || !strings.Contains(err.Error(), "agent skill") {
		t.Fatalf("updated=%v err=%v", updated, err)
	}
	if got := readSkill(t, filepath.Join(agents, "SKILL.md")); got != "old" {
		t.Fatalf("SKILL.md=%q", got)
	}
}
