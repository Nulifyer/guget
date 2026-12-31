package main

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nulifyer/guget/internal/atomicfile"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/parallel"
	"github.com/nulifyer/guget/internal/timing"
	ui "github.com/nulifyer/guget/internal/ui"
)

const (
	workspaceWatchInterval = 1500 * time.Millisecond
	workspaceWatchDebounce = 500 * time.Millisecond
	workspaceWatchMaxDelay = 5 * time.Second
)

type watchedFileState struct {
	Size    int64
	ModTime int64
	Hash    [sha256.Size]byte
	Owner   string
}

// workspaceWatchInputs shares immutable input lists and acknowledged revisions
// between the event loop and watcher. The watcher never reads App state.
type workspaceWatchInputs struct {
	mu           sync.RWMutex
	paths        []string
	baselines    map[string]watchedFileState
	acknowledged map[string]watchedFileState
}

func (w *workspaceWatchInputs) setPaths(paths []string, revisions ...map[string]watchedFileState) {
	w.mu.Lock()
	w.paths = append([]string(nil), paths...)
	w.baselines = make(map[string]watchedFileState)
	if len(revisions) > 0 {
		for path, state := range revisions[0] {
			w.baselines[path] = state
		}
	}
	// A new authoritative snapshot replaces the revisions displayed
	// previously, and an acknowledgement of a revision it read otherwise.
	// One for a file it has no revision of stays: a lockfile guget's tool
	// wrote is read by the ecosystem load, which leaves a file written just
	// before it without a baseline, and a burst of reloads (Ctrl+U) must
	// not turn guget's own write into a disk change. isAcknowledged drops
	// an acknowledgement as soon as the disk holds other bytes, so it
	// cannot hide a later external revert.
	w.dropSupersededAcknowledgements(w.baselines)
	w.mu.Unlock()
}

// dropSupersededAcknowledgements forgets the acknowledgement of each path
// revisions has other bytes for. Called with w.mu held.
func (w *workspaceWatchInputs) dropSupersededAcknowledgements(revisions map[string]watchedFileState) {
	for path, ack := range w.acknowledged {
		if state, ok := revisions[path]; ok && (state.Hash != ack.Hash || state.Owner != ack.Owner) {
			delete(w.acknowledged, path)
		}
	}
}

// addPaths watches more paths, such as the files another ecosystem's
// projects were loaded from, taking revisions as already displayed.
func (w *workspaceWatchInputs) addPaths(paths []string, revisions map[string]watchedFileState) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.paths = mergeWorkspaceInputPaths(w.paths, paths)
	if w.baselines == nil {
		w.baselines = make(map[string]watchedFileState)
	}
	for path, state := range revisions {
		if _, known := w.baselines[path]; !known {
			w.baselines[path] = state
		}
	}
	w.dropSupersededAcknowledgements(revisions)
}

func (w *workspaceWatchInputs) changes(prev, next map[string]watchedFileState) []string {
	changed := diffWatchedWorkspaceFiles(prev, next)
	if w == nil {
		return changed
	}
	w.mu.RLock()
	defer w.mu.RUnlock()
	paths := changed[:0]
	for _, path := range changed {
		_, watched := prev[path]
		state, exists := next[path]
		baseline, loaded := w.baselines[path]
		// Loading can discover external inputs after the watcher starts. Their
		// already displayed revisions are not edits; later revisions still are.
		if !watched && exists && loaded && state == baseline {
			continue
		}
		// A file that is still on disk left the list of inputs: a project
		// stopped importing it, and nobody edited it.
		if watched && !exists && !slices.Contains(w.paths, path) {
			if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
				continue
			}
		}
		paths = append(paths, path)
	}
	return paths
}

func (w *workspaceWatchInputs) inputPaths() []string {
	if w == nil {
		return nil
	}
	w.mu.RLock()
	defer w.mu.RUnlock()
	return append([]string(nil), w.paths...)
}

