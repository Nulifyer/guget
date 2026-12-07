//go:build windows

package atomicfile

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestOnlyFlushedRenamesWriteThrough(t *testing.T) {
	if moveFlags(Flushed)&windows.MOVEFILE_WRITE_THROUGH == 0 {
		t.Fatal("a flushed rename must write through")
	}
	if moveFlags(Buffered)&windows.MOVEFILE_WRITE_THROUGH != 0 {
		t.Fatal("a buffered rename must not write through")
	}
	for _, durability := range []Durability{Flushed, Buffered} {
		if moveFlags(durability)&windows.MOVEFILE_REPLACE_EXISTING == 0 {
			t.Fatalf("durability %d must replace the destination", durability)
		}
	}
}

// A buffered replacement goes ahead while a reader holds the destination
// open with OpenShared, and the reader keeps reading the contents it
// opened; MoveFileEx alone refuses with "Access is denied".
func TestBufferedReplacementWhileASharedReaderHoldsTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "package.json")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	held, err := OpenShared(path)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if err := WriteFileCheckedWith(path, []byte("new"), 0o644, nil, Buffered); err != nil {
		t.Fatalf("buffered replacement with a reader holding the file: %v", err)
	}
	if data, err := io.ReadAll(held); err != nil || string(data) != "old" {
		t.Fatalf("the reader read %q, error %v; want the contents it opened", data, err)
	}
	if data, err := ReadFile(path); err != nil || string(data) != "new" {
		t.Fatalf("contents %q, error %v", data, err)
	}
}
