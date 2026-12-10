package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// A file the attempt has read answers every later read with the same
// bytes, though the disk changed: the closing read, not this one, finds
// the change.
func TestScanFileReadsAnswerFromTheFirstRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Directory.Packages.props")
	mustWriteFile(t, path, "first")
	reads := newScanFileReads()
	state, exists, err := reads.state(path)
	if err != nil || !exists {
		t.Fatalf("state: exists=%v err=%v", exists, err)
	}
	mustWriteFile(t, path, "second")
	data, err := reads.readFile(path)
	if err != nil || string(data) != "first" {
		t.Fatalf("readFile = %q, %v; want the first read", data, err)
	}
	again, _, _ := reads.state(path)
	if again != state {
		t.Fatal("a second state read went to disk")
	}
	fresh, _, _ := readWatchedFileState(path)
	if fresh.Hash == state.Hash {
		t.Fatal("fixture: the file did not change")
	}
}

// A path that was missing is read from disk when asked for, as a parse
// reading for itself would: a file created since is seen.
func TestScanFileReadsReadMissingPathsFromDisk(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "Directory.Build.props")
	reads := newScanFileReads()
	if _, exists, err := reads.state(path); exists || err != nil {
		t.Fatalf("state of a missing file: exists=%v err=%v", exists, err)
	}
	if _, err := reads.readFile(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("readFile of a missing file: %v", err)
	}
	mustWriteFile(t, path, "created")
	data, err := reads.readFile(path)
	if err != nil || string(data) != "created" {
		t.Fatalf("readFile = %q, %v; want the created file", data, err)
	}
	// A directory reads as os.ReadFile reads it.
	if _, err := reads.readFile(dir); err == nil {
		t.Fatal("reading a directory succeeded")
	}
	if _, want := os.ReadFile(dir); want == nil {
		t.Fatal("fixture: os.ReadFile read a directory")
	}
}