func (w *workspaceWatchInputs) acknowledge(states map[string]watchedFileState) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.acknowledged == nil {
		w.acknowledged = make(map[string]watchedFileState)
	}
	for path, state := range states {
		w.acknowledged[path] = state
	}
}

// isAcknowledged reports whether a disk state needs no reload: it is either
// the exact revision guget committed or the revision the displayed snapshot
// consumed. Any other content, including an external revert, still reloads,
// and forgets the acknowledgement: the file has moved on from guget's
// bytes, so their return is a change too.
func (w *workspaceWatchInputs) isAcknowledged(path string, state watchedFileState, exists bool) bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	prior, acknowledged := w.acknowledged[path]
	if !exists {
		delete(w.acknowledged, path)
		return false
	}
	// A metadata-only touch of the exact committed bytes needs no rescan.
	if acknowledged && prior.Hash == state.Hash && prior.Owner == state.Owner {
		return true
	}
	delete(w.acknowledged, path)
	baseline, ok := w.baselines[path]
	return ok && baseline.Hash == state.Hash && baseline.Owner == state.Owner
}

type watchedWorkspaceChangeMsg struct {
	paths  []string
	states map[string]watchedFileState
}

func isWatchedWorkspaceFile(path string) bool {
	name := filepath.Base(path)
	switch strings.ToLower(filepath.Ext(name)) {
	case ".csproj", ".fsproj", ".vbproj", ".props", ".targets":
		return true
	}
	return strings.EqualFold(name, "nuget.config") || isPackagesConfig(path)
}

// isPackagesConfig reports whether path has the name of a packages.config, or
// of the packages.<ProjectName>.config of one project.
func isPackagesConfig(path string) bool {
	name := strings.ToLower(filepath.Base(path))
	return strings.HasPrefix(name, "packages.") && strings.HasSuffix(name, ".config")
}

func readWatchedFileState(path string) (watchedFileState, bool, error) {
	_, state, exists, err := readWatchedFile(path)
	return state, exists, err
}

// readWatchedFile reads path's state and returns the bytes it hashed.
// Missing files and anything other than a regular file are reported as not
// existing.
func readWatchedFile(path string) ([]byte, watchedFileState, bool, error) {
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return nil, watchedFileState{}, false, nil
	}
	if err != nil {
		return nil, watchedFileState{}, false, err
	}
	if !info.Mode().IsRegular() {
		return nil, watchedFileState{}, false, nil
	}
	owner, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, watchedFileState{}, false, err
	}
	// guget may be saving the file meanwhile: the watcher and the end of a
	// lockfile job read while a held u saves. A plain read fails on Windows
	// while the save's rename runs.
	data, err := atomicfile.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, watchedFileState{}, false, nil
	}
	if err != nil {
		return nil, watchedFileState{}, false, err
	}
	return data, watchedFileState{Size: int64(len(data)), ModTime: info.ModTime().UnixNano(), Hash: sha256.Sum256(data), Owner: owner}, true, nil
}

// scanWatchedWorkspaceFiles walks rootDir and reads every watched file it
// finds plus extraPaths, such as imports outside the workspace.
func scanWatchedWorkspaceFiles(rootDir string, opts workspaceScanOptions, extraPaths ...string) (map[string]watchedFileState, error) {
	sp := timing.Begin(timing.Phase, "watch.walk", rootDir)
	defer sp.End()
	tree, err := walkWorkspace(rootDir, opts)
	if err != nil {
		return make(map[string]watchedFileState), err
	}
	return readWatchedFileStates(tree.WatchedFiles, extraPaths)
}

// readWatchedFileStates reads the given files without listing directories.
// Missing files are left out of the result.
// The files are read several at a time; on an error the result holds the
// files listed before the one that failed, as a read in order would.
func readWatchedFileStates(paths, extraPaths []string) (map[string]watchedFileState, error) {
	return readWatchedFileStatesWith(readWatchedFileState, paths, extraPaths)
}

