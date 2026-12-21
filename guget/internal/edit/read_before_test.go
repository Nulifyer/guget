package edit

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// ReadBefore reads a file as the first change to it found it, a created
// file as missing, and any other file from disk.
func TestReadBefore(t *testing.T) {
	dir := t.TempDir()
	edited, created, other := filepath.Join(dir, "a"), filepath.Join(dir, "b"), filepath.Join(dir, "c")
	for path, data := range map[string]string{edited: "v3", other: "disk"} {
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	first, _ := NewChange(edited, []byte("v1"), []byte("v2"))
	second, _ := NewChange(edited, []byte("v2"), []byte("v3"))
	creation, _ := NewCreation(created, []byte("new"))
	changes := []Change{Guard(edited, [32]byte{}), first, second, creation}
	if got, err := ReadBefore(changes, edited); err != nil || string(got) != "v1" {
		t.Errorf("edited: %q, %v", got, err)
	}
	if _, err := ReadBefore(changes, created); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("created: %v", err)
	}
	if got, err := ReadBefore(changes, other); err != nil || string(got) != "disk" {
		t.Errorf("other: %q, %v", got, err)
	}
}
