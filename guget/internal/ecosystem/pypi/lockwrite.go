package pypi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/logging"
)

var _ ecosystem.LockWriter = (*Adapter)(nil)

// A lockFormat writes one kind of lockfile after an edit: its content
// once the manifests read as read returns them (the edit's files, else
// the disk), with moves made, as the format's tool would write it; readOld
// reads them as they were with the lockfile (edit.ReadBefore). held
// lists moves it could not make, "name stays at version: why". ok is
// false, with why, when the writer does not cover this lockfile or this
// change of it; the lockfile is then left to the tool's restore. A writer
// never guesses: what it does not write as the tool does, it refuses.
type lockFormat func(ctx context.Context, a *Adapter, lockfile string, read, readOld func(string) ([]byte, error), moves []ecosystem.LockMove) (after []byte, held []string, ok bool, why string, err error)

// lockFormats are the writers by lockfile name.
var lockFormats = map[string]lockFormat{
	"uv.lock":     writeUVLock,
	"poetry.lock": writePoetryLock,
	"pdm.lock":    writePDMLock,
}

// WritesLock reports whether guget writes lockfile itself.
func (a *Adapter) WritesLock(lockfile string) bool { return writesLock(lockfile) }

func writesLock(lockfile string) bool { return lockFormatOf(lockfile) != nil }

// lockFormatOf is lockfile's writer: by name, or pip-compile's for the
// .txt file of a pip-tools .in file, or for one compiled from a project's
// pyproject.toml, setup.py, or setup.cfg (Load).
func lockFormatOf(lockfile string) lockFormat {
	base := filepath.Base(lockfile)
	if write := lockFormats[base]; write != nil {
		return write
	}
	if in := strings.TrimSuffix(lockfile, ".txt") + ".in"; in != lockfile && isRequirementsName(filepath.Base(in)) && fileExists(in) {
		return writePipCompiled
	}
	if filepath.Ext(lockfile) == ".txt" {
		if run, ok := compiledRun(lockfile); ok && metadataInput(run.input) {
			return writePipCompiled
		}
	}
	return nil
}

// nativeLock reports whether guget writes project's lockfile itself.
func nativeLock(project ecosystem.Project) bool {
	return project.Lockfile != "" && writesLock(project.Lockfile)
}

// WriteLock writes an existing lockfile after changes, with moves made
// (lockFormats). It never creates one: a lockfile that is not there is
// left to the tool.
func (a *Adapter) WriteLock(ctx context.Context, lockfile string, changes []edit.Change, moves []ecosystem.LockMove) (edit.Change, []string, bool, string, error) {
	write := lockFormatOf(lockfile)
	if write == nil {
		return edit.Change{}, nil, false, filepath.Base(lockfile) + " is written by its tool", nil
	}
	before, err := os.ReadFile(lockfile)
	if errors.Is(err, os.ErrNotExist) {
		return edit.Change{}, nil, false, "", nil
	}
	if err != nil {
		return edit.Change{}, nil, false, "", err
	}
	read := func(path string) ([]byte, error) {
		for i := len(changes) - 1; i >= 0; i-- {
			if filepath.Clean(changes[i].Path) == filepath.Clean(path) && !changes[i].Delete {
				return changes[i].After, nil
			}
		}
		if filepath.Clean(path) == filepath.Clean(lockfile) {
			return before, nil
		}
		return os.ReadFile(path)
	}
	readOld := func(path string) ([]byte, error) { return edit.ReadBefore(changes, path) }
	after, held, ok, why, err := write(ctx, a, lockfile, read, readOld, moves)
	if err != nil || !ok {
		return edit.Change{}, nil, ok, why, err
	}
	if string(after) == string(before) {
		return edit.Change{}, held, true, "", nil
	}
	change, err := edit.NewChange(lockfile, before, after)
	if err != nil {
		return edit.Change{}, nil, false, "", err
	}
	if names := rebuiltEntries(string(before), string(after), moves); len(names) > 0 {
		logging.Info("%s: old entries removed to resolve: %s", filepath.Base(lockfile), strings.Join(names, ", "))
	}
	return change, held, true, "", nil
}

// lockPicks are the versions the user picked (LockMove.Picked, Exact), by
// normalized name.
func lockPicks(moves []ecosystem.LockMove) map[string]string {
	picks := map[string]string{}
	for _, m := range moves {
		if m.Picked != "" && !m.Refresh || m.Exact {
			picks[normalize(m.Name)] = m.Version
		}
	}
	return picks
}

// pickBlocked says why a picked version of name is left to the tool: the
// package by needs another, which the tool may move to fit, or refuse.
func pickBlocked(by, name, spec string) string {
	return by + " needs " + name + " " + spec
}

// pickRelease is version of name as page has it, for one the user picked.
func pickRelease(name, version string, page *projectPage) (Version, string) {
	v, err := ParseVersion(version)
	switch {
	case err != nil:
		return Version{}, name + " " + version + " is not a version"
	case v.IsPrerelease():
		return Version{}, name + " " + version + " is a pre-release"
	case !onIndex(page, v):
		return Version{}, "the index has no files for " + name + " " + version + ", or they are yanked"
	}
	return v, ""
}

// LockedVersion is the version data, the content of project's lockfile,
// holds for project.Dependencies[index] declared as spec, or "".
func (a *Adapter) LockedVersion(project ecosystem.Project, index int, spec string, data []byte) string {
	name := project.Dependencies[index].Name
	if lockFormats[filepath.Base(project.Lockfile)] == nil {
		if c, why := parsePipCompiled(data); why == "" {
			for _, e := range c.entries {
				if normalize(e.name) == normalize(name) {
					return e.version
				}
			}
		}
		return ""
	}
	l, err := parseTOMLLock(project.Lockfile, data)
	if err != nil {
		return ""
	}
	entry, _ := l.resolved(name, spec)
	return entry.version
}
