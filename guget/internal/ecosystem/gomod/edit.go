package gomod

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// UpdateVersion rewrites the version token of project.Dependencies[index]
// in place: its require line in a go.mod, or the replacement version of its
// replace line in a go.work. In a go.mod it also writes what go get
// raises and adds with it (raise.go). Every other byte of the file is
// kept. Lock pins the module at version, for WriteLock to write
// go.sum.
func (a *Adapter) UpdateVersion(ctx context.Context, project ecosystem.Project, index int, version string) (ecosystem.Update, error) {
	return a.UpdateVersionWith(ctx, nil, project, index, version)
}

var _ ecosystem.PendingUpdater = (*Adapter)(nil)

// UpdateVersionWith is UpdateVersion planned from the file as pending
// leaves it (UpdateVersionAfter).
func (a *Adapter) UpdateVersionWith(ctx context.Context, pending []edit.Change, project ecosystem.Project, index int, version string) (ecosystem.Update, error) {
	change, err := a.UpdateVersionAfter(ctx, pending, project, index, version)
	if err != nil {
		return ecosystem.Update{}, err
	}
	up := ecosystem.Update{Changes: []edit.Change{change}}
	if filepath.Base(change.Path) == "go.mod" {
		up.Lock = []ecosystem.LockMove{{Name: project.Dependencies[index].Name, Version: version}}
	}
	return up, nil
}

var _ ecosystem.FollowUpdater = (*Adapter)(nil)

// UpdateVersionAfter is UpdateVersion's manifest edit, planned from the
// file as changes leave it. A requirement of a go.mod that changes already
// raise to version or past it stays there: another module needs it, and
// the highest required version is the one Go selects.
func (a *Adapter) UpdateVersionAfter(ctx context.Context, changes []edit.Change, project ecosystem.Project, index int, version string) (edit.Change, error) {
	if index < 0 || index >= len(project.Dependencies) {
		return edit.Change{}, fmt.Errorf("%s has no dependency %d", project.Manifest, index)
	}
	dep := project.Dependencies[index]
	name := dep.Name
	if !dep.Edit.Supported {
		return edit.Change{}, errors.New(dep.Edit.Reason)
	}
	// The declaration is the nth of its module path in the file, as Load
	// listed them in file order.
	nth := 0
	for _, other := range project.Dependencies[:index] {
		if other.Name == name && other.Kind == dep.Kind && other.Spec != "" {
			nth++
		}
	}
	if !semver.IsValid(version) {
		return edit.Change{}, fmt.Errorf("%q is not a semantic version", version)
	}
	if err := module.CheckPathMajor(version, pathMajor(name)); err != nil {
		return edit.Change{}, fmt.Errorf("%s: %w; a new major version is a different module path", name, err)
	}

	owner := dep.VersionOwner
	disk, err := edit.ReadBefore(changes, owner)
	if err != nil {
		return edit.Change{}, err
	}
	before := disk
	if len(changes) > 0 {
		if before, err = edit.ReadAfter(changes, owner); err != nil {
			return edit.Change{}, err
		}
	}
	var lines []*modfile.Line
	if filepath.Base(owner) == "go.work" {
		f, err := modfile.ParseWork(owner, before, keepVersion)
		if err != nil {
			return edit.Change{}, err
		}
		for _, r := range f.Replace {
			if r.New.Path == name && r.New.Version != "" {
				lines = append(lines, r.Syntax)
			}
		}
	} else {
		f, err := modfile.Parse(owner, before, keepVersion)
		if err != nil {
			return edit.Change{}, err
		}
		for _, r := range f.Require {
			if r.Mod.Path == name && r.Indirect == (dep.Kind == KindIndirect) {
				if len(changes) > 0 && len(lines) == nth && cmpVersion(r.Mod.Version, version) >= 0 {
					return edit.NewChange(owner, disk, before)
				}
				lines = append(lines, r.Syntax)
			}
		}
	}
	if nth >= len(lines) {
		return edit.Change{}, fmt.Errorf("%s no longer declares %s", owner, name)
	}
	after, err := replaceLastToken(before, lines[nth], version)
	if err != nil {
		return edit.Change{}, fmt.Errorf("%s: %w", owner, err)
	}
	if filepath.Base(owner) == "go.mod" {
		if after, err = a.withRaises(ctx, owner, before, after, module.Version{Path: name, Version: version}); err != nil {
			return edit.Change{}, err
		}
	}
	return edit.NewChange(owner, disk, after)
}

// replaceLastToken replaces the last token of line, which is the version on
// require and replace lines, keeping its quotes if it has any.
func replaceLastToken(data []byte, line *modfile.Line, version string) ([]byte, error) {
	start, end, err := lastToken(data, line.Start.Byte, line.End.Byte)
	if err != nil {
		return nil, fmt.Errorf("line %d: %w", line.Start.Line, err)
	}
	if data[start] == '"' || data[start] == '`' {
		start, end = start+1, end-1
	}
	out := make([]byte, 0, len(data)-(end-start)+len(version))
	out = append(out, data[:start]...)
	out = append(out, version...)
	return append(out, data[end:]...), nil
}

// lastToken finds the byte span of the last token in data[from:to], where
// the parser says one statement's tokens lie.
func lastToken(data []byte, from, to int) (int, int, error) {
	if from < 0 || to > len(data) || from >= to {
		return 0, 0, errors.New("statement position out of range")
	}
	start, end := -1, -1
	for i := from; i < to; {
		switch c := data[i]; {
		case c == ' ' || c == '\t' || c == '\r':
			i++
		case c == '"' || c == '`':
			j := i + 1
			for j < to && data[j] != c {
				if c == '"' && data[j] == '\\' {
					j++
				}
				j++
			}
			if j >= to {
				return 0, 0, errors.New("unterminated quoted token")
			}
			start, end = i, j+1
			i = j + 1
		default:
			j := i
			for j < to && data[j] != ' ' && data[j] != '\t' && data[j] != '\r' {
				j++
			}
			start, end = i, j
			i = j
		}
	}
	if start < 0 {
		return 0, 0, errors.New("no version token")
	}
	return start, end, nil
}
