package edit

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// ReadAfter reads a file as the last change to it leaves it, a deleted file
// as missing, and any other file from disk. A guard changes nothing.
func TestReadAfter(t *testing.T) {
	dir := t.TempDir()
	edited, created, deleted, guarded := filepath.Join(dir, "a"), filepath.Join(dir, "b"), filepath.Join(dir, "c"), filepath.Join(dir, "d")
	for path, data := range map[string]string{edited: "v1", deleted: "gone soon", guarded: "disk"} {
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(edited, link); err != nil {
		link = edited // no links here (Windows without the privilege)
	}
	first, _ := NewChange(edited, []byte("v1"), []byte("v2"))
	second, _ := NewChange(edited, []byte("v1"), []byte("v3"))
	creation, _ := NewCreation(created, []byte("new"))
	deletion, err := NewDeletion(deleted, "")
	if err != nil {
		t.Fatal(err)
	}
	changes := []Change{first, second, creation, deletion, Guard(edited, [32]byte{}), Guard(guarded, [32]byte{})}
	for path, want := range map[string]string{edited: "v3", link: "v3", created: "new", guarded: "disk"} {
		if got, err := ReadAfter(changes, path); err != nil || string(got) != want {
			t.Errorf("%s: %q, %v; want %q", filepath.Base(path), got, err, want)
		}
	}
	if _, err := ReadAfter(changes, deleted); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("deleted: %v", err)
	}
	if got, err := ReadAfter(nil, edited); err != nil || string(got) != "v1" {
		t.Errorf("no changes: %q, %v", got, err)
	}
	got, _ := ReadAfter(changes, edited)
	got[0] = 'x'
	if string(second.After) != "v3" {
		t.Error("writing to the bytes returned changed the pending change")
	}
}
