package main

import (
	"os"
	"sync"
)

// scanFileReads holds one read of each file for one scan attempt. The
// states read before parsing fill it, and every parse, props view and
// NuGet configuration of the attempt reads the same bytes from it, so a
// file shared by many projects is opened once instead of once per project.
//
// It never stands in for the closing read: the scan reads its inputs from
// disk again after parsing, and a file that changed since this read no
// longer matches it, so the attempt is retried as before.
type scanFileReads struct {
	mu    sync.Mutex
	files map[string]*scanFileRead
}

type scanFileRead struct {
	once   sync.Once
	data   []byte
	state  watchedFileState
	exists bool
	err    error
}

func newScanFileReads() *scanFileReads {
	return &scanFileReads{files: make(map[string]*scanFileRead)}
}

func (r *scanFileReads) entry(path string) *scanFileRead {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry, ok := r.files[path]
	if !ok {
		entry = &scanFileRead{}
		r.files[path] = entry
	}
	return entry
}

// state reads path once for the attempt, as readWatchedFileState does.
func (r *scanFileReads) state(path string) (watchedFileState, bool, error) {
	entry := r.entry(path)
	entry.once.Do(func() {
		entry.data, entry.state, entry.exists, entry.err = readWatchedFile(path)
	})
	return entry.state, entry.exists, entry.err
}

// readFile returns the bytes of path as os.ReadFile would. A file the
// attempt has read is answered from that read. Anything else, such as a
// file that was missing or could not be read, is read from disk now,
// exactly as a parse without the shared reads does: a file created since
// is then seen, and the closing read decides whether that was coherent.
func (r *scanFileReads) readFile(path string) ([]byte, error) {
	if _, exists, err := r.state(path); err == nil && exists {
		return r.entry(path).data, nil
	}
	return os.ReadFile(path)
}

// states reads paths and extraPaths once for the attempt; see
// readWatchedFileStates.
func (r *scanFileReads) states(paths, extraPaths []string) (map[string]watchedFileState, error) {
	return readWatchedFileStatesWith(r.state, paths, extraPaths)
}

// fileReader is readFile, or nil for no reads, which reads the file system.
func (r *scanFileReads) fileReader() func(string) ([]byte, error) {
	if r == nil {
		return nil
	}
	return r.readFile
}