// readWatchedFileStatesWith is readWatchedFileStates reading each file
// with read.
func readWatchedFileStatesWith(read func(string) (watchedFileState, bool, error), paths, extraPaths []string) (map[string]watchedFileState, error) {
	var ordered []string
	seen := make(map[string]bool, len(paths)+len(extraPaths))
	for _, group := range [][]string{paths, extraPaths} {
		for _, path := range group {
			if !seen[path] {
				seen[path] = true
				ordered = append(ordered, path)
			}
		}
	}
	type result struct {
		state  watchedFileState
		exists bool
		err    error
	}
	results := make([]result, len(ordered))
	parallel.For(len(ordered), func(i int) {
		r := &results[i]
		r.state, r.exists, r.err = read(ordered[i])
	})
	files := make(map[string]watchedFileState, len(ordered))
	for i, path := range ordered {
		if results[i].err != nil {
			return files, results[i].err
		}
		if results[i].exists {
			files[path] = results[i].state
		}
	}
	return files, nil
}

func diffWatchedWorkspaceFiles(prev, next map[string]watchedFileState) []string {
	changed := make([]string, 0)
	for path, state := range next {
		if prior, ok := prev[path]; !ok || prior != state {
			changed = append(changed, path)
		}
	}
	for path := range prev {
		if _, ok := next[path]; !ok {
			changed = append(changed, path)
		}
	}
	sort.Strings(changed)
	return changed
}

// workspaceWatchBatch is the debounce state. A maximum delay ensures continuous
// editor saves cannot indefinitely postpone synchronization.
type workspaceWatchBatch struct {
	pending   map[string]struct{}
	quietAt   time.Time
	startedAt time.Time
}

func (b *workspaceWatchBatch) update(now time.Time, changed []string) []string {
	if len(changed) > 0 {
		if len(b.pending) == 0 {
			b.pending = make(map[string]struct{})
			b.startedAt = now
		}
		for _, path := range changed {
			b.pending[path] = struct{}{}
		}
		b.quietAt = now.Add(workspaceWatchDebounce)
	}
	if len(b.pending) == 0 || (now.Before(b.quietAt) && now.Before(b.startedAt.Add(workspaceWatchMaxDelay))) {
		return nil
	}
	paths := make([]string, 0, len(b.pending))
	for path := range b.pending {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	b.pending = nil
	return paths
}

// watchWorkspaceFiles polls workspace and explicitly loaded external inputs.
// Acknowledgements identify exact committed bytes, never suppression windows.
func watchWorkspaceFiles(rootDir string, opts workspaceScanOptions, send func(ui.Event), registries ...*workspaceWatchInputs) func() {
	if send == nil {
		return func() {}
	}
	var inputs *workspaceWatchInputs
	if len(registries) > 0 {
		inputs = registries[0]
	}
	stop := make(chan struct{})
	var once sync.Once
	go func() {
		prev, err := scanWatchedWorkspaceFiles(rootDir, opts, inputs.inputPaths()...)
		if err != nil {
			logging.Warn("workspace watch init failed: %v", err)
			prev = make(map[string]watchedFileState)
		}
		ticker := time.NewTicker(workspaceWatchInterval)
		defer ticker.Stop()
		var batch workspaceWatchBatch
		for {
			select {
			case <-stop:
				return
			case now := <-ticker.C:
				next, err := scanWatchedWorkspaceFiles(rootDir, opts, inputs.inputPaths()...)
				if err != nil {
					if !os.IsNotExist(err) {
						logging.Warn("workspace watch scan failed: %v", err)
					}
					continue
				}
				changed := inputs.changes(prev, next)
				prev = next
				paths := batch.update(now, changed)
				if len(paths) > 0 {
					send(watchedWorkspaceChangeMsg{paths: paths, states: next})
				}
			}
		}
	}()
	return func() { once.Do(func() { close(stop) }) }
}
