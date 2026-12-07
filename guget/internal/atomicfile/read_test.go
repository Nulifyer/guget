package atomicfile

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
)

// version is the contents of the file's nth revision: big enough that a
// read takes a while, and the same byte throughout, so a torn read shows.
func version(n int) []byte {
	return bytes.Repeat([]byte{byte('a' + n%26)}, 16<<10)
}

// replaceWhileReading replaces path writes times while read reads it,
// returning the read failures and the write failures. Every read that
// succeeds must be one whole revision.
func replaceWhileReading(t *testing.T, path string, writes int, read func(string) ([]byte, error)) (readErrs, writeErrs []error) {
	t.Helper()
	if err := os.WriteFile(path, version(0), 0o644); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	done := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(done)
		for n := 1; n <= writes; n++ {
			if err := WriteFileCheckedWith(path, version(n), 0o644, nil, Buffered); err != nil {
				writeErrs = append(writeErrs, err)
			}
		}
	}()
	for {
		select {
		case <-done:
			wg.Wait()
			return readErrs, writeErrs
		default:
		}
		data, err := read(path)
		if err != nil {
			readErrs = append(readErrs, err)
			continue
		}
		if len(data) != len(version(0)) || !bytes.Equal(data, bytes.Repeat(data[:1], len(data))) {
			t.Fatalf("a read saw a torn revision of %d bytes", len(data))
		}
	}
}

// A file guget replaces is read whole while it is replaced, and neither
// the read nor the replacement fails: on Windows the replacing rename
// holds the file open for deletion, and a reader that does not share
// deletion fails with a sharing violation.
func TestReadFileWhileWriteFileReplacesTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "package.json")
	readErrs, writeErrs := replaceWhileReading(t, path, 500, ReadFile)
	if len(readErrs) > 0 {
		t.Errorf("%d reads failed, the first: %v", len(readErrs), readErrs[0])
	}
	if len(writeErrs) > 0 {
		t.Errorf("%d replacements failed, the first: %v", len(writeErrs), writeErrs[0])
	}
	if runtime.GOOS == "windows" {
		// For comparison: os.ReadFile does not share deletion.
		readErrs, writeErrs := replaceWhileReading(t, path, 100, os.ReadFile)
		t.Logf("os.ReadFile instead: %d of the reads failed%s; %d replacements failed", len(readErrs), first(readErrs), len(writeErrs))
	}
}

func first(errs []error) string {
	if len(errs) == 0 {
		return ""
	}
	return fmt.Sprintf(" (%v)", errs[0])
}

func TestReadFileReportsAMissingFile(t *testing.T) {
	_, err := ReadFile(filepath.Join(t.TempDir(), "missing.json"))
	if !os.IsNotExist(err) {
		t.Fatalf("error = %v, want one that says the file does not exist", err)
	}
}
